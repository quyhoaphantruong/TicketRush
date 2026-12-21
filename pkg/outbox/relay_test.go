package outbox_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/quyhoaphantruong/TicketRush/pkg/outbox"
)

const topic = "test.events"

var pool *pgxpool.Pool

// Same table as every service's outbox (services/*/db/migrations/000001_init.up.sql).
const schema = `
CREATE TABLE outbox (
    id           uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    aggregate_id uuid        NOT NULL,
    event_type   text        NOT NULL,
    payload      jsonb       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);`

// TestMain creates a throwaway database in the docker compose Postgres (like the services'
// internal/testdb) and drops it afterwards.
func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	ctx := context.Background()
	adminURL := os.Getenv("TEST_DATABASE_URL")
	if adminURL == "" {
		adminURL = "postgres://ticketrush:ticketrush@localhost:5432/postgres?sslmode=disable"
	}
	admin, err := pgx.Connect(ctx, adminURL)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connect (is `docker compose up -d postgres` running?):", err)
		return 1
	}
	defer admin.Close(ctx)
	name := pgx.Identifier{fmt.Sprintf("pkg_outbox_test_%d", os.Getpid())}.Sanitize()
	if _, err := admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")

	cfg := admin.Config()
	dsn := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Password, cfg.Host, cfg.Port,
		fmt.Sprintf("pkg_outbox_test_%d", os.Getpid()))
	pc, _ := pgxpool.ParseConfig(dsn)
	pc.MaxConns = 10
	pool, err = pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, schema); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func cluster(t *testing.T) *kfake.Cluster {
	t.Helper()
	c, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(3, topic))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func client(t *testing.T, c *kfake.Cluster, opts ...kgo.Opt) *kgo.Client {
	t.Helper()
	cl, err := kgo.NewClient(append([]kgo.Opt{kgo.SeedBrokers(c.ListenAddrs()...)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	return cl
}

func reset(t *testing.T) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE outbox`); err != nil {
		t.Fatal(err)
	}
}

// insert adds n events for one aggregate, in order, and returns their event IDs.
func insert(t *testing.T, agg uuid.UUID, n int) []uuid.UUID {
	t.Helper()
	ids := make([]uuid.UUID, n)
	for i := range n {
		ids[i] = uuid.New()
		body, _ := json.Marshal(map[string]any{"event_id": ids[i], "event_type": "Thing", "aggregate_id": agg, "payload": map[string]int{"seq": i}})
		// created_at from clock_timestamp() so rows inserted in one test are strictly ordered.
		if _, err := pool.Exec(context.Background(),
			`INSERT INTO outbox (aggregate_id, event_type, payload, created_at) VALUES ($1, 'Thing', $2, clock_timestamp())`, agg, body); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

func unpublished(t *testing.T) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox WHERE published_at IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// readAll reads every record on the topic.
func readAll(t *testing.T, c *kfake.Cluster, want int) []*kgo.Record {
	t.Helper()
	cl := client(t, c, kgo.ConsumeTopics(topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var recs []*kgo.Record
	for len(recs) < want && ctx.Err() == nil {
		cl.PollFetches(ctx).EachRecord(func(r *kgo.Record) { recs = append(recs, r) })
	}
	// Make sure nothing extra (duplicates) arrives.
	extra, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	cl.PollFetches(extra).EachRecord(func(r *kgo.Record) { recs = append(recs, r) })
	return recs
}

func eventID(t *testing.T, r *kgo.Record) uuid.UUID {
	t.Helper()
	var e struct {
		EventID uuid.UUID `json:"event_id"`
	}
	if err := json.Unmarshal(r.Value, &e); err != nil {
		t.Fatal(err)
	}
	return e.EventID
}

func TestPublish_OrderKeyAndMark(t *testing.T) {
	reset(t)
	c := cluster(t)
	r, err := outbox.New(pool, client(t, c), outbox.Config{Topic: topic, BatchSize: 4}, quiet())
	if err != nil {
		t.Fatal(err)
	}
	agg := uuid.New()
	want := insert(t, agg, 10)

	n, err := r.Drain(context.Background())
	if err != nil || n != 10 {
		t.Fatalf("Drain = %d, %v; want 10, nil", n, err)
	}
	if u := unpublished(t); u != 0 {
		t.Errorf("%d rows still unpublished", u)
	}

	recs := readAll(t, c, 10)
	if len(recs) != 10 {
		t.Fatalf("got %d records, want 10", len(recs))
	}
	for i, rec := range recs {
		if string(rec.Key) != agg.String() {
			t.Errorf("record %d key = %s, want the aggregate ID", i, rec.Key)
		}
		if got := eventID(t, rec); got != want[i] {
			t.Errorf("record %d = %s, want %s (order per aggregate)", i, got, want[i])
		}
		if len(rec.Headers) == 0 || rec.Headers[0].Key != "event_type" || string(rec.Headers[0].Value) != "Thing" {
			t.Errorf("record %d headers = %v", i, rec.Headers)
		}
	}
	// Nothing left: a second drain sends nothing.
	if n, err := r.Drain(context.Background()); err != nil || n != 0 {
		t.Errorf("second Drain = %d, %v; want 0", n, err)
	}
}

// Several pods run the relay: SKIP LOCKED means each row is sent by exactly one of them.
func TestPublish_ConcurrentRelaysSendEachRowOnce(t *testing.T) {
	reset(t)
	c := cluster(t)
	var want []uuid.UUID
	for range 10 {
		want = append(want, insert(t, uuid.New(), 10)...)
	}

	var wg sync.WaitGroup
	for range 4 {
		r, err := outbox.New(pool, client(t, c), outbox.Config{Topic: topic, BatchSize: 7}, quiet())
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			if _, err := r.Drain(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	recs := readAll(t, c, len(want))
	seen := map[uuid.UUID]int{}
	for _, rec := range recs {
		seen[eventID(t, rec)]++
	}
	if len(recs) != len(want) || len(seen) != len(want) {
		t.Fatalf("got %d records (%d distinct), want %d each once", len(recs), len(seen), len(want))
	}
}

// If Kafka doesn't acknowledge, the transaction rolls back and the rows stay for next time.
// The client here has franz-go's defaults (retry forever): the relay's own ProduceTimeout is
// what stops the batch, so its transaction doesn't stay open for the whole outage.
func TestPublish_KafkaDownKeepsRows(t *testing.T) {
	reset(t)
	c := cluster(t)
	r, _ := outbox.New(pool, client(t, c), outbox.Config{Topic: topic, ProduceTimeout: time.Second}, quiet())
	insert(t, uuid.New(), 3)
	c.Close()

	start := time.Now()
	if _, err := r.Drain(context.Background()); err == nil {
		t.Fatal("Drain succeeded with Kafka down")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Drain took %v with Kafka down, want about the 1s ProduceTimeout", took)
	}
	if u := unpublished(t); u != 3 {
		t.Errorf("%d unpublished rows, want all 3 kept", u)
	}
}

func TestCleanup(t *testing.T) {
	reset(t)
	ctx := context.Background()
	insert(t, uuid.New(), 3)
	// One old published row, one recent published row, one unpublished.
	if _, err := pool.Exec(ctx, `
		UPDATE outbox SET published_at = now() - interval '2 days'
		WHERE id = (SELECT id FROM outbox ORDER BY created_at LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE outbox SET published_at = now()
		WHERE id = (SELECT id FROM outbox WHERE published_at IS NULL ORDER BY created_at LIMIT 1)`); err != nil {
		t.Fatal(err)
	}
	r, _ := outbox.New(pool, nil, outbox.Config{Topic: topic}, quiet())
	n, err := r.Cleanup(ctx)
	if err != nil || n != 1 {
		t.Fatalf("Cleanup = %d, %v; want 1", n, err)
	}
	var left int
	pool.QueryRow(ctx, `SELECT count(*) FROM outbox`).Scan(&left)
	if left != 2 {
		t.Errorf("%d rows left, want 2", left)
	}
}
