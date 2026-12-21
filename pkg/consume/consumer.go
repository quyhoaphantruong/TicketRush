// Package consume runs a Kafka consumer loop with the rules from docs/adr/kafka.md:
// commit an offset only after the handler succeeded, retry a failing message with backoff,
// then park it on <topic>.dlq and move on.
//
// Delivery is at least once. Handlers make the effect happen once by deduping on EventID
// (processed_messages, in the same transaction as their change).
package consume

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Message is one decoded event envelope.
type Message struct {
	Topic       string
	EventID     uuid.UUID
	EventType   string
	AggregateID uuid.UUID
	OccurredAt  time.Time
	Payload     json.RawMessage // the event-specific part
}

// Handler handles one message. Returning an error means "not handled": it is retried, and
// after the last try it goes to the DLQ. Handlers must be idempotent.
type Handler func(ctx context.Context, m Message) error

// Config tunes the consumer. Zero values mean the defaults.
type Config struct {
	Tries   int           // attempts per message before the DLQ; default 5
	Backoff time.Duration // first retry delay, doubled each time; default 200ms
}

// DLQTopic is the dead-letter topic for a topic.
func DLQTopic(topic string) string { return topic + ".dlq" }

// ClientOptions are the options a consumer's kgo.Client needs: the group, the topics, manual
// commits, and no rebalance in the middle of handling a batch.
func ClientOptions(brokers []string, group string, topics ...string) []kgo.Opt {
	return []kgo.Opt{
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topics...),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	}
}

// Consumer polls records and hands them to a handler, one at a time, in partition order.
type Consumer struct {
	client  *kgo.Client
	handler Handler
	cfg     Config
	log     *slog.Logger
}

// New returns a consumer. Build client with ClientOptions; it is also used to produce to the DLQ.
func New(client *kgo.Client, handler Handler, cfg Config, log *slog.Logger) *Consumer {
	if cfg.Tries <= 0 {
		cfg.Tries = 5
	}
	if cfg.Backoff <= 0 {
		cfg.Backoff = 200 * time.Millisecond
	}
	return &Consumer{client: client, handler: handler, cfg: cfg, log: log.With("component", "consumer")}
}

// Run consumes until ctx is cancelled.
func (c *Consumer) Run(ctx context.Context) {
	c.log.Info("consumer started")
	defer c.log.Info("consumer stopped")
	for ctx.Err() == nil {
		c.PollOnce(ctx)
	}
}

// PollOnce handles one fetch: every record is handled (or sent to the DLQ) in order, then
// the handled records' offsets are committed. If ctx is cancelled midway, only the records
// already done are committed; the rest come again.
func (c *Consumer) PollOnce(ctx context.Context) {
	defer c.client.AllowRebalance()
	fetches := c.client.PollFetches(ctx)
	if ctx.Err() != nil {
		return
	}
	fetches.EachError(func(topic string, p int32, err error) {
		c.log.Error("fetch", "topic", topic, "partition", p, "err", err)
	})

	var done []*kgo.Record
	fetches.EachRecord(func(rec *kgo.Record) {
		if ctx.Err() != nil {
			return
		}
		if c.process(ctx, rec) {
			done = append(done, rec)
		}
	})
	if len(done) == 0 {
		return
	}
	// Use a fresh context: records that were handled must be committed even during shutdown.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.client.CommitRecords(commitCtx, done...); err != nil {
		c.log.Error("commit offsets", "err", err) // they are redelivered; handlers dedupe
	}
}

// process handles one record and reports whether its offset may be committed.
func (c *Consumer) process(ctx context.Context, rec *kgo.Record) bool {
	m, err := decode(rec)
	if err != nil {
		// Retrying won't fix a message we can't read.
		return c.deadLetter(ctx, rec, err, 0)
	}
	log := c.log.With("topic", rec.Topic, "event_type", m.EventType, "event_id", m.EventID)

	delay := c.cfg.Backoff
	for try := 1; ; try++ {
		err = c.handler(ctx, m)
		if err == nil {
			return true
		}
		if ctx.Err() != nil {
			return false // shutting down: not handled, comes again
		}
		if try == c.cfg.Tries {
			log.Error("giving up on message", "tries", try, "err", err)
			return c.deadLetter(ctx, rec, err, try)
		}
		log.Warn("handle message failed, retrying", "try", try, "err", err)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}
		delay *= 2
	}
}

// deadLetter copies the record to the DLQ with the error. Only then may its offset be committed.
func (c *Consumer) deadLetter(ctx context.Context, rec *kgo.Record, cause error, tries int) bool {
	dlq := &kgo.Record{
		Topic: DLQTopic(rec.Topic),
		Key:   rec.Key,
		Value: rec.Value,
		Headers: append(append([]kgo.RecordHeader{}, rec.Headers...),
			kgo.RecordHeader{Key: "dlq_error", Value: []byte(cause.Error())},
			kgo.RecordHeader{Key: "dlq_source", Value: []byte(fmt.Sprintf("%s/%d/%d", rec.Topic, rec.Partition, rec.Offset))},
			kgo.RecordHeader{Key: "dlq_tries", Value: []byte(strconv.Itoa(tries))},
		),
	}
	if err := c.client.ProduceSync(context.WithoutCancel(ctx), dlq).FirstErr(); err != nil {
		c.log.Error("send to DLQ failed; message will be redelivered", "topic", rec.Topic, "err", err)
		return false
	}
	c.log.Warn("message sent to DLQ", "topic", rec.Topic, "offset", rec.Offset, "err", cause)
	return true
}

type envelope struct {
	EventID     uuid.UUID       `json:"event_id"`
	EventType   string          `json:"event_type"`
	AggregateID uuid.UUID       `json:"aggregate_id"`
	OccurredAt  time.Time       `json:"occurred_at"`
	Payload     json.RawMessage `json:"payload"`
}

func decode(rec *kgo.Record) (Message, error) {
	var e envelope
	if err := json.Unmarshal(rec.Value, &e); err != nil {
		return Message{}, fmt.Errorf("decode envelope: %w", err)
	}
	if e.EventID == uuid.Nil || e.EventType == "" {
		return Message{}, errors.New("envelope has no event_id or event_type")
	}
	return Message{
		Topic: rec.Topic, EventID: e.EventID, EventType: e.EventType,
		AggregateID: e.AggregateID, OccurredAt: e.OccurredAt, Payload: e.Payload,
	}, nil
}
