// Command inventory runs the inventory service's HTTP API.
package main

import (
	"context"
	"errors"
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

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/availability"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/httpapi"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/sweeper"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("inventory stopped", "err", err)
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
	sweepCfg, err := sweeperConfig()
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

	holds := hold.NewService(pool)

	// Background workers stop when workCtx is cancelled. The deferred Wait runs before
	// pool.Close, so a sweep in progress has rolled back before the pool goes away.
	workCtx, stopWork := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer stopWork()

	sw := sweeper.New(holds, sweepCfg, log.With("component", "sweeper"))
	workers.Go(func() { sw.Run(workCtx) })

	// TODO: start the outbox relay.

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           httpapi.NewRouter(holds, availability.NewService(pool), log),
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

// sweeperConfig reads SWEEP_INTERVAL (a Go duration, e.g. "5s") and SWEEP_BATCH_SIZE.
// Unset means the sweeper's defaults.
func sweeperConfig() (sweeper.Config, error) {
	var cfg sweeper.Config
	if v := os.Getenv("SWEEP_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("SWEEP_INTERVAL must be a positive duration like 5s, got %q", v)
		}
		cfg.Interval = d
	}
	if v := os.Getenv("SWEEP_BATCH_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return cfg, fmt.Errorf("SWEEP_BATCH_SIZE must be a positive integer, got %q", v)
		}
		cfg.BatchSize = n
	}
	return cfg, nil
}
