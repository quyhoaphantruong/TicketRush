package cache

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
)

// Source is what the cache sits in front of. *catalog.Service implements it.
type Source interface {
	ListEvents(ctx context.Context, limit int, after string) (catalog.Page, error)
	GetEvent(ctx context.Context, id uuid.UUID) (catalog.Event, error)
	ListSeats(ctx context.Context, eventID uuid.UUID) ([]catalog.Seat, error)
}

// Catalog is a Source with cache-aside for GetEvent and ListSeats.
// The cache is only an optimisation: any Redis error is logged and the request
// goes to Postgres, so Redis being down makes us slower, never broken.
type Catalog struct {
	src   Source
	store Store
	ttl   time.Duration
	log   *slog.Logger
}

// NewCatalog wraps src. ttl bounds how stale a cached event can be after an
// edit, since nothing invalidates the cache yet.
func NewCatalog(src Source, store Store, ttl time.Duration, log *slog.Logger) *Catalog {
	return &Catalog{src: src, store: store, ttl: ttl, log: log}
}

// ListEvents is not cached (see the package comment).
func (c *Catalog) ListEvents(ctx context.Context, limit int, after string) (catalog.Page, error) {
	return c.src.ListEvents(ctx, limit, after)
}

func (c *Catalog) GetEvent(ctx context.Context, id uuid.UUID) (catalog.Event, error) {
	return cached(ctx, c, EventKey(id), func() (catalog.Event, error) { return c.src.GetEvent(ctx, id) })
}

func (c *Catalog) ListSeats(ctx context.Context, eventID uuid.UUID) ([]catalog.Seat, error) {
	return cached(ctx, c, SeatsKey(eventID), func() ([]catalog.Seat, error) { return c.src.ListSeats(ctx, eventID) })
}

// EventKey and SeatsKey are the Redis keys, one per event. The v1 lets us change
// the cached format without reading old entries.
func EventKey(id uuid.UUID) string { return "catalog:v1:event:" + id.String() }
func SeatsKey(id uuid.UUID) string { return "catalog:v1:event:" + id.String() + ":seats" }

// cached returns the value at key, or calls load and stores its result.
// Errors from load (including not found) are returned as-is and not cached.
func cached[T any](ctx context.Context, c *Catalog, key string, load func() (T, error)) (T, error) {
	b, err := c.store.Get(ctx, key)
	switch {
	case err == nil:
		var v T
		uerr := json.Unmarshal(b, &v)
		if uerr == nil {
			return v, nil
		}
		c.log.WarnContext(ctx, "cache: bad entry, reloading", "key", key, "err", uerr)
	case errors.Is(err, ErrMiss):
		c.log.DebugContext(ctx, "cache miss", "key", key)
	default:
		c.log.WarnContext(ctx, "cache get failed, using postgres", "key", key, "err", err)
	}

	v, err := load()
	if err != nil {
		return v, err
	}
	if b, err := json.Marshal(v); err != nil {
		c.log.WarnContext(ctx, "cache: marshal failed", "key", key, "err", err)
	} else if err := c.store.Set(ctx, key, b, c.ttl); err != nil {
		c.log.WarnContext(ctx, "cache set failed", "key", key, "err", err)
	}
	return v, nil
}
