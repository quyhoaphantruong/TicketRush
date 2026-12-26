// Command catalog runs the catalog service's HTTP API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/cache"
	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/httpapi"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("catalog stopped", "err", err)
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
	ttl := 5 * time.Minute
	if s := os.Getenv("CACHE_TTL"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return fmt.Errorf("CACHE_TTL %q: want a positive duration like 5m", s)
		}
		ttl = d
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

	svc := catalog.NewService(pool)
	var cat httpapi.Catalog = svc

	// Redis is optional: without REDIS_URL every read goes to Postgres.
	if redisURL := os.Getenv("REDIS_URL"); redisURL != "" {
		opts, err := redis.ParseURL(redisURL)
		if err != nil {
			return fmt.Errorf("REDIS_URL: %w", err)
		}
		// Short timeouts: when Redis is slow or down, fall back to Postgres
		// quickly instead of holding the request.
		opts.DialTimeout = 200 * time.Millisecond
		opts.ReadTimeout = 200 * time.Millisecond
		opts.WriteTimeout = 200 * time.Millisecond
		opts.MaxRetries = -1   // -1 is "no retries"; 0 would mean the default of 3
		opts.DialerRetries = 1 // one dial attempt per command, not 5
		rdb := redis.NewClient(opts)
		defer rdb.Close()
		// Not fatal: the cache layer already handles Redis being down.
		if err := rdb.Ping(ctx).Err(); err != nil {
			log.Warn("redis not reachable, will keep trying per request", "err", err)
		}
		cat = cache.NewCatalog(svc, cache.NewRedis(rdb), ttl, log)
		log.Info("redis cache on", "ttl", ttl.String())
	} else {
		log.Info("REDIS_URL not set, running without cache")
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           httpapi.NewRouter(cat, pool, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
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
	// Stops accepting new requests and waits for in-flight ones to finish.
	return srv.Shutdown(shutdownCtx)
}
