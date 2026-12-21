package consume_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/quyhoaphantruong/TicketRush/pkg/consume"
)

const topic = "test.events"

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func cluster(t *testing.T) *kfake.Cluster {
	t.Helper()
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(1, topic, consume.DLQTopic(topic)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func newClient(t *testing.T, opts ...kgo.Opt) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	return cl
}

func groupClient(t *testing.T, c *kfake.Cluster) *kgo.Client {
	return newClient(t, consume.ClientOptions(c.ListenAddrs(), "test-group", topic)...)
}

// produce sends envelopes (or raw values) and returns the event IDs.
func produce(t *testing.T, c *kfake.Cluster, values ...[]byte) {
	t.Helper()
	cl := newClient(t, kgo.SeedBrokers(c.ListenAddrs()...))
	for _, v := range values {
		if err := cl.ProduceSync(context.Background(), &kgo.Record{Topic: topic, Key: []byte("k"), Value: v}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
}

func envelope(t *testing.T, typ string) (uuid.UUID, []byte) {
	t.Helper()
	id := uuid.New()
	b, _ := json.Marshal(map[string]any{
		"event_id": id, "event_type": typ, "aggregate_id": uuid.New(),
		"occurred_at": time.Now().UTC(), "payload": map[string]string{"hello": "world"},
	})
	return id, b
}

// pollUntil runs PollOnce until cond is true or the deadline passes.
func pollUntil(t *testing.T, c *consume.Consumer, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for !cond() {
		if ctx.Err() != nil {
			t.Fatal("timed out")
		}
		pctx, pcancel := context.WithTimeout(ctx, 500*time.Millisecond)
		c.PollOnce(pctx)
		pcancel()
	}
}

// committed returns the group's committed offset on the topic's only partition: the next
// record the group will read. -1 means nothing was committed.
func committed(t *testing.T, c *kfake.Cluster) int64 {
	t.Helper()
	adm := kadm.NewClient(newClient(t, kgo.SeedBrokers(c.ListenAddrs()...)))
	offs, err := adm.FetchOffsets(context.Background(), "test-group")
	if err != nil {
		t.Fatal(err)
	}
	o, ok := offs.Lookup(topic, 0)
	if !ok || o.Err != nil {
		return -1
	}
	return o.At
}

func dlq(t *testing.T, c *kfake.Cluster) []*kgo.Record {
	t.Helper()
	cl := newClient(t, kgo.SeedBrokers(c.ListenAddrs()...), kgo.ConsumeTopics(consume.DLQTopic(topic)),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var recs []*kgo.Record
	cl.PollFetches(ctx).EachRecord(func(r *kgo.Record) { recs = append(recs, r) })
	return recs
}

func header(r *kgo.Record, key string) string {
	for _, h := range r.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

type recorder struct {
	mu   sync.Mutex
	got  []consume.Message
	fail func(m consume.Message, call int) error
	call map[uuid.UUID]int
}

func (r *recorder) handle(_ context.Context, m consume.Message) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.call == nil {
		r.call = map[uuid.UUID]int{}
	}
	r.call[m.EventID]++
	if r.fail != nil {
		if err := r.fail(m, r.call[m.EventID]); err != nil {
			return err
		}
	}
	r.got = append(r.got, m)
	return nil
}

func (r *recorder) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.got) }

func TestHandlesInOrderAndCommits(t *testing.T) {
	c := cluster(t)
	id1, v1 := envelope(t, "A")
	id2, v2 := envelope(t, "B")
	id3, v3 := envelope(t, "C")
	produce(t, c, v1, v2, v3)

	rec := &recorder{}
	cons := consume.New(groupClient(t, c), rec.handle, consume.Config{}, quiet())
	pollUntil(t, cons, func() bool { return rec.count() == 3 })

	for i, want := range []uuid.UUID{id1, id2, id3} {
		if rec.got[i].EventID != want || rec.got[i].Topic != topic {
			t.Errorf("message %d = %+v, want event %s", i, rec.got[i], want)
		}
	}
	if string(rec.got[0].Payload) != `{"hello":"world"}` || rec.got[0].EventType != "A" {
		t.Errorf("decoded %+v", rec.got[0])
	}
	if at := committed(t, c); at != 3 {
		t.Errorf("committed offset = %d, want 3 (all handled)", at)
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	c := cluster(t)
	_, v := envelope(t, "A")
	produce(t, c, v)

	rec := &recorder{fail: func(_ consume.Message, call int) error {
		if call < 3 {
			return errors.New("db busy")
		}
		return nil
	}}
	cons := consume.New(groupClient(t, c), rec.handle, consume.Config{Tries: 5, Backoff: time.Millisecond}, quiet())
	pollUntil(t, cons, func() bool { return rec.count() == 1 })

	if d := dlq(t, c); len(d) != 0 {
		t.Errorf("%d DLQ records, want 0", len(d))
	}
	if at := committed(t, c); at != 1 {
		t.Errorf("committed offset = %d, want 1", at)
	}
}

func TestGivesUpToDLQAndMovesOn(t *testing.T) {
	c := cluster(t)
	bad, v1 := envelope(t, "Poison")
	_, v2 := envelope(t, "Fine")
	produce(t, c, v1, v2)

	rec := &recorder{fail: func(m consume.Message, _ int) error {
		if m.EventID == bad {
			return errors.New("boom")
		}
		return nil
	}}
	cons := consume.New(groupClient(t, c), rec.handle, consume.Config{Tries: 3, Backoff: time.Millisecond}, quiet())
	pollUntil(t, cons, func() bool { return rec.count() == 1 })

	if rec.call[bad] != 3 {
		t.Errorf("poison message tried %d times, want 3", rec.call[bad])
	}
	d := dlq(t, c)
	if len(d) != 1 {
		t.Fatalf("%d DLQ records, want 1", len(d))
	}
	if header(d[0], "dlq_error") != "boom" || header(d[0], "dlq_tries") != "3" || string(d[0].Value) != string(v1) {
		t.Errorf("DLQ record headers %v", d[0].Headers)
	}
	if at := committed(t, c); at != 2 {
		t.Errorf("committed offset = %d, want 2 (the poison message must not block the partition)", at)
	}
}

func TestUnreadableMessageGoesStraightToDLQ(t *testing.T) {
	c := cluster(t)
	produce(t, c, []byte("not json"))

	rec := &recorder{}
	cons := consume.New(groupClient(t, c), rec.handle, consume.Config{}, quiet())
	pollUntil(t, cons, func() bool { return len(dlq(t, c)) == 1 })

	if rec.count() != 0 || len(rec.call) != 0 {
		t.Error("handler was called for an unreadable message")
	}
}

// Shutting down in the middle of retries: the message is not committed, so it comes again.
func TestShutdownDuringRetryDoesNotCommit(t *testing.T) {
	c := cluster(t)
	_, v := envelope(t, "A")
	produce(t, c, v)

	rec := &recorder{fail: func(consume.Message, int) error { return errors.New("down") }}
	cons := consume.New(groupClient(t, c), rec.handle, consume.Config{Tries: 100, Backoff: 50 * time.Millisecond}, quiet())
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	cons.Run(ctx)

	if len(dlq(t, c)) != 0 {
		t.Error("message went to the DLQ during shutdown")
	}
	if at := committed(t, c); at != -1 {
		t.Errorf("committed offset = %d, want none: the message must come again", at)
	}
}
