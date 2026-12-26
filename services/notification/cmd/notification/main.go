// Command notification sends an email for every BookingConfirmed, BookingCancelled,
// BookingExpired and BookingRefunded event on booking.events. It reads Kafka at
// KAFKA_BROKERS, sends over SMTP at SMTP_ADDR (Mailpit locally) and dedupes in its own
// database (DATABASE_URL). The address comes from the user service's internal API at
// USER_URL (e.g. http://user:9090). GET /healthz and /readyz on PORT (default 8080).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/pkg/eventbus"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/mailer"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/notify"
	"github.com/quyhoaphantruong/TicketRush/services/notification/internal/userclient"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("notification stopped", "err", err)
		os.Exit(1)
	}
}

type config struct {
	dbURL    string
	brokers  []string
	smtpAddr string
	mailFrom string
	port     string
	userURL  string
}

func loadConfig() (config, error) {
	c := config{
		dbURL:    os.Getenv("DATABASE_URL"),
		brokers:  eventbus.BrokersFromEnv(),
		smtpAddr: envOr("SMTP_ADDR", "localhost:1025"),
		mailFrom: envOr("MAIL_FROM", "TicketRush <no-reply@ticketrush.local>"),
		port:     envOr("PORT", "8080"),
		userURL:  os.Getenv("USER_URL"),
	}
	if c.dbURL == "" {
		return c, errors.New("DATABASE_URL is required")
	}
	// Reading booking.events is all this service does, so Kafka is not optional here.
	if len(c.brokers) == 0 {
		return c, errors.New("KAFKA_BROKERS is required, e.g. redpanda:9092")
	}
	if c.userURL == "" {
		return c, errors.New("USER_URL is required (the user service's internal API), e.g. http://user:9090")
	}
	return c, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

type pinger interface {
	Ping(ctx context.Context) error
}

// newMux has only the probes. /readyz needs the database; /healthz doesn't, because failing
// it restarts the pod, which fixes nothing when the database is what is down.
func newMux(db pinger, log *slog.Logger) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			log.WarnContext(r.Context(), "not ready: database unreachable", "err", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func run(log *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	smtp, err := mailer.NewSMTP(cfg.smtpAddr, cfg.mailFrom)
	if err != nil {
		return err
	}

	// Cancelled on SIGINT/SIGTERM (Kubernetes sends SIGTERM before killing the pod).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return err
	}

	// The consumer stops when workCtx is cancelled. Defers run last-in first-out: stop it,
	// wait for it (an email in progress finishes and is recorded), close the Kafka client,
	// then the pool.
	workCtx, stopWork := context.WithCancel(ctx)
	var workers sync.WaitGroup
	closeKafka := func() {}
	defer func() { closeKafka() }()
	defer workers.Wait()
	defer stopWork()

	notifier := notify.New(pool, smtp, userclient.New(cfg.userURL), log.With("component", "notify"))
	closeBus, err := eventbus.Start(workCtx, &workers, pool, eventbus.Config{
		Brokers: cfg.brokers,
		Group:   "notification",
		Consume: []string{"booking.events"},
		Handler: notifier.Handle,
	}, log)
	if err != nil {
		return err
	}
	closeKafka = closeBus
	log.Info("consuming booking.events", "smtp", cfg.smtpAddr, "from", cfg.mailFrom, "users", cfg.userURL)

	mux := newMux(pool, log)
	srv := &http.Server{
		Addr:              ":" + cfg.port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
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
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return errors.Join(runErr, fmt.Errorf("shut down: %w", err))
	}
	return runErr
}
