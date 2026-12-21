package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// fakeShop plays inventory and booking over HTTP, just enough for the driver: seats can be
// taken, keys replay, and every 4th request fails with 503 so the retries are exercised.
type fakeShop struct {
	mu       sync.Mutex
	n        int
	taken    map[uuid.UUID]bool
	holds    map[string]uuid.UUID // idempotency key -> hold
	bookings map[uuid.UUID]string // booking -> status
	byKey    map[string]uuid.UUID
}

func newFakeShop() *fakeShop {
	return &fakeShop{taken: map[uuid.UUID]bool{}, holds: map[string]uuid.UUID{},
		bookings: map[uuid.UUID]string{}, byKey: map[string]uuid.UUID{}}
}

func (f *fakeShop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	if f.n%4 == 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	key := r.Header.Get("Idempotency-Key")
	switch {
	case r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == "/api/v1/holds":
		if id, ok := f.holds[key]; ok {
			reply(http.StatusCreated, map[string]any{"hold_id": id})
			return
		}
		var req struct {
			SeatIDs []uuid.UUID `json:"seat_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, s := range req.SeatIDs {
			if f.taken[s] {
				reply(http.StatusConflict, map[string]any{"code": "SEAT_TAKEN"})
				return
			}
		}
		for _, s := range req.SeatIDs {
			f.taken[s] = true
		}
		id := uuid.New()
		f.holds[key] = id
		reply(http.StatusCreated, map[string]any{"hold_id": id})
	case r.URL.Path == "/api/v1/bookings":
		id, ok := f.byKey[key]
		if !ok {
			id = uuid.New()
			f.byKey[key] = id
			f.bookings[id] = "PENDING_PAYMENT"
		}
		reply(http.StatusCreated, map[string]any{"booking_id": id, "status": f.bookings[id]})
	case strings.HasSuffix(r.URL.Path, "/pay"):
		id := uuid.MustParse(strings.Split(r.URL.Path, "/")[3])
		f.bookings[id] = "CONFIRMED"
		reply(http.StatusOK, map[string]any{"status": "CONFIRMED"})
	case strings.HasSuffix(r.URL.Path, "/cancel"):
		id := uuid.MustParse(strings.Split(r.URL.Path, "/")[4])
		f.bookings[id] = "CANCELLED"
		reply(http.StatusAccepted, map[string]any{"status": "CANCELLED"})
	default:
		http.NotFound(w, r)
	}
}

func TestDriveAgainstFakes(t *testing.T) {
	d := setup(t) // the driver seeds its event into a throwaway inventory database
	shop := newFakeShop()
	srv := httptest.NewServer(shop)
	defer srv.Close()

	out := filepath.Join(t.TempDir(), "expect.jsonl")
	cfg := runConfig{
		inventoryURL: srv.URL, bookingURL: srv.URL,
		inventoryDB: connURL(d.inventory.Config()),
		purchases:   40, concurrency: 8, seats: 30,
		mix:        map[string]int{actPay: 1, actPayCancel: 1, actUnpaid: 1, actCancel: 1},
		stepBudget: 5 * time.Second, expectOut: out,
	}
	if err := drive(context.Background(), cfg); err != nil {
		t.Fatalf("drive: %v", err)
	}

	exps, err := readExpectations(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(exps) == 0 {
		t.Fatal("no expectations written")
	}
	for _, e := range exps {
		got := shop.bookings[e.BookingID]
		// The fake never moves a booking on its own, so unpaid ones are still PENDING_PAYMENT.
		if got == "PENDING_PAYMENT" && e.Why == "never paid" {
			continue
		}
		if !slices.Contains(e.AllowedFinal, got) {
			t.Errorf("booking %s: expected %v (%s), fake has %s", e.BookingID, e.AllowedFinal, e.Why, got)
		}
	}

	var seeded int
	if err := d.inventory.QueryRow(context.Background(), `SELECT count(*) FROM tickets`).Scan(&seeded); err != nil || seeded != 30 {
		t.Fatalf("seeded %d tickets (%v), want 30", seeded, err)
	}
}

func connURL(c *pgx.ConnConfig) string {
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", c.User, c.Password, c.Host, c.Port, c.Database)
}

func TestKillableReadsComposeFile(t *testing.T) {
	got, err := killable(context.Background(), "../../docker-compose.yml", []string{"booking", "inventory", "no-such-service"})
	if err != nil {
		t.Skipf("docker compose not usable here: %v", err)
	}
	if !slices.Equal(got, []string{"booking", "inventory"}) {
		t.Fatalf("killable = %v, want [booking inventory]", got)
	}
}
