// Command inventory runs the inventory service: the public REST API (PORT, default 8080),
// the internal connect/gRPC API for booking (INTERNAL_PORT, default 9090) and the hold sweeper.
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

	"github.com/quyhoaphantruong/TicketRush/pkg/eventbus"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/availability"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/bookingevents"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/grpcapi"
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
	internalPort := os.Getenv("INTERNAL_PORT")
	if internalPort == "" {
		internalPort = "9090"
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
	// Defers run last-in first-out: stop the workers, wait for them, then close the Kafka
	// clients they were using.
	closeKafka := func() {}
	defer func() { closeKafka() }()
	defer workers.Wait()
	defer stopWork()

	sw := sweeper.New(holds, sweepCfg, log.With("component", "sweeper"))
	workers.Go(func() { sw.Run(workCtx) })

	// Kafka (docs/adr/kafka.md): send our outbox to inventory.events, and read booking.events
	// to free the seats of cancelled paid bookings. Off when KAFKA_BROKERS is empty, so the
	// service still runs (and its tests pass) without a broker.
	if brokers := eventbus.BrokersFromEnv(); len(brokers) > 0 {
		closeBus, err := eventbus.Start(workCtx, &workers, pool, eventbus.Config{
			Brokers: brokers,
			Group:   "inventory",
			Produce: "inventory.events",
			Consume: []string{"booking.events"},
			Handler: bookingevents.Handler(holds, log.With("component", "booking-events")),
		}, log)
		if err != nil {
			return err
		}
		closeKafka = closeBus
	} else {
		log.Warn("KAFKA_BROKERS is empty: outbox events are not sent and booking.events is not read")
	}

	public := &http.Server{
		Addr:              ":" + port,
		Handler:           httpapi.NewRouter(holds, availability.NewService(pool), pool, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// The internal API (booking -> inventory) gets its own port, so it can never be
	// reached through the gateway's route to the public one. Unencrypted HTTP/2 (h2c) is
	// what gRPC clients speak inside the cluster; HTTP/1.1 stays on for Connect and curl.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	internal := &http.Server{
		Addr:              ":" + internalPort,
		Handler:           grpcapi.NewHandler(holds, log.With("component", "grpcapi")),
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
	// Each Shutdown stops accepting new requests and waits for in-flight ones to finish.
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
