package cache_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/cache"
	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
)

// fakeSource counts calls, so tests can tell a cache hit from a Postgres read.
type fakeSource struct {
	event      catalog.Event
	seats      []catalog.Seat
	err        error
	eventCalls int
	seatCalls  int
	listCalls  int
}

func (f *fakeSource) ListEvents(context.Context, int, string) (catalog.Page, error) {
	f.listCalls++
	return catalog.Page{Items: []catalog.EventSummary{}}, f.err
}

func (f *fakeSource) GetEvent(context.Context, uuid.UUID) (catalog.Event, error) {
	f.eventCalls++
	return f.event, f.err
}

func (f *fakeSource) ListSeats(context.Context, uuid.UUID) ([]catalog.Seat, error) {
	f.seatCalls++
	return f.seats, f.err
}

var (
	eventID = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	ttl     = 5 * time.Minute
)

func sampleSource() *fakeSource {
	return &fakeSource{
		event: catalog.Event{
			ID: eventID, Name: "Swan Lake", Status: "ACTIVE",
			StartsAt:    time.Date(2027, 3, 20, 13, 0, 0, 0, time.UTC),
			SalesOpenAt: time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC),
			Venue:       catalog.Venue{ID: uuid.New(), Name: "Opera", Address: "1 Square", City: "HCMC"},
		},
		seats: []catalog.Seat{
			{ID: uuid.New(), RowLabel: "A", SeatNumber: 1, SeatType: "VIP"},
			{ID: uuid.New(), RowLabel: "A", SeatNumber: 2, SeatType: "VIP"},
		},
	}
}

// newCatalog returns a cached catalog over miniredis, and the log output.
func newCatalog(t *testing.T, src cache.Source) (*cache.Catalog, *miniredis.Miniredis, *bytes.Buffer) {
	t.Helper()
	mr := miniredis.RunT(t)
	// No retries and short timeouts, like main.go, so the "Redis down" test is fast.
	rdb := redis.NewClient(&redis.Options{
		Addr: mr.Addr(), MaxRetries: -1, DialerRetries: 1,
		DialTimeout: 100 * time.Millisecond, ReadTimeout: 100 * time.Millisecond, WriteTimeout: 100 * time.Millisecond,
	})
	t.Cleanup(func() { rdb.Close() })
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return cache.NewCatalog(src, cache.NewRedis(rdb), ttl, log), mr, &logs
}

func TestGetEvent_MissThenHit(t *testing.T) {
	src := sampleSource()
	c, mr, logs := newCatalog(t, src)
	ctx := context.Background()

	first, err := c.GetEvent(ctx, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if src.eventCalls != 1 || !bytes.Contains(logs.Bytes(), []byte("cache miss")) {
		t.Fatalf("first call: source calls = %d, logs %q; want 1 call and a logged miss", src.eventCalls, logs)
	}
	if !mr.Exists(cache.EventKey(eventID)) {
		t.Fatal("event not stored in Redis")
	}
	if got := mr.TTL(cache.EventKey(eventID)); got != ttl {
		t.Errorf("TTL = %v, want %v", got, ttl)
	}

	second, err := c.GetEvent(ctx, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if src.eventCalls != 1 {
		t.Fatalf("second call reached the source; calls = %d, want 1", src.eventCalls)
	}
	if !second.StartsAt.Equal(first.StartsAt) || second.Venue != first.Venue || second.Name != first.Name {
		t.Errorf("cached event %+v differs from %+v", second, first)
	}
}

func TestListSeats_MissThenHit(t *testing.T) {
	src := sampleSource()
	c, mr, _ := newCatalog(t, src)
	ctx := context.Background()

	for range 3 {
		seats, err := c.ListSeats(ctx, eventID)
		if err != nil {
			t.Fatal(err)
		}
		if len(seats) != 2 || seats[0] != src.seats[0] || seats[1] != src.seats[1] {
			t.Fatalf("seats = %+v, want %+v", seats, src.seats)
		}
	}
	if src.seatCalls != 1 {
		t.Fatalf("source calls = %d, want 1", src.seatCalls)
	}
	if !mr.Exists(cache.SeatsKey(eventID)) {
		t.Fatal("seats not stored in Redis")
	}
}

func TestExpiredEntryIsReloaded(t *testing.T) {
	src := sampleSource()
	c, mr, _ := newCatalog(t, src)
	ctx := context.Background()

	if _, err := c.GetEvent(ctx, eventID); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(ttl + time.Second)
	if _, err := c.GetEvent(ctx, eventID); err != nil {
		t.Fatal(err)
	}
	if src.eventCalls != 2 {
		t.Fatalf("source calls = %d, want 2 after the TTL passed", src.eventCalls)
	}
}

func TestNotFoundIsNotCached(t *testing.T) {
	src := &fakeSource{err: catalog.ErrEventNotFound}
	c, mr, _ := newCatalog(t, src)

	for range 2 {
		if _, err := c.GetEvent(context.Background(), eventID); !errors.Is(err, catalog.ErrEventNotFound) {
			t.Fatalf("err = %v, want ErrEventNotFound", err)
		}
	}
	if src.eventCalls != 2 || mr.Exists(cache.EventKey(eventID)) {
		t.Fatalf("source calls = %d, key exists = %v; want 2 and false", src.eventCalls, mr.Exists(cache.EventKey(eventID)))
	}
}

func TestBadEntryIsReloaded(t *testing.T) {
	src := sampleSource()
	c, mr, logs := newCatalog(t, src)
	if err := mr.Set(cache.EventKey(eventID), "not json"); err != nil {
		t.Fatal(err)
	}

	ev, err := c.GetEvent(context.Background(), eventID)
	if err != nil || ev.Name != "Swan Lake" || src.eventCalls != 1 {
		t.Fatalf("got %+v, %v, calls %d; want the source's event", ev, err, src.eventCalls)
	}
	if !bytes.Contains(logs.Bytes(), []byte("bad entry")) {
		t.Errorf("bad entry not logged: %s", logs)
	}
}

func TestRedisDown_FallsBackToSource(t *testing.T) {
	src := sampleSource()
	c, mr, logs := newCatalog(t, src)
	mr.Close()
	ctx := context.Background()

	ev, err := c.GetEvent(ctx, eventID)
	if err != nil || ev.Name != "Swan Lake" {
		t.Fatalf("GetEvent = %+v, %v; want the event from the source", ev, err)
	}
	seats, err := c.ListSeats(ctx, eventID)
	if err != nil || len(seats) != 2 {
		t.Fatalf("ListSeats = %+v, %v; want the seats from the source", seats, err)
	}
	if src.eventCalls != 1 || src.seatCalls != 1 {
		t.Errorf("source calls = %d, %d; want 1, 1", src.eventCalls, src.seatCalls)
	}
	for _, msg := range []string{"cache get failed", "cache set failed"} {
		if !bytes.Contains(logs.Bytes(), []byte(msg)) {
			t.Errorf("%q not logged: %s", msg, logs)
		}
	}
}

func TestListEventsIsNotCached(t *testing.T) {
	src := sampleSource()
	c, mr, _ := newCatalog(t, src)

	for range 2 {
		if _, err := c.ListEvents(context.Background(), 20, ""); err != nil {
			t.Fatal(err)
		}
	}
	if src.listCalls != 2 || len(mr.Keys()) != 0 {
		t.Fatalf("source calls = %d, keys = %v; want 2 calls and nothing cached", src.listCalls, mr.Keys())
	}
}
