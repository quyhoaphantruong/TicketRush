package booking_test

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
)

func TestCreate(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	h, c := e.book(user)

	b := c.Booking
	if b.Status != booking.StatusPendingPayment || b.HoldID != h.ID || b.EventID != h.EventID || b.UserID != user {
		t.Fatalf("booking = %+v", b)
	}
	if b.TotalCents != h.TotalCents || b.Currency != "USD" || !b.ExpiresAt.Equal(h.ExpiresAt) {
		t.Fatalf("total/currency/expiry = %d %s %v, want %d USD %v", b.TotalCents, b.Currency, b.ExpiresAt, h.TotalCents, h.ExpiresAt)
	}
	if len(b.Items) != 2 || b.Items[0].PriceCents+b.Items[1].PriceCents != h.TotalCents {
		t.Fatalf("items = %+v, want the hold's seats and prices", b.Items)
	}
	if c.ClientSecret == "" {
		t.Fatal("no client secret")
	}
	pay, ok := e.pay.Get(b.ID)
	if !ok || pay.AmountCents != h.TotalCents || pay.Status != fakepayment.StatusPending || pay.ClientSecret != c.ClientSecret {
		t.Fatalf("payment = %+v", pay)
	}
	e.wantEvents(b.ID) // creating is not a transition: no event
}

func TestCreateReplay(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	h := e.inv.addHold(user, 1)
	in := booking.CreateInput{UserID: user, HoldID: h.ID, IdempotencyKey: uuid.NewString()}
	first, err := e.svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	again, err := e.svc.Create(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if again.Booking.ID != first.Booking.ID || again.ClientSecret != first.ClientSecret {
		t.Fatalf("replay = %v %q, want %v %q", again.Booking.ID, again.ClientSecret, first.Booking.ID, first.ClientSecret)
	}
	if n := e.inv.count("GetHold"); n != 1 {
		t.Fatalf("GetHold called %d times, want 1 (a replay does nothing new)", n)
	}

	other := e.inv.addHold(user, 1)
	in.HoldID = other.ID
	if _, err := e.svc.Create(ctx, in); !errors.Is(err, booking.ErrIdempotencyKeyReused) {
		t.Fatalf("same key, other hold: err = %v, want ErrIdempotencyKeyReused", err)
	}
}

func TestCreateConcurrentSameKey(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	h := e.inv.addHold(user, 2)
	in := booking.CreateInput{UserID: user, HoldID: h.ID, IdempotencyKey: uuid.NewString()}

	const n = 8
	ids := make([]uuid.UUID, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			c, err := e.svc.Create(ctx, in)
			ids[i], errs[i] = c.Booking.ID, err
		})
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil || ids[i] != ids[0] {
			t.Fatalf("request %d: id %v err %v, want %v and no error", i, ids[i], errs[i], ids[0])
		}
	}
	var count int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM bookings WHERE hold_id = $1`, h.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("bookings for the hold = %d (%v), want 1", count, err)
	}
}

func TestCreateErrors(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	create := func(holdID uuid.UUID) error {
		_, err := e.svc.Create(ctx, booking.CreateInput{UserID: user, HoldID: holdID, IdempotencyKey: uuid.NewString()})
		return err
	}

	t.Run("no such hold", func(t *testing.T) {
		if err := create(uuid.New()); !errors.Is(err, booking.ErrHoldNotFound) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("another user's hold", func(t *testing.T) {
		h := e.inv.addHold(uuid.New(), 1)
		if err := create(h.ID); !errors.Is(err, booking.ErrHoldNotFound) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("hold released", func(t *testing.T) {
		h := e.inv.addHold(user, 1)
		e.inv.set(h.ID, func(fh *fakeHold) { fh.hold.Status = booking.HoldReleased })
		if err := create(h.ID); !errors.Is(err, booking.ErrHoldExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("past expires_at", func(t *testing.T) {
		h := e.inv.addHold(user, 1)
		e.inv.set(h.ID, func(fh *fakeHold) { fh.hold.ExpiresAt = time.Now().Add(-time.Second) })
		if err := create(h.ID); !errors.Is(err, booking.ErrHoldExpired) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("hold already booked", func(t *testing.T) {
		h := e.inv.addHold(user, 1)
		if err := create(h.ID); err != nil {
			t.Fatal(err)
		}
		if err := create(h.ID); !errors.Is(err, booking.ErrHoldAlreadyUsed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("hold confirmed", func(t *testing.T) {
		h := e.inv.addHold(user, 1)
		e.inv.set(h.ID, func(fh *fakeHold) { fh.hold.Status = booking.HoldConfirmed })
		if err := create(h.ID); !errors.Is(err, booking.ErrHoldAlreadyUsed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("inventory down", func(t *testing.T) {
		h := e.inv.addHold(user, 1)
		e.inv.failNext("GetHold", 1)
		if err := create(h.ID); !errors.Is(err, booking.ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
	})
}

// CreatePayment fails after the booking is saved: the booking waits in PENDING_PAYMENT and
// a retry with the same key finishes the job.
func TestCreatePaymentDownThenRetry(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	h := e.inv.addHold(user, 1)
	in := booking.CreateInput{UserID: user, HoldID: h.ID, IdempotencyKey: uuid.NewString()}

	e.pay.failNext("CreatePayment", 1)
	if _, err := e.svc.Create(ctx, in); !errors.Is(err, booking.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	c, err := e.svc.Create(ctx, in)
	if err != nil || c.ClientSecret == "" {
		t.Fatalf("retry: %v, secret %q", err, c.ClientSecret)
	}
	e.wantStatus(c.Booking.ID, booking.StatusPendingPayment)
}

func TestGetAndList(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	var made []booking.Created
	for range 5 {
		_, c := e.book(user)
		made = append(made, c)
	}
	e.book(uuid.New()) // someone else's

	got, err := e.svc.Get(ctx, user, made[0].Booking.ID)
	if err != nil || got.ID != made[0].Booking.ID || len(got.Items) != 2 {
		t.Fatalf("get = %+v, %v", got, err)
	}
	if _, err := e.svc.Get(ctx, uuid.New(), made[0].Booking.ID); !errors.Is(err, booking.ErrBookingNotFound) {
		t.Fatalf("other user's booking: err = %v", err)
	}
	if _, err := e.svc.Get(ctx, user, uuid.New()); !errors.Is(err, booking.ErrBookingNotFound) {
		t.Fatalf("missing booking: err = %v", err)
	}

	// Pages of 2, newest first: 5, 4 | 3, 2 | 1.
	var seen []uuid.UUID
	cursor := ""
	for page := 0; ; page++ {
		p, err := e.svc.List(ctx, booking.ListInput{UserID: user, Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range p.Items {
			if len(b.Items) != 2 {
				t.Fatalf("listed booking without its items: %+v", b)
			}
			seen = append(seen, b.ID)
		}
		if p.NextCursor == "" {
			break
		}
		cursor = p.NextCursor
	}
	if len(seen) != 5 {
		t.Fatalf("listed %d bookings, want 5", len(seen))
	}
	for i, id := range seen {
		if want := made[4-i].Booking.ID; id != want {
			t.Fatalf("position %d = %v, want %v (newest first)", i, id, want)
		}
	}

	p, err := e.svc.List(ctx, booking.ListInput{UserID: user, EventID: made[2].Booking.EventID})
	if err != nil || len(p.Items) != 1 || p.Items[0].ID != made[2].Booking.ID {
		t.Fatalf("event filter = %+v, %v", p.Items, err)
	}
	if _, err := e.svc.List(ctx, booking.ListInput{UserID: user, Cursor: "not-a-cursor"}); !errors.Is(err, booking.ErrInvalidCursor) {
		t.Fatalf("bad cursor: err = %v", err)
	}
}
