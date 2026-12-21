// Package outbox publishes a service's outbox rows to Kafka (the relay from docs/adr/kafka.md).
//
// Every service has the same outbox table, written in the same transaction as the change an
// event describes. The relay sends those rows afterwards: at least once, in creation order per
// aggregate (the Kafka key), and safely with several pods running.
package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Config tunes the relay. Zero values mean the defaults.
type Config struct {
	Topic     string        // e.g. "booking.events"; required
	Interval  time.Duration // how often to look for new rows; default 500ms
	BatchSize int           // rows per transaction; default 100
	Retention time.Duration // published rows older than this are deleted; default 24h
	// ProduceTimeout bounds how long one batch waits for Kafka; default 10s. While it waits,
	// the batch's transaction is open, so a Kafka outage must not keep it open for long.
	ProduceTimeout time.Duration
}

// Relay moves outbox rows to Kafka.
type Relay struct {
	pool   *pgxpool.Pool
	client *kgo.Client
	cfg    Config
	log    *slog.Logger
}

// New returns a relay. The client must be able to produce to cfg.Topic.
func New(pool *pgxpool.Pool, client *kgo.Client, cfg Config, log *slog.Logger) (*Relay, error) {
	if cfg.Topic == "" {
		return nil, errors.New("outbox: topic is required")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 500 * time.Millisecond
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 100
	}
	if cfg.Retention <= 0 {
		cfg.Retention = 24 * time.Hour
	}
	if cfg.ProduceTimeout <= 0 {
		cfg.ProduceTimeout = 10 * time.Second
	}
	return &Relay{pool: pool, client: client, cfg: cfg, log: log.With("component", "outbox-relay", "topic", cfg.Topic)}, nil
}

// Run publishes until ctx is cancelled. Errors are logged and retried on the next tick:
// the rows stay unpublished, so nothing is lost.
func (r *Relay) Run(ctx context.Context) {
	r.log.Info("outbox relay started", "interval", r.cfg.Interval)
	defer r.log.Info("outbox relay stopped")

	tick := time.NewTicker(r.cfg.Interval)
	defer tick.Stop()
	lastCleanup := time.Now()
	for {
		if _, err := r.Drain(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("publish outbox", "err", err)
		}
		if time.Since(lastCleanup) > time.Hour {
			if n, err := r.Cleanup(ctx); err != nil && ctx.Err() == nil {
				r.log.Error("clean up outbox", "err", err)
			} else if n > 0 {
				r.log.Info("deleted old outbox rows", "count", n)
			}
			lastCleanup = time.Now()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Drain publishes batches until the outbox is empty (or a batch fails). It returns how
// many rows it published.
func (r *Relay) Drain(ctx context.Context) (int, error) {
	total := 0
	for {
		n, err := r.PublishBatch(ctx)
		total += n
		if err != nil || n < r.cfg.BatchSize {
			return total, err
		}
	}
}

type outboxRow struct {
	id          uuid.UUID
	aggregateID uuid.UUID
	eventType   string
	payload     []byte
}

// PublishBatch sends one batch in one transaction:
// lock unpublished rows (SKIP LOCKED, so pods never share a row), produce them, wait for
// Kafka to acknowledge every one, then mark them published.
// A crash after Kafka's ack and before COMMIT sends the rows again: consumers dedupe.
func (r *Relay) PublishBatch(ctx context.Context) (int, error) {
	var n int
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, aggregate_id, event_type, payload FROM outbox
			WHERE published_at IS NULL
			ORDER BY created_at
			LIMIT $1
			FOR UPDATE SKIP LOCKED`, r.cfg.BatchSize)
		if err != nil {
			return fmt.Errorf("fetch unpublished: %w", err)
		}
		batch, err := pgx.CollectRows(rows, func(cr pgx.CollectableRow) (outboxRow, error) {
			var o outboxRow
			err := cr.Scan(&o.id, &o.aggregateID, &o.eventType, &o.payload)
			return o, err
		})
		if err != nil {
			return fmt.Errorf("scan outbox: %w", err)
		}
		if len(batch) == 0 {
			return nil
		}

		records := make([]*kgo.Record, len(batch))
		ids := make([]uuid.UUID, len(batch))
		for i, o := range batch {
			records[i] = &kgo.Record{
				Topic:   r.cfg.Topic,
				Key:     []byte(o.aggregateID.String()),
				Value:   o.payload,
				Headers: []kgo.RecordHeader{{Key: "event_type", Value: []byte(o.eventType)}},
			}
			ids[i] = o.id
		}
		// The producer keeps records with the same key in order (one partition, idempotent
		// producer), so a booking's events arrive in the order they were written.
		// If Kafka doesn't answer in time, roll back and try again next tick. A record that
		// still gets through later is sent again then: consumers dedupe.
		produceCtx, cancel := context.WithTimeout(ctx, r.cfg.ProduceTimeout)
		defer cancel()
		if err := r.client.ProduceSync(produceCtx, records...).FirstErr(); err != nil {
			return fmt.Errorf("produce: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE outbox SET published_at = now() WHERE id = ANY($1)`, ids); err != nil {
			return fmt.Errorf("mark published: %w", err)
		}
		n = len(batch)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Cleanup deletes published rows older than the retention.
func (r *Relay) Cleanup(ctx context.Context) (int64, error) {
	tag, err := r.pool.Exec(ctx,
		`DELETE FROM outbox WHERE published_at IS NOT NULL AND published_at < now() - $1::interval`,
		r.cfg.Retention.String())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
