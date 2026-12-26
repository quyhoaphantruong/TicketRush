// Command gateway runs the API gateway (docs/adr/auth.md): the one public entry point,
// on PORT (default 8080; compose publishes it as 8000).
//
// Config (env):
//
//	USER_URL, CATALOG_URL, INVENTORY_URL, BOOKING_URL, PAYMENT_URL  service base URLs (required)
//	JWKS_URL                     default USER_URL + /.well-known/jwks.json
//	REDIS_URL                    rate-limit counters; empty turns rate limiting off
//	RATE_LIMIT_PER_MINUTE        per user (or IP before login), default 300
//	AUTH_RATE_LIMIT_PER_MINUTE   per IP on login and sign-up, default 10
//	DEV_ROUTES                   "true" exposes booking's /dev/* (fake payments)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/auth"
	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/gateway"
	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/ratelimit"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("gateway stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ups, err := upstreams()
	if err != nil {
		return err
	}
	jwksURL := os.Getenv("JWKS_URL")
	if jwksURL == "" {
		jwksURL = ups.User.JoinPath("/.well-known/jwks.json").String()
	}
	perMinute, err := intEnv("RATE_LIMIT_PER_MINUTE", 300)
	if err != nil {
		return err
	}
	authPerMinute, err := intEnv("AUTH_RATE_LIMIT_PER_MINUTE", 10)
	if err != nil {
		return err
	}
	proxies, err := prefixesEnv("TRUSTED_PROXIES")
	if err != nil {
		return err
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Fetch the signing keys now, but don't refuse to start without them: public routes
	// work anyway, and a protected request fetches them again (at most every 30s).
	keys := auth.NewKeySet(jwksURL)
	for attempt := 1; ; attempt++ {
		err := keys.Fetch(ctx)
		if err == nil {
			log.Info("signing keys loaded", "jwks", jwksURL, "keys", keys.Len())
			break
		}
		if attempt == 5 || ctx.Err() != nil {
			log.Warn("signing keys not loaded yet; protected routes will retry", "jwks", jwksURL, "err", err)
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(attempt) * time.Second):
		}
	}

	var limiter gateway.Limiter
	if redisURL := os.Getenv("REDIS_URL"); redisURL != "" {
		opt, err := redis.ParseURL(redisURL)
		if err != nil {
			return fmt.Errorf("REDIS_URL: %w", err)
		}
		// Every request waits on Redis, so keep it short; on failure the limiter lets
		// requests through.
		opt.DialTimeout = 200 * time.Millisecond
		opt.ReadTimeout = 100 * time.Millisecond
		opt.WriteTimeout = 100 * time.Millisecond
		opt.MaxRetries = -1
		rdb := redis.NewClient(opt)
		defer rdb.Close()
		limiter = ratelimit.New(rdb, log)
	} else {
		log.Warn("REDIS_URL is empty: rate limiting is off")
	}

	dev := os.Getenv("DEV_ROUTES") == "true"
	if dev {
		log.Warn("DEV_ROUTES=true: booking's /dev/* routes are exposed")
	}

	srv := &http.Server{
		Addr: ":" + port,
		Handler: gateway.NewRouter(gateway.Config{
			Upstreams:      ups,
			Verifier:       auth.NewVerifier(keys),
			Limiter:        limiter,
			PerMinute:      perMinute,
			AuthPerMinute:  authPerMinute,
			TrustedProxies: proxies,
			DevRoutes:      dev,
			Log:            log,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// Longer than the proxy's 30s wait for an answer from a service.
		WriteTimeout: 35 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func upstreams() (gateway.Upstreams, error) {
	var u gateway.Upstreams
	var errs []error
	for _, s := range []struct {
		env string
		dst **url.URL
	}{
		{"USER_URL", &u.User},
		{"CATALOG_URL", &u.Catalog},
		{"INVENTORY_URL", &u.Inventory},
		{"BOOKING_URL", &u.Booking},
		{"PAYMENT_URL", &u.Payment},
	} {
		v := os.Getenv(s.env)
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", s.env))
			continue
		}
		parsed, err := url.Parse(v)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			errs = append(errs, fmt.Errorf("%s must be a URL like http://host:port, got %q", s.env, v))
			continue
		}
		*s.dst = parsed
	}
	return u, errors.Join(errs...)
}

// prefixesEnv reads a comma-separated list of CIDRs, e.g. "10.42.0.0/16,10.0.0.0/8".
func prefixesEnv(name string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for s := range strings.SplitSeq(os.Getenv(name), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("%s must be a comma-separated list of CIDRs like 10.42.0.0/16: %w", name, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func intEnv(name string, def int) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a number >= 0 (0 turns that limit off), got %q", name, v)
	}
	return n, nil
}
