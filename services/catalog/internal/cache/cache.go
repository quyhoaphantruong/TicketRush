// Package cache adds a Redis cache-aside layer in front of the catalog.
//
// Event details and seat layouts almost never change and are read on every page
// view, so they are cached per event. The event list is not: it is paginated and
// changes when events are added, so caching it would mean invalidating every page.
package cache

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrMiss: the key is not in the cache.
var ErrMiss = errors.New("cache miss")

// Store is a byte cache with expiry. *Redis implements it.
type Store interface {
	Get(ctx context.Context, key string) ([]byte, error) // ErrMiss if absent
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
}

// Redis is a Store backed by go-redis.
type Redis struct {
	client redis.UniversalClient
}

func NewRedis(client redis.UniversalClient) *Redis {
	return &Redis{client: client}
}

func (r *Redis) Get(ctx context.Context, key string) ([]byte, error) {
	b, err := r.client.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrMiss
	}
	return b, err
}

func (r *Redis) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return r.client.Set(ctx, key, value, ttl).Err()
}
