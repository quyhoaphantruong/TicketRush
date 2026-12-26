// Command payment runs the payment service: Stripe's webhook on the public port (PORT,
// default 8080), the internal connect/gRPC API for booking (INTERNAL_PORT, default 9090),
// and, when KAFKA_BROKERS is set, the outbox relay to payment.events.
//
// Stripe keys come from STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET. This project runs in
// Stripe test mode only: a live key is refused.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/pkg/eventbus"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/grpcapi"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/httpapi"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/stripeclient"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("payment stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	internalPort := os.Getenv("INTERNAL_PORT")
	if internalPort == "" {
		internalPort = "9090"
	}
	secretKey, webhookSecret, err := stripeConfig()
	if err != nil {
		return err
	}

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

	payments := payment.NewService(pool, stripeclient.New(secretKey), log.With("component", "payment"))

	// Background workers stop when workCtx is cancelled. The deferred Wait runs before
	// pool.Close, so a batch in progress has rolled back before the pool goes away.
	workCtx, stopWork := context.WithCancel(ctx)
	var workers sync.WaitGroup
	// Defers run last-in first-out: stop the workers, wait for them, then close the Kafka
	// client they were using.
	closeKafka := func() {}
	defer func() { closeKafka() }()
	defer workers.Wait()
	defer stopWork()

	// Kafka (docs/adr/kafka.md): send our outbox to payment.events. Payment reads no topic.
	// Off when KAFKA_BROKERS is empty: results then stay in the outbox, and booking's
	// re-driver still ends every booking through CancelPayment, only more slowly.
	if brokers := eventbus.BrokersFromEnv(); len(brokers) > 0 {
		closeBus, err := eventbus.Start(workCtx, &workers, pool, eventbus.Config{
			Brokers: brokers,
			Group:   "payment",
			Produce: "payment.events",
		}, log)
		if err != nil {
			return err
		}
		closeKafka = closeBus
	} else {
		log.Warn("KAFKA_BROKERS is empty: outbox events are not sent")
	}

	public := &http.Server{
		Addr:              ":" + port,
		Handler:           httpapi.NewRouter(payments, webhookSecret, pool, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// The internal API (booking -> payment) gets its own port, so the gateway can never
	// route to it. h2c for gRPC clients; HTTP/1.1 stays on for Connect and curl.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	internal := &http.Server{
		Addr:              ":" + internalPort,
		Handler:           grpcapi.NewHandler(payments, log.With("component", "grpcapi")),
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
	stopWork()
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

// stripeConfig reads the Stripe keys. Never log them.
func stripeConfig() (secretKey, webhookSecret string, err error) {
	secretKey = strings.TrimSpace(os.Getenv("STRIPE_SECRET_KEY"))
	webhookSecret = strings.TrimSpace(os.Getenv("STRIPE_WEBHOOK_SECRET"))
	if secretKey == "" || webhookSecret == "" {
		return "", "", errors.New("STRIPE_SECRET_KEY and STRIPE_WEBHOOK_SECRET are required (see .env.example)")
	}
	if strings.Contains(secretKey, "replace_me") || strings.Contains(webhookSecret, "replace_me") {
		return "", "", errors.New("STRIPE_SECRET_KEY / STRIPE_WEBHOOK_SECRET still hold the .env.example placeholders (see services/payment/README.md)")
	}
	// A learning project must never move real money.
	if !strings.HasPrefix(secretKey, "sk_test_") && !strings.HasPrefix(secretKey, "rk_test_") {
		return "", "", errors.New("STRIPE_SECRET_KEY must be a test-mode key (sk_test_... or rk_test_...)")
	}
	if !strings.HasPrefix(webhookSecret, "whsec_") {
		return "", "", errors.New("STRIPE_WEBHOOK_SECRET must look like whsec_...")
	}
	return secretKey, webhookSecret, nil
}
