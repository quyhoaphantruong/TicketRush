package eventbus_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/pkg/eventbus"
)

func TestBrokersFromEnv(t *testing.T) {
	t.Setenv("KAFKA_BROKERS", "")
	if b := eventbus.BrokersFromEnv(); b != nil {
		t.Errorf("empty env = %v, want nil", b)
	}
	t.Setenv("KAFKA_BROKERS", " a:1,b:2 ")
	if b := eventbus.BrokersFromEnv(); len(b) != 2 || b[0] != "a:1" || b[1] != "b:2" {
		t.Errorf("got %v", b)
	}
}

func TestStart_Validation(t *testing.T) {
	var wg sync.WaitGroup
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if _, err := eventbus.Start(context.Background(), &wg, nil, eventbus.Config{}, log); err == nil {
		t.Error("no brokers: want an error")
	}
	if _, err := eventbus.Start(context.Background(), &wg, nil, eventbus.Config{Brokers: []string{"x:1"}, Consume: []string{"t"}}, log); err == nil {
		t.Error("consume without handler: want an error")
	}
}

// The consumer side starts, receives a message and stops cleanly. (The relay side is
// covered by pkg/outbox's tests against Postgres.)
func TestStart_Consumes(t *testing.T) {
	c, err := kfake.NewCluster(kfake.SeedTopics(1, "t", "t.dlq"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	got := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	closeFn, err := eventbus.Start(ctx, &wg, nil, eventbus.Config{
		Brokers: c.ListenAddrs(), Group: "g", Consume: []string{"t"},
		Handler: func(_ context.Context, m consume.Message) error { got <- m.EventType; return nil },
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	p, _ := kgo.NewClient(kgo.SeedBrokers(c.ListenAddrs()...))
	defer p.Close()
	v := `{"event_id":"8d0f5f5e-8a51-4f6c-9d1e-2f1f0f9e2a11","event_type":"Hello","aggregate_id":"8d0f5f5e-8a51-4f6c-9d1e-2f1f0f9e2a12","payload":{}}`
	if err := p.ProduceSync(context.Background(), &kgo.Record{Topic: "t", Value: []byte(v)}).FirstErr(); err != nil {
		t.Fatal(err)
	}
	select {
	case typ := <-got:
		if typ != "Hello" {
			t.Errorf("got %s", typ)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no message")
	}
	cancel()
	wg.Wait()
	closeFn()
}
