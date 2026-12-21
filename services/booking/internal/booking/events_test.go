package booking_test

import (
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
)

func (e *env) processed(eventID uuid.UUID) bool {
	e.t.Helper()
	var ok bool
	if err := e.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM processed_messages WHERE message_id = $1)`, eventID).Scan(&ok); err != nil {
		e.t.Fatal(err)
	}
	return ok
}

func (e *env) handle(ev booking.Event) {
	e.t.Helper()
	if err := e.svc.HandleEvent(ctx, ev); err != nil {
		e.t.Fatalf("HandleEvent(%s): %v", ev.Type, err)
	}
}

func TestHandlePaymentSucceededOnce(t *testing.T) {
	e := newEnv(t)
	_, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	ev := booking.Event{ID: uuid.New(), Type: booking.EventPaymentSucceeded, BookingID: id}

	// Delivered three times at once, then once more later.
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := e.svc.HandleEvent(ctx, ev); err != nil {
				t.Errorf("HandleEvent: %v", err)
			}
		})
	}
	wg.Wait()
	e.handle(ev)

	e.wantStatus(id, booking.StatusConfirmed)
	e.wantEvents(id, "BookingConfirmed")
	if !e.processed(ev.ID) {
		t.Fatal("event not saved in processed_messages")
	}
}

// A failed attempt is not remembered, so the redelivered event is handled.
func TestHandleEventFailureIsRetried(t *testing.T) {
	e := newEnv(t)
	_, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	ev := booking.Event{ID: uuid.New(), Type: booking.EventPaymentSucceeded, BookingID: id}

	e.inv.failNext("ConfirmHold", 1)
	if err := e.svc.HandleEvent(ctx, ev); err == nil {
		t.Fatal("want an error while inventory is down")
	}
	if e.processed(ev.ID) {
		t.Fatal("a failed event must not be marked processed")
	}
	e.handle(ev)
	e.wantStatus(id, booking.StatusConfirmed)
}

func TestHandlePaymentFailed(t *testing.T) {
	e := newEnv(t)
	_, c := e.book(uuid.New())
	ev := booking.Event{ID: uuid.New(), Type: booking.EventPaymentFailed, BookingID: c.Booking.ID}
	e.handle(ev)
	e.wantStatus(c.Booking.ID, booking.StatusPendingPayment) // the user may try another card
	e.wantEvents(c.Booking.ID)
	if !e.processed(ev.ID) {
		t.Fatal("event not saved")
	}
}

func TestHandlePaymentRefunded(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	_, c := e.book(user)
	id := c.Booking.ID

	// Too early (the booking isn't cancelled): ignored, but remembered.
	early := booking.Event{ID: uuid.New(), Type: booking.EventPaymentRefunded, BookingID: id}
	e.handle(early)
	e.wantStatus(id, booking.StatusPendingPayment)

	_ = e.pay.Pay(id)
	if _, err := e.svc.PaymentSucceeded(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Cancel(ctx, user, id); err != nil {
		t.Fatal(err)
	}
	ev := booking.Event{ID: uuid.New(), Type: booking.EventPaymentRefunded, BookingID: id}
	e.handle(ev)
	e.handle(ev)
	e.wantStatus(id, booking.StatusRefunded)
	e.wantEvents(id, "BookingConfirmed", "BookingCancelled", "BookingRefunded")

	// Cancel after the refund: same answer.
	if b, err := e.svc.Cancel(ctx, user, id); err != nil || b.Status != booking.StatusRefunded {
		t.Fatalf("cancel after refund = %s, %v", b.Status, err)
	}
}

func TestHandleHoldReleased(t *testing.T) {
	for _, typ := range []string{booking.EventHoldReleased, booking.EventHoldExpired} {
		t.Run(typ, func(t *testing.T) {
			e := newEnv(t)
			h, c := e.book(uuid.New())
			id := c.Booking.ID
			ev := booking.Event{ID: uuid.New(), Type: typ, HoldID: h.ID}
			e.handle(ev)
			e.handle(ev)

			e.wantStatus(id, booking.StatusCancelled)
			if e.pay.status(id) != fakepayment.StatusCancelled {
				t.Fatal("want the payment cancelled")
			}
			evs := e.wantEvents(id, "BookingCancelled")
			if evs[0].Payload.Reason != "HOLD_RELEASED" {
				t.Fatalf("reason = %q", evs[0].Payload.Reason)
			}
			if e.pay.count("CancelPayment") != 1 {
				t.Fatal("duplicate event called CancelPayment again")
			}
		})
	}
}

// The hold went away, but the user had already paid: ConfirmHold decides.
func TestHandleHoldReleasedAlreadyPaid(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	e.handle(booking.Event{ID: uuid.New(), Type: booking.EventHoldReleased, HoldID: h.ID})
	e.wantStatus(id, booking.StatusConfirmed)
}

func TestHandleEventUnknownTargets(t *testing.T) {
	e := newEnv(t)
	evs := []booking.Event{
		{ID: uuid.New(), Type: booking.EventPaymentSucceeded, BookingID: uuid.New()},
		{ID: uuid.New(), Type: booking.EventPaymentRefunded, BookingID: uuid.New()},
		{ID: uuid.New(), Type: booking.EventHoldReleased, HoldID: uuid.New()},
		{ID: uuid.New(), Type: "SomethingNew"},
	}
	for _, ev := range evs {
		e.handle(ev)
		if !e.processed(ev.ID) {
			t.Fatalf("%s not remembered", ev.Type)
		}
	}
	if err := e.svc.HandleEvent(ctx, booking.Event{Type: booking.EventPaymentFailed}); err == nil {
		t.Fatal("event without an ID: want an error")
	}
}
