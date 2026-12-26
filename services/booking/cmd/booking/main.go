// Command booking runs the booking service: the public REST API (PORT, default 8080) and
// the saga's re-driver. It calls inventory's internal API at INVENTORY_URL and payment's at
// PAYMENT_URL.
//
// DEV_FAKE_PAYMENTS=true (local development only) replaces the payment service with
// in-memory FAKE payments (internal/fakepayment) and adds POST /dev/bookings/{id}/pay to
// play a successful payment. PAYMENT_URL is then not used.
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
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/eventsin"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/httpapi"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/inventoryclient"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/paymentclient"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/redriver"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("booking stopped", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	inventoryURL := os.Getenv("INVENTORY_URL")
	if inventoryURL == "" {
		return errors.New("INVENTORY_URL is required, e.g. http://inventory:9090")
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	redriveCfg, err := redriverConfig()
	if err != nil {
		return err
	}
	devPayments := os.Getenv("DEV_FAKE_PAYMENTS") == "true"
	paymentURL := os.Getenv("PAYMENT_URL")
	if paymentURL == "" && !devPayments {
		return errors.New("PAYMENT_URL is required, e.g. http://payment:9090 (or DEV_FAKE_PAYMENTS=true for fake local payments)")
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

	// The payment service, or (DEV ONLY) fake in-memory payments plus the dev pay endpoint.
	var payments booking.Payments
	var devPay httpapi.FakePayer
	if devPayments {
		fake := fakepayment.New()
		payments, devPay = fake, fake
		log.Warn("DEV_FAKE_PAYMENTS=true: payments are FAKE and in memory, and POST /dev/bookings/{id}/pay is enabled. Never turn this on outside local development.")
		if paymentURL != "" {
			log.Warn("PAYMENT_URL is ignored while DEV_FAKE_PAYMENTS=true", "payment_url", paymentURL)
		}
	} else {
		payments = paymentclient.New(paymentURL)
	}
	bookings := booking.NewService(pool, inventoryclient.New(inventoryURL), payments, log.With("component", "saga"))

	// Background workers stop when workCtx is cancelled. The deferred Wait runs before
	// pool.Close, so a pass in progress has rolled back before the pool goes away.
	workCtx, stopWork := context.WithCancel(ctx)
	var workers sync.WaitGroup
	// Defers run last-in first-out: stop the workers, wait for them, then close the Kafka
	// clients they were using.
	closeKafka := func() {}
	defer func() { closeKafka() }()
	defer workers.Wait()
	defer stopWork()

	rd := redriver.New(bookings, redriveCfg, log.With("component", "redriver"))
	workers.Go(func() { rd.Run(workCtx) })

	// Kafka (docs/adr/kafka.md): send our outbox to booking.events, and read payment and
	// inventory events into the saga (HandleEvent). Off when KAFKA_BROKERS is empty; the
	// re-driver still finishes every booking then, only more slowly.
	if brokers := eventbus.BrokersFromEnv(); len(brokers) > 0 {
		closeBus, err := eventbus.Start(workCtx, &workers, pool, eventbus.Config{
			Brokers: brokers,
			Group:   "booking",
			Produce: "booking.events",
			Consume: []string{"payment.events", "inventory.events"},
			Handler: eventsin.Handler(bookings),
		}, log)
		if err != nil {
			return err
		}
		closeKafka = closeBus
	} else {
		log.Warn("KAFKA_BROKERS is empty: outbox events are not sent and payment/inventory events are not read")
	}

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           httpapi.NewRouter(bookings, devPay, pool, log),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      20 * time.Second, // a request may wait on inventory and payment calls
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", srv.Addr)
		errCh <- srv.ListenAndServe()
	}()

	var runErr error
	select {
	case runErr = <-errCh: // failed to start or crashed
	case <-ctx.Done():
	}

	log.Info("shutting down")
	stopWork()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Shutdown stops accepting new requests and waits for in-flight ones to finish.
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return errors.Join(runErr, fmt.Errorf("shut down: %w", err))
	}
	return runErr
}

// redriverConfig reads REDRIVE_INTERVAL (a Go duration, e.g. "5s") and REDRIVE_BATCH_SIZE.
// Unset means the re-driver's defaults.
func redriverConfig() (redriver.Config, error) {
	var cfg redriver.Config
	if v := os.Getenv("REDRIVE_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return cfg, fmt.Errorf("REDRIVE_INTERVAL must be a positive duration like 5s, got %q", v)
		}
		cfg.Interval = d
	}
	if v := os.Getenv("REDRIVE_BATCH_SIZE"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return cfg, fmt.Errorf("REDRIVE_BATCH_SIZE must be a positive integer, got %q", v)
		}
		cfg.BatchSize = n
	}
	return cfg, nil
}
