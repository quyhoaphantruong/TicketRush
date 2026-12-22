// Package ratelimit counts requests per client in Redis, so every gateway pod shares the
// same counters (docs/adr/auth.md).
//
// It is a fixed one-minute window: INCR rl:<bucket>:<who>:<minute>, with an EXPIRE so old
// windows clean themselves up. A client can get up to twice the limit across a minute
// boundary, which is fine for slowing down abuse.
//
// Redis being down must not take the site down: the limiter then lets every request
// through (fail open) and skips Redis for a few seconds before trying again.
package ratelimit

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

const window = time.Minute

// Result is the outcome of one check.
type Result struct {
	Allowed bool
	Limit   int
	// Remaining requests in this window (0 when refused).
	Remaining int
	// RetryAfter is the time until the window ends. Set when refused.
	RetryAfter time.Duration
}

// Limiter checks limits against Redis.
type Limiter struct {
	rdb      redis.UniversalClient
	log      *slog.Logger
	now      func() time.Time
	cooldown time.Duration

	mu        sync.Mutex
	skipUntil time.Time
}

// New returns a Limiter. rdb should have short timeouts: every request waits on it.
func New(rdb redis.UniversalClient, log *slog.Logger) *Limiter {
	return &Limiter{rdb: rdb, log: log, now: time.Now, cooldown: 5 * time.Second}
}

// Allow counts one request for who in bucket and says whether it is within limit.
func (l *Limiter) Allow(ctx context.Context, bucket, who string, limit int) Result {
	now := l.now()
	open := Result{Allowed: true, Limit: limit, Remaining: limit}
	if l.skipping(now) {
		return open
	}

	start := now.Truncate(window)
	key := fmt.Sprintf("rl:%s:%s:%d", bucket, who, start.Unix())
	pipe := l.rdb.Pipeline()
	incr := pipe.Incr(ctx, key)
	// A little longer than the window, so a key never vanishes mid-window.
	pipe.Expire(ctx, key, window+5*time.Second)
	if _, err := pipe.Exec(ctx); err != nil {
		l.failOpen(now, err)
		return open
	}

	count := int(incr.Val())
	if count > limit {
		retry := start.Add(window).Sub(now)
		if retry < time.Second {
			retry = time.Second
		}
		return Result{Allowed: false, Limit: limit, Remaining: 0, RetryAfter: retry}
	}
	return Result{Allowed: true, Limit: limit, Remaining: limit - count}
}

func (l *Limiter) skipping(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return now.Before(l.skipUntil)
}

func (l *Limiter) failOpen(now time.Time, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Before(l.skipUntil) {
		return // another request already logged this outage
	}
	l.skipUntil = now.Add(l.cooldown)
	l.log.Warn("rate limiter: redis unavailable, letting requests through", "err", err, "retry_in", l.cooldown.String())
}
