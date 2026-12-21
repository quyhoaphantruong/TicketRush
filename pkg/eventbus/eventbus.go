// Package eventbus wires a service to Kafka in one call: the outbox relay for the topic it
// produces, and one consumer group for the topics it reads.
package eventbus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
	"github.com/quyhoaphantruong/TicketRush/pkg/outbox"
)

// Config says what a service sends and reads.
type Config struct {
	Brokers []string // from KAFKA_BROKERS
	Group   string   // consumer group, normally the service name

	Produce string // topic the outbox relay sends to, e.g. "booking.events"; "" = no relay

	Consume []string        // topics to read; empty = no consumer
	Handler consume.Handler // required if Consume is set

	Relay    outbox.Config  // Topic is filled in from Produce
	Consumer consume.Config // retries and backoff
}

// BrokersFromEnv reads KAFKA_BROKERS ("host:port,host:port"). Empty means Kafka is off.
func BrokersFromEnv() []string {
	v := strings.TrimSpace(os.Getenv("KAFKA_BROKERS"))
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// Start runs the relay and the consumer on wg until ctx is cancelled. The returned close
// function closes the Kafka clients; call it after wg.Wait().
func Start(ctx context.Context, wg *sync.WaitGroup, pool *pgxpool.Pool, cfg Config, log *slog.Logger) (closeFn func(), err error) {
	if len(cfg.Brokers) == 0 {
		return nil, errors.New("eventbus: no brokers")
	}
	var clients []*kgo.Client
	closeAll := func() {
		for _, c := range clients {
			c.Close()
		}
	}
	defer func() {
		if err != nil {
			closeAll() // the clients made before the error
		}
	}()

	if cfg.Produce != "" {
		producer, err := kgo.NewClient(kgo.SeedBrokers(cfg.Brokers...))
		if err != nil {
			return nil, fmt.Errorf("kafka producer: %w", err)
		}
		clients = append(clients, producer)
		rc := cfg.Relay
		rc.Topic = cfg.Produce
		relay, err := outbox.New(pool, producer, rc, log)
		if err != nil {
			return nil, err
		}
		wg.Go(func() { relay.Run(ctx) })
	}

	if len(cfg.Consume) > 0 {
		if cfg.Handler == nil || cfg.Group == "" {
			return nil, errors.New("eventbus: consuming needs a group and a handler")
		}
		consumer, err := kgo.NewClient(consume.ClientOptions(cfg.Brokers, cfg.Group, cfg.Consume...)...)
		if err != nil {
			return nil, fmt.Errorf("kafka consumer: %w", err)
		}
		clients = append(clients, consumer)
		c := consume.New(consumer, cfg.Handler, cfg.Consumer, log.With("group", cfg.Group, "topics", cfg.Consume))
		wg.Go(func() { c.Run(ctx) })
	}
	return closeAll, nil
}
