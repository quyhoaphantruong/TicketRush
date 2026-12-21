package availability_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/availability"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

func TestGet(t *testing.T) {
	pool := testdb.Pool(t)
	ctx := context.Background()
	eventID, seats := testdb.SeedEvent(t, pool, 4, 5000)
	holds := hold.NewService(pool)

	// seat 0: free. seat 1: held. seat 2: booked. seat 3: held, but the grace period is over.
	if _, err := holds.Create(ctx, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[1:2], IdempotencyKey: uuid.NewString()}); err != nil {
		t.Fatal(err)
	}
	booked, err := holds.Create(ctx, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[2:3], IdempotencyKey: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if err := holds.Confirm(ctx, booked.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}
	stale, err := holds.Create(ctx, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[3:4], IdempotencyKey: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE tickets SET held_until = now() - interval '1 second' WHERE hold_id = $1`, stale.ID); err != nil {
		t.Fatal(err)
	}

	ev, err := availability.NewService(pool).Get(ctx, eventID)
	if err != nil {
		t.Fatal(err)
	}
	if ev.Currency != "USD" || len(ev.Seats) != 4 {
		t.Fatalf("got %+v", ev)
	}
	want := []bool{true, false, false, true}
	for i, s := range ev.Seats {
		if s.SeatID != seats[i] || s.PriceCents != 5000 || s.Available != want[i] {
			t.Errorf("seat %d = %+v, want %s available=%v", i, s, seats[i], want[i])
		}
	}
}

func TestGet_UnknownEvent(t *testing.T) {
	_, err := availability.NewService(testdb.Pool(t)).Get(context.Background(), uuid.New())
	if !errors.Is(err, availability.ErrEventNotFound) {
		t.Fatalf("err = %v, want ErrEventNotFound", err)
	}
}
