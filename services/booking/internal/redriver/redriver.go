// Package redriver runs the saga's timer and crash recovery (docs/adr/saga.md): every few
// seconds it expires unpaid bookings past their 10 minutes and retries refunds that never
// started. Like inventory's hold sweeper, it is a goroutine, and SKIP LOCKED makes it safe
// to run in several pods.
package redriver

import (
	"context"
	"log/slog"
	"time"
)

// Defaults for Config.
const (
	DefaultInterval  = 5 * time.Second
	DefaultBatchSize = 50
)

// Redriver runs one pass. *booking.Service implements it.
type Redriver interface {
	RedriveBatch(ctx context.Context, limit int) (int, error)
}

// Config tunes the re-driver. Zero values mean the defaults.
type Config struct {
	Interval  time.Duration // time between passes
	BatchSize int           // most bookings of each kind per pass
}

// Loop calls RedriveBatch every Interval. Run it in its own goroutine.
type Loop struct {
	r        Redriver
	interval time.Duration
	batch    int
	log      *slog.Logger
}

func New(r Redriver, cfg Config, log *slog.Logger) *Loop {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	return &Loop{r: r, interval: cfg.Interval, batch: cfg.BatchSize, log: log}
}

// Run passes once at start (catching up after a crash or deploy), then every interval,
// until ctx is cancelled. Failures are logged by the service; the next tick tries again.
func (l *Loop) Run(ctx context.Context) {
	l.log.Info("re-driver started", "interval", l.interval.String(), "batch_size", l.batch)
	defer l.log.Info("re-driver stopped")

	t := time.NewTicker(l.interval)
	defer t.Stop()
	for {
		n, err := l.r.RedriveBatch(ctx, l.batch)
		switch {
		case ctx.Err() != nil:
			return // shutting down, not a real failure
		case err != nil:
			l.log.Warn("re-drive pass had failures", "done", n, "err", err)
		case n > 0:
			l.log.Info("re-drove bookings", "count", n)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
