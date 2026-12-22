package ratelimit

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newLimiter(t *testing.T) (*Limiter, *miniredis.Miniredis, *bytes.Buffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { rdb.Close() })
	var logs bytes.Buffer
	return New(rdb, slog.New(slog.NewTextHandler(&logs, nil))), mr, &logs
}

func TestLimitPerWindow(t *testing.T) {
	l, mr, _ := newLimiter(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 15, 0, time.UTC) // 45s left in the window
	l.now = func() time.Time { return now }

	for i := 1; i <= 3; i++ {
		r := l.Allow(ctx, "auth", "10.0.0.1", 3)
		if !r.Allowed || r.Remaining != 3-i {
			t.Fatalf("request %d: %+v", i, r)
		}
	}
	r := l.Allow(ctx, "auth", "10.0.0.1", 3)
	if r.Allowed || r.RetryAfter != 45*time.Second {
		t.Fatalf("4th request: %+v, want refused with 45s", r)
	}

	// Other clients and other buckets have their own counters.
	if !l.Allow(ctx, "auth", "10.0.0.2", 3).Allowed || !l.Allow(ctx, "api", "10.0.0.1", 3).Allowed {
		t.Fatal("counters are not separate")
	}

	// The key expires on its own.
	key := fmt.Sprintf("rl:auth:10.0.0.1:%d", now.Truncate(time.Minute).Unix())
	if ttl := mr.TTL(key); ttl <= time.Minute || ttl > 70*time.Second {
		t.Fatalf("TTL(%s) = %v", key, ttl)
	}

	// Next window: allowed again.
	now = now.Add(45 * time.Second)
	if r := l.Allow(ctx, "auth", "10.0.0.1", 3); !r.Allowed || r.Remaining != 2 {
		t.Fatalf("next window: %+v", r)
	}
}

func TestRedisDownFailsOpen(t *testing.T) {
	l, mr, logs := newLimiter(t)
	ctx := context.Background()
	mr.Close()

	for range 20 {
		if r := l.Allow(ctx, "api", "u1", 1); !r.Allowed {
			t.Fatalf("refused while Redis is down: %+v", r)
		}
	}
	if n := strings.Count(logs.String(), "redis unavailable"); n != 1 {
		t.Fatalf("logged the outage %d times, want once per cooldown", n)
	}
}

