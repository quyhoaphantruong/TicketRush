package redriver_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/redriver"
)

type counter struct{ n atomic.Int32 }

func (c *counter) RedriveBatch(context.Context, int) (int, error) {
	if c.n.Add(1) == 2 {
		return 0, errors.New("payment down") // a failing pass must not stop the loop
	}
	return 1, nil
}

func TestRunPassesUntilCancelled(t *testing.T) {
	c := &counter{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		redriver.New(c, redriver.Config{Interval: 5 * time.Millisecond}, slog.New(slog.DiscardHandler)).Run(ctx)
		close(done)
	}()
	time.Sleep(60 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not stop after cancel")
	}
	if n := c.n.Load(); n < 3 {
		t.Fatalf("passes = %d, want at least 3 (once at start, then every tick)", n)
	}
}
