package booking_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/db"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

var ctx = context.Background()

type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	svc  *booking.Service
	inv  *fakeInventory
	pay  *testPayments
}

// newEnv empties the tables (RedriveBatch looks at every booking, so leftovers from
// another test would be picked up with the wrong fakes) and wires a service to new fakes.
func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testdb.Pool(t)
	if _, err := pool.Exec(ctx, `TRUNCATE bookings, booking_items, outbox, processed_messages`); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, pool: pool, inv: newFakeInventory(), pay: newTestPayments()}
	e.svc = e.newService()
	return e
}

// newService is another "pod" sharing the database and the fakes.
func (e *env) newService() *booking.Service {
	return booking.NewService(e.pool, e.inv, e.pay, slog.New(slog.DiscardHandler))
}

// book creates a PENDING_PAYMENT booking for a new 2-seat hold of user.
func (e *env) book(user uuid.UUID) (booking.Hold, booking.Created) {
	e.t.Helper()
	h := e.inv.addHold(user, 2)
	c, err := e.svc.Create(ctx, booking.CreateInput{UserID: user, HoldID: h.ID, IdempotencyKey: uuid.NewString()})
	if err != nil {
		e.t.Fatalf("create booking: %v", err)
	}
	return h, c
}

// expireNow moves the booking's timer into the past, as if 10 minutes went by.
func (e *env) expireNow(id uuid.UUID) {
	e.t.Helper()
	if _, err := e.pool.Exec(ctx, `UPDATE bookings SET expires_at = now() - interval '1 minute' WHERE id = $1`, id); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) row(id uuid.UUID) db.Booking {
	e.t.Helper()
	b, err := db.New(e.pool).GetBooking(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) wantStatus(id uuid.UUID, want string) {
	e.t.Helper()
	if got := e.row(id).Status; got != want {
		e.t.Fatalf("booking status = %s, want %s", got, want)
	}
}

type outboxEvent struct {
	EventType string `json:"event_type"`
	Payload   struct {
		BookingID uuid.UUID   `json:"booking_id"`
		SeatIDs   []uuid.UUID `json:"seat_ids"`
		Status    string      `json:"status"`
		Reason    string      `json:"reason"`
		Paid      bool        `json:"paid"`
	} `json:"payload"`
}

// events returns the booking's outbox events, oldest first.
func (e *env) events(id uuid.UUID) []outboxEvent {
	e.t.Helper()
	rows, err := e.pool.Query(ctx, `SELECT payload FROM outbox WHERE aggregate_id = $1 ORDER BY created_at`, id)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []outboxEvent
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			e.t.Fatal(err)
		}
		var ev outboxEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, ev)
	}
	return out
}

// wantEvents checks the booking's outbox event types, in order.
func (e *env) wantEvents(id uuid.UUID, types ...string) []outboxEvent {
	e.t.Helper()
	evs := e.events(id)
	got := make([]string, len(evs))
	for i, ev := range evs {
		got[i] = ev.EventType
	}
	if len(got) != len(types) {
		e.t.Fatalf("outbox events = %v, want %v", got, types)
	}
	for i := range got {
		if got[i] != types[i] {
			e.t.Fatalf("outbox events = %v, want %v", got, types)
		}
	}
	return evs
}

func (e *env) redrive() int {
	e.t.Helper()
	n, err := e.svc.RedriveBatch(ctx, 50)
	if err != nil {
		e.t.Fatalf("redrive: %v", err)
	}
	return n
}
