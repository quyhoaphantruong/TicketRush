// Command user runs the user service: sign-up, login and /me on the public port (PORT,
// default 8080), and the internal connect/gRPC API (GetUser, for notification) on
// INTERNAL_PORT (default 9090). See docs/adr/auth.md.
//
// Tokens are signed with the Ed25519 key in JWT_PRIVATE_KEY_FILE. Create one with:
//
//	user keygen -out /keys/jwt-ed25519.pem -if-missing
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/account"
	"github.com/quyhoaphantruong/TicketRush/services/user/internal/grpcapi"
	"github.com/quyhoaphantruong/TicketRush/services/user/internal/httpapi"
	"github.com/quyhoaphantruong/TicketRush/services/user/internal/token"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	var err error
	if len(os.Args) > 1 && os.Args[1] == "keygen" {
		err = keygen(os.Args[2:], log)
	} else {
		err = run(log)
	}
	if err != nil {
		log.Error("user stopped", "err", err)
		os.Exit(1)
	}
}

// keygen writes a new signing key. With -if-missing an existing key is kept (and checked),
// so compose can run it on every `up` without logging everyone out.
func keygen(args []string, log *slog.Logger) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	out := fs.String("out", "", "where to write the PEM key (required)")
	ifMissing := fs.Bool("if-missing", false, "keep an existing key instead of failing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *out == "" {
		return errors.New("keygen: -out is required")
	}
	err := token.GenerateKey(*out)
	if errors.Is(err, token.ErrKeyExists) && *ifMissing {
		key, err := token.LoadKey(*out)
		if err != nil {
			return err
		}
		log.Info("signing key already exists", "path", *out, "kid", token.NewSigner(key).KeyID())
		return nil
	}
	if err != nil {
		return fmt.Errorf("keygen: %w", err)
	}
	key, err := token.LoadKey(*out)
	if err != nil {
		return err
	}
	log.Info("signing key written", "path", *out, "kid", token.NewSigner(key).KeyID())
	return nil
}

func run(log *slog.Logger) error {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	keyFile := os.Getenv("JWT_PRIVATE_KEY_FILE")
	if keyFile == "" {
		return errors.New("JWT_PRIVATE_KEY_FILE is required (create one with `user keygen -out <file>`)")
	}
	port := envOr("PORT", "8080")
	internalPort := envOr("INTERNAL_PORT", "9090")
	cost := account.DefaultCost
	if v := os.Getenv("BCRYPT_COST"); v != "" {
		c, err := strconv.Atoi(v)
		if err != nil || c < 10 || c > 14 {
			return fmt.Errorf("BCRYPT_COST must be 10-14, got %q", v)
		}
		cost = c
	}

	key, err := token.LoadKey(keyFile)
	if err != nil {
		return err
	}
	signer := token.NewSigner(key)

	// Cancelled on SIGINT/SIGTERM (Kubernetes sends SIGTERM before killing the pod).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return err
	}

	accounts, err := account.NewService(pool, signer, cost)
	if err != nil {
		return err
	}
	log.Info("signing key loaded", "kid", signer.KeyID())

	public := &http.Server{
		Addr:              ":" + port,
		Handler:           httpapi.NewRouter(accounts, signer.JWKS(), pool, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// The internal API (notification -> user) gets its own port, so the gateway can never
	// route to it. h2c for gRPC clients; HTTP/1.1 stays on for Connect and curl.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	internal := &http.Server{
		Addr:              ":" + internalPort,
		Handler:           grpcapi.NewHandler(accounts, log.With("component", "grpcapi")),
		Protocols:         protocols,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	servers := []*http.Server{public, internal}
	errCh := make(chan error, len(servers))
	for _, srv := range servers {
		go func() {
			log.Info("listening", "addr", srv.Addr)
			errCh <- srv.ListenAndServe()
		}()
	}

	var runErr error
	select {
	case runErr = <-errCh: // a server failed to start or crashed: stop the rest too
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	shutdownErrs := make([]error, len(servers))
	for i, srv := range servers {
		wg.Go(func() {
			if err := srv.Shutdown(shutdownCtx); err != nil {
				shutdownErrs[i] = fmt.Errorf("shut down %s: %w", srv.Addr, err)
			}
		})
	}
	wg.Wait()
	return errors.Join(append([]error{runErr}, shutdownErrs...)...)
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
