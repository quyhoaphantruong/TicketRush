package hold_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/testdb"
)

// ---------- helpers ----------

// expireFully backdates a hold past its grace period too, as if a payment came very late:
// other users may now take its seats, but the sweeper hasn't run, so it is still ACTIVE.
func expireFully(t *testing.T, pool *pgxpool.Pool, holdID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`UPDATE seat_holds SET expires_at = now() - interval '2 minutes 1 second' WHERE id = $1`, holdID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE tickets SET held_until = now() - interval '1 second' WHERE hold_id = $1 AND status = 'HELD'`, holdID); err != nil {
		t.Fatal(err)
	}
}

func outboxEvents(t *testing.T, pool *pgxpool.Pool, holdID uuid.UUID, eventType string) int {
	t.Helper()
	return countRows(t, pool,
		`SELECT count(*) FROM outbox WHERE aggregate_id = $1 AND event_type = $2`, holdID, eventType)
}

func bookedFor(t *testing.T, pool *pgxpool.Pool, eventID, bookingID uuid.UUID) int {
	t.Helper()
	return countRows(t, pool,
		`SELECT count(*) FROM tickets WHERE event_id = $1 AND status = 'BOOKED' AND booking_id = $2`, eventID, bookingID)
}

// ---------- Get ----------

func TestGet(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()
	h := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})

	d, err := svc.Get(context.Background(), h.ID)
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != h.ID || d.UserID != user || d.EventID != eventID || d.Status != hold.StatusActive {
		t.Errorf("got %+v", d)
	}
	if d.TotalCents != 10000 || d.Currency != "USD" || !d.ExpiresAt.Equal(h.ExpiresAt) {
		t.Errorf("total %d %s expires %v, want 10000 USD %v", d.TotalCents, d.Currency, d.ExpiresAt, h.ExpiresAt)
	}
	if len(d.Seats) != 2 || d.Seats[0].SeatID != seats[0] || d.Seats[1].SeatID != seats[1] || d.Seats[0].PriceCents != 5000 {
		t.Errorf("seats = %+v, want both seats at 5000 in seat order", d.Seats)
	}
}

func TestGet_NotFound(t *testing.T) {
	svc := hold.NewService(testdb.Pool(t))
	if _, err := svc.Get(context.Background(), uuid.New()); !errors.Is(err, hold.ErrHoldNotFound) {
		t.Fatalf("err = %v, want ErrHoldNotFound", err)
	}
}

// ---------- Release (DELETE /holds/{id}) ----------

func TestRelease_FreesSeats(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()
	h := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})

	if err := svc.Release(context.Background(), user, h.ID); err != nil {
		t.Fatal(err)
	}
	if s := holdStatus(t, pool, h.ID); s != hold.StatusReleased {
		t.Errorf("hold = %s, want RELEASED", s)
	}
	for _, s := range seats {
		if tk := getTicket(t, pool, eventID, s); tk.Status != "AVAILABLE" || tk.HoldID != nil {
			t.Errorf("seat %s = %s hold_id=%v, want AVAILABLE", s, tk.Status, tk.HoldID)
		}
	}
	if n := outboxEvents(t, pool, h.ID, "HoldReleased"); n != 1 {
		t.Errorf("%d HoldReleased events, want 1", n)
	}
	// The user has no active hold any more, so they can hold again straight away.
	mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: newKey()})
}

func TestRelease_Twice(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	user := uuid.New()
	h := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})

	for i := range 2 {
		if err := svc.Release(context.Background(), user, h.ID); err != nil {
			t.Fatalf("release %d: %v", i+1, err)
		}
	}
	if n := outboxEvents(t, pool, h.ID, "HoldReleased"); n != 1 {
		t.Errorf("%d HoldReleased events, want 1", n)
	}
}

func TestRelease_ExpiredHold(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	user := uuid.New()
	old := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	expireHold(t, pool, old.ID)
	// A new hold by the same user marks the old one EXPIRED.
	mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})

	if err := svc.Release(context.Background(), user, old.ID); err != nil {
		t.Fatalf("err = %v, want nil for an EXPIRED hold", err)
	}
	if s := holdStatus(t, pool, old.ID); s != hold.StatusExpired {
		t.Errorf("old hold = %s, want still EXPIRED", s)
	}
}

func TestRelease_NotYours(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	h := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})

	if err := svc.Release(context.Background(), uuid.New(), h.ID); !errors.Is(err, hold.ErrHoldNotFound) {
		t.Fatalf("err = %v, want ErrHoldNotFound", err)
	}
	if err := svc.Release(context.Background(), uuid.New(), uuid.New()); !errors.Is(err, hold.ErrHoldNotFound) {
		t.Fatalf("unknown hold: err = %v, want ErrHoldNotFound", err)
	}
	if s := holdStatus(t, pool, h.ID); s != hold.StatusActive {
		t.Errorf("hold = %s, want still ACTIVE", s)
	}
}

func TestRelease_Confirmed(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	user := uuid.New()
	h := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	if err := svc.Confirm(context.Background(), h.ID, uuid.New()); err != nil {
		t.Fatal(err)
	}

	if err := svc.Release(context.Background(), user, h.ID); !errors.Is(err, hold.ErrHoldAlreadyUsed) {
		t.Fatalf("err = %v, want ErrHoldAlreadyUsed", err)
	}
	if tk := getTicket(t, pool, eventID, seats[0]); tk.Status != "BOOKED" {
		t.Errorf("seat = %s, want still BOOKED", tk.Status)
	}
}

// ---------- Confirm (ConfirmHold) ----------

func TestConfirm_BooksSeats(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	h := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	booking := uuid.New()

	// Twice: the second call is a retry and must change nothing.
	for i := range 2 {
		if err := svc.Confirm(context.Background(), h.ID, booking); err != nil {
			t.Fatalf("confirm %d: %v", i+1, err)
		}
	}
	if n := bookedFor(t, pool, eventID, booking); n != 2 {
		t.Errorf("%d seats BOOKED for the booking, want 2", n)
	}
	if s := holdStatus(t, pool, h.ID); s != hold.StatusConfirmed {
		t.Errorf("hold = %s, want CONFIRMED", s)
	}
	if n := outboxEvents(t, pool, h.ID, "SeatsBooked"); n != 1 {
		t.Errorf("%d SeatsBooked events, want 1", n)
	}
}

func TestConfirm_SecondBookingLoses(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 1, 5000)
	h := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	first := uuid.New()
	if err := svc.Confirm(context.Background(), h.ID, first); err != nil {
		t.Fatal(err)
	}

	if err := svc.Confirm(context.Background(), h.ID, uuid.New()); !errors.Is(err, hold.ErrSeatsLost) {
		t.Fatalf("err = %v, want ErrSeatsLost", err)
	}
	if n := bookedFor(t, pool, eventID, first); n != 1 {
		t.Errorf("the first booking has %d seats, want 1", n)
	}
}

func TestConfirm_LatePaymentSeatsStillFree(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)
	user := uuid.New()

	// Paid very late, nobody took the seats: book them anyway.
	late := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: newKey()})
	expireFully(t, pool, late.ID)
	booking := uuid.New()
	if err := svc.Confirm(context.Background(), late.ID, booking); err != nil {
		t.Fatalf("expired hold: %v", err)
	}
	if n := bookedFor(t, pool, eventID, booking); n != 1 {
		t.Errorf("%d seats booked, want 1", n)
	}

	// Same after the user released the hold and the seat is still free.
	released := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: newKey()})
	d, _ := svc.Get(context.Background(), released.ID)
	if err := svc.Release(context.Background(), d.UserID, released.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.Confirm(context.Background(), released.ID, uuid.New()); err != nil {
		t.Fatalf("released hold: %v", err)
	}
	if s := holdStatus(t, pool, released.ID); s != hold.StatusConfirmed {
		t.Errorf("released hold = %s, want CONFIRMED", s)
	}
}

func TestConfirm_SeatsLostIsAllOrNothing(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 2, 5000)

	a := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
	expireFully(t, pool, a.ID)
	b := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[1:], IdempotencyKey: newKey()})

	// A pays very late. One of A's seats now belongs to B, so A gets nothing.
	if err := svc.Confirm(context.Background(), a.ID, uuid.New()); !errors.Is(err, hold.ErrSeatsLost) {
		t.Fatalf("err = %v, want ErrSeatsLost", err)
	}
	if tk := getTicket(t, pool, eventID, seats[0]); tk.Status == "BOOKED" {
		t.Error("A's other seat was booked: Confirm must be all or nothing")
	}
	if tk := getTicket(t, pool, eventID, seats[1]); tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != b.ID {
		t.Errorf("B's seat = %s hold_id=%v, want HELD by B", tk.Status, tk.HoldID)
	}
	if s := holdStatus(t, pool, a.ID); s == hold.StatusConfirmed {
		t.Error("A's hold is CONFIRMED")
	}
	if n := outboxEvents(t, pool, a.ID, "SeatsBooked"); n != 0 {
		t.Errorf("%d SeatsBooked events, want 0", n)
	}
}

func TestConfirm_NotFound(t *testing.T) {
	svc := hold.NewService(testdb.Pool(t))
	if err := svc.Confirm(context.Background(), uuid.New(), uuid.New()); !errors.Is(err, hold.ErrHoldNotFound) {
		t.Fatalf("err = %v, want ErrHoldNotFound", err)
	}
}

// ---------- races ----------

// The user presses "release" just as the payment succeeds. Whichever runs first, the
// payment wins: the seats end up BOOKED and the hold CONFIRMED.
func TestRace_ReleaseVsConfirm(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)

	for range 30 {
		eventID, seats := testdb.SeedEvent(t, pool, 3, 5000)
		user := uuid.New()
		h := mustCreate(t, svc, hold.CreateInput{UserID: user, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
		booking := uuid.New()

		var wg sync.WaitGroup
		var releaseErr, confirmErr error
		wg.Go(func() { releaseErr = svc.Release(context.Background(), user, h.ID) })
		wg.Go(func() { confirmErr = svc.Confirm(context.Background(), h.ID, booking) })
		wg.Wait()

		if confirmErr != nil {
			t.Fatalf("confirm: %v", confirmErr)
		}
		if releaseErr != nil && !errors.Is(releaseErr, hold.ErrHoldAlreadyUsed) {
			t.Fatalf("release: %v", releaseErr)
		}
		if n := bookedFor(t, pool, eventID, booking); n != 3 {
			t.Fatalf("%d seats booked, want 3", n)
		}
	}
}

// User A releases an expired hold while user B takes over the same seats. Both lock the same
// tickets, so both must lock them in seat_id order (see ReleaseHoldTickets). The window is
// too small for this test to reliably catch an unordered query; it checks the result is right.
func TestRace_ReleaseVsTakeover(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)

	for range 30 {
		eventID, seats := testdb.SeedEvent(t, pool, hold.MaxSeatsPerHold, 5000)
		userA := uuid.New()
		a := mustCreate(t, svc, hold.CreateInput{UserID: userA, EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey()})
		expireFully(t, pool, a.ID)

		var wg sync.WaitGroup
		var releaseErr, createErr error
		var b hold.Hold
		wg.Go(func() { releaseErr = svc.Release(context.Background(), userA, a.ID) })
		wg.Go(func() {
			b, createErr = svc.Create(context.Background(), hold.CreateInput{
				UserID: uuid.New(), EventID: eventID, SeatIDs: seats, IdempotencyKey: newKey(),
			})
		})
		wg.Wait()

		for _, err := range []error{releaseErr, createErr} {
			if isDeadlock(err) {
				t.Fatalf("deadlock: %v", err)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		for _, s := range seats {
			if tk := getTicket(t, pool, eventID, s); tk.Status != "HELD" || tk.HoldID == nil || *tk.HoldID != b.ID {
				t.Fatalf("seat %s = %s hold_id=%v, want HELD by B", s, tk.Status, tk.HoldID)
			}
		}
	}
}

// ---------- ReleaseBooked (booking.events: BookingCancelled, paid) ----------

func TestReleaseBooked_FreesSeatsOnce(t *testing.T) {
	pool := testdb.Pool(t)
	svc := hold.NewService(pool)
	eventID, seats := testdb.SeedEvent(t, pool, 3, 5000)
	h := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[:2], IdempotencyKey: newKey()})
	booking := uuid.New()
	if err := svc.Confirm(context.Background(), h.ID, booking); err != nil {
		t.Fatal(err)
	}
	other := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[2:], IdempotencyKey: newKey()})
	otherBooking := uuid.New()
	if err := svc.Confirm(context.Background(), other.ID, otherBooking); err != nil {
		t.Fatal(err)
	}

	msg := uuid.New()
	n, err := svc.ReleaseBooked(context.Background(), msg, booking)
	if err != nil || n != 2 {
		t.Fatalf("ReleaseBooked = %d, %v; want 2 seats", n, err)
	}
	for _, s := range seats[:2] {
		if tk := getTicket(t, pool, eventID, s); tk.Status != "AVAILABLE" || tk.HoldID != nil {
			t.Errorf("seat %s = %s hold_id=%v, want AVAILABLE", s, tk.Status, tk.HoldID)
		}
	}
	if n := bookedFor(t, pool, eventID, otherBooking); n != 1 {
		t.Errorf("another booking's seat was touched: %d booked, want 1", n)
	}

	// The same message again (Kafka redelivery): nothing happens, even if the seat was sold again.
	again := mustCreate(t, svc, hold.CreateInput{UserID: uuid.New(), EventID: eventID, SeatIDs: seats[:1], IdempotencyKey: newKey()})
	if n, err := svc.ReleaseBooked(context.Background(), msg, booking); err != nil || n != 0 {
		t.Fatalf("redelivered: %d, %v; want 0, nil", n, err)
	}
	if tk := getTicket(t, pool, eventID, seats[0]); tk.Status != "HELD" || *tk.HoldID != again.ID {
		t.Errorf("seat = %s, want still HELD by the new hold", tk.Status)
	}
}
