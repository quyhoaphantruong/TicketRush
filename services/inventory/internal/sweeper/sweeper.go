// Package sweeper expires holds nobody paid for, so their seats show as free again
// and catalog and booking hear about it (HoldExpired). See docs/adr/hold-sweeper-cron.md.
//
// Correctness doesn't depend on it: a seat whose held_until has passed is already free
// for POST /holds. The sweeper tidies up the hold rows and sends the events.
package sweeper

import (
	"context"
	"log/slog"
	"time"
)

// Defaults for Config.
const (
	DefaultInterval  = 5 * time.Second
	DefaultBatchSize = 100
)

// Expirer runs one sweep transaction. *hold.Service implements it.
type Expirer interface {
	ExpireBatch(ctx context.Context, limit int) (int, error)
}

// Config tunes the sweeper. Zero values mean the defaults.
type Config struct {
	Interval  time.Duration // time between sweeps
	BatchSize int           // most holds per transaction
}

// Sweeper expires holds every Interval. Run it in its own goroutine.
type Sweeper struct {
	exp      Expirer
	interval time.Duration
	batch    int
	log      *slog.Logger
}

func New(exp Expirer, cfg Config, log *slog.Logger) *Sweeper {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = DefaultBatchSize
	}
	return &Sweeper{exp: exp, interval: cfg.Interval, batch: cfg.BatchSize, log: log}
}

// Run sweeps once at start, then every interval, until ctx is cancelled.
// Errors are logged and the next tick tries again: a failed batch rolled back, so
// its holds are still ACTIVE and will be picked up then.
func (s *Sweeper) Run(ctx context.Context) {
	s.log.Info("sweeper started", "interval", s.interval.String(), "batch_size", s.batch)
	defer s.log.Info("sweeper stopped")

	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		if n, err := s.Sweep(ctx); err != nil {
			if ctx.Err() != nil {
				return // shutting down, not a real failure
			}
			s.log.Error("sweep failed", "err", err, "expired", n)
		} else if n > 0 {
			s.log.Info("expired holds", "count", n)
		}

		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Sweep expires every hold that is due, one batch (one transaction) at a time, and
// returns how many it expired. Small transactions keep row locks short.
func (s *Sweeper) Sweep(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := s.exp.ExpireBatch(ctx, s.batch)
		total += n
		if err != nil {
			return total, err
		}
		// A short batch means nothing is left (or other pods have the rest locked).
		if n < s.batch || ctx.Err() != nil {
			return total, nil
		}
	}
}
