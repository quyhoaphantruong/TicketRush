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

// ---------- PaymentSucceeded ----------

func TestPaymentSucceededConfirms(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID
	if err := e.pay.Pay(id); err != nil {
		t.Fatal(err)
	}

	b, err := e.svc.PaymentSucceeded(ctx, id)
	if err != nil || b.Status != booking.StatusConfirmed {
		t.Fatalf("PaymentSucceeded = %s, %v", b.Status, err)
	}
	if e.row(id).PaidAt == nil {
		t.Fatal("paid_at not set")
	}
	if fh := e.inv.get(h.ID); fh.confirmedBy != id {
		t.Fatalf("hold confirmed by %v, want the booking", fh.confirmedBy)
	}
	evs := e.wantEvents(id, "BookingConfirmed")
	if len(evs[0].Payload.SeatIDs) != 2 || evs[0].Payload.Status != booking.StatusConfirmed {
		t.Fatalf("BookingConfirmed payload = %+v", evs[0].Payload)
	}

	// Duplicate: nothing new, no second ConfirmHold.
	if b, err := e.svc.PaymentSucceeded(ctx, id); err != nil || b.Status != booking.StatusConfirmed {
		t.Fatalf("again = %s, %v", b.Status, err)
	}
	if n := e.inv.count("ConfirmHold"); n != 1 {
		t.Fatalf("ConfirmHold called %d times, want 1", n)
	}
	e.wantEvents(id, "BookingConfirmed")
}

func TestPaymentSucceededSeatsLost(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	e.inv.set(h.ID, func(fh *fakeHold) { fh.seatsLost = true })

	b, err := e.svc.PaymentSucceeded(ctx, id)
	if err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("PaymentSucceeded = %s, %v", b.Status, err)
	}
	row := e.row(id)
	if row.PaidAt == nil || row.RefundRequestedAt == nil {
		t.Fatalf("paid_at %v refund_requested_at %v, want both set", row.PaidAt, row.RefundRequestedAt)
	}
	if s := e.pay.status(id); s != fakepayment.StatusRefunded {
		t.Fatalf("payment = %s, want REFUNDED", s)
	}
	evs := e.wantEvents(id, "BookingCancelled")
	if evs[0].Payload.Reason != "SEATS_LOST" || !evs[0].Payload.Paid {
		t.Fatalf("BookingCancelled payload = %+v", evs[0].Payload)
	}

	// Again (a redelivered event): nothing new.
	if _, err := e.svc.PaymentSucceeded(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := e.pay.count("RefundPayment"); n != 1 {
		t.Fatalf("RefundPayment called %d times, want 1", n)
	}
	e.wantEvents(id, "BookingCancelled")
	if n := e.redrive(); n != 0 {
		t.Fatalf("re-driver found %d bookings, want 0", n)
	}
}

// The refund call fails after SEATS_LOST: the booking is recorded CANCELLED (paid, refund
// not started) and the re-driver starts the refund later.
func TestSeatsLostRefundRedriven(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	e.inv.set(h.ID, func(fh *fakeHold) { fh.seatsLost = true })
	e.pay.failNext("RefundPayment", 1)

	if b, err := e.svc.PaymentSucceeded(ctx, id); err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("PaymentSucceeded = %s, %v", b.Status, err)
	}
	if e.row(id).RefundRequestedAt != nil {
		t.Fatal("refund recorded as started although the call failed")
	}

	// Payment still down on the first pass: the booking is skipped, not lost.
	e.pay.failNext("RefundPayment", 1)
	if n, err := e.svc.RedriveBatch(ctx, 50); n != 0 || err == nil {
		t.Fatalf("pass with payment down = %d, %v; want 0 and an error", n, err)
	}
	if n := e.redrive(); n != 1 {
		t.Fatalf("re-drove %d, want 1", n)
	}
	if e.row(id).RefundRequestedAt == nil || e.pay.status(id) != fakepayment.StatusRefunded {
		t.Fatal("refund not started by the re-driver")
	}
	if n := e.redrive(); n != 0 {
		t.Fatalf("second pass re-drove %d, want 0", n)
	}
}

// Crash between ConfirmHold and recording CONFIRMED (the reply is lost): the booking stays
// PENDING_PAYMENT, and the next delivery of the event confirms it without harm.
func TestConfirmHoldReplyLost(t *testing.T) {
	e := newEnv(t)
	_, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	e.inv.loseNextReply("ConfirmHold", 1)

	if _, err := e.svc.PaymentSucceeded(ctx, id); !errors.Is(err, booking.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	e.wantStatus(id, booking.StatusPendingPayment)
	e.wantEvents(id)

	if b, err := e.svc.PaymentSucceeded(ctx, id); err != nil || b.Status != booking.StatusConfirmed {
		t.Fatalf("retry = %s, %v", b.Status, err)
	}
	e.wantEvents(id, "BookingConfirmed")
}

// Same crash, but the PaymentSucceeded event never comes back: at expiry the timer's
// CancelPayment answers ALREADY_PAID and the re-driver confirms the booking.
func TestConfirmHoldReplyLostThenTimer(t *testing.T) {
	e := newEnv(t)
	_, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	e.inv.loseNextReply("ConfirmHold", 1)
	_, _ = e.svc.PaymentSucceeded(ctx, id)

	e.expireNow(id)
	if n := e.redrive(); n != 1 {
		t.Fatalf("re-drove %d, want 1", n)
	}
	e.wantStatus(id, booking.StatusConfirmed)
	e.wantEvents(id, "BookingConfirmed")
	if n := e.inv.count("ReleaseHold"); n != 0 {
		t.Fatalf("ReleaseHold called %d times for a paid booking", n)
	}
}

// ---------- expiry (the 10-minute timer) ----------

func TestExpire(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID

	if n := e.redrive(); n != 0 {
		t.Fatalf("re-drove %d before expiry, want 0", n)
	}
	e.expireNow(id)
	if n := e.redrive(); n != 1 {
		t.Fatalf("re-drove %d, want 1", n)
	}
	e.wantStatus(id, booking.StatusExpired)
	if s := e.pay.status(id); s != fakepayment.StatusCancelled {
		t.Fatalf("payment = %s, want CANCELLED", s)
	}
	if n := e.inv.count("ReleaseHold", h.ID); n != 1 || e.inv.get(h.ID).hold.Status != booking.HoldReleased {
		t.Fatalf("ReleaseHold called %d times, hold %s; want 1, RELEASED", n, e.inv.get(h.ID).hold.Status)
	}
	e.wantEvents(id, "BookingExpired")

	// Nothing left; and paying now is refused.
	if n := e.redrive(); n != 0 {
		t.Fatalf("second pass re-drove %d, want 0", n)
	}
	if err := e.pay.Pay(id); !errors.Is(err, fakepayment.ErrPaymentCancelled) {
		t.Fatalf("pay after expiry: err = %v", err)
	}
	if b, err := e.svc.PaymentSucceeded(ctx, id); err != nil || b.Status != booking.StatusExpired {
		t.Fatalf("PaymentSucceeded after expiry = %s, %v; want EXPIRED unchanged", b.Status, err)
	}
}

func TestExpireAlreadyPaid(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id) // paid at 9:59, PaymentSucceeded lost or late
	e.expireNow(id)

	if n := e.redrive(); n != 1 {
		t.Fatalf("re-drove %d, want 1", n)
	}
	e.wantStatus(id, booking.StatusConfirmed)
	if e.inv.get(h.ID).confirmedBy != id || e.inv.count("ReleaseHold") != 0 {
		t.Fatal("want the hold confirmed and never released")
	}
	e.wantEvents(id, "BookingConfirmed")
}

func TestExpireAlreadyPaidSeatsLost(t *testing.T) {
	e := newEnv(t)
	h, c := e.book(uuid.New())
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	e.inv.set(h.ID, func(fh *fakeHold) { fh.seatsLost = true })
	e.expireNow(id)

	if n := e.redrive(); n != 1 {
		t.Fatalf("re-drove %d, want 1", n)
	}
	e.wantStatus(id, booking.StatusCancelled)
	if e.pay.status(id) != fakepayment.StatusRefunded {
		t.Fatal("want a refund")
	}
}

// Every call of the timer step failing once, or its reply getting lost, is retried on the
// next pass and ends in the same place, with one BookingExpired.
func TestExpireStepsRetried(t *testing.T) {
	cases := []struct {
		name string
		hit  func(e *env)
	}{
		{"CancelPayment fails", func(e *env) { e.pay.failNext("CancelPayment", 1) }},
		{"CancelPayment reply lost", func(e *env) { e.pay.loseNextReply("CancelPayment", 1) }},
		{"ReleaseHold fails", func(e *env) { e.inv.failNext("ReleaseHold", 1) }},
		{"ReleaseHold reply lost", func(e *env) { e.inv.loseNextReply("ReleaseHold", 1) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			h, c := e.book(uuid.New())
			id := c.Booking.ID
			e.expireNow(id)
			tc.hit(e)

			if n, err := e.svc.RedriveBatch(ctx, 50); n != 0 || err == nil {
				t.Fatalf("failing pass = %d, %v; want 0 and an error", n, err)
			}
			e.wantStatus(id, booking.StatusPendingPayment)
			if n := e.redrive(); n != 1 {
				t.Fatalf("re-drove %d, want 1", n)
			}
			e.wantStatus(id, booking.StatusExpired)
			e.wantEvents(id, "BookingExpired")
			if e.inv.get(h.ID).hold.Status != booking.HoldReleased {
				t.Fatal("hold not released")
			}
		})
	}
}

// Two re-drivers (two pods) on the same backlog: each booking is expired exactly once.
func TestTwoRedriversDontDoubleProcess(t *testing.T) {
	e := newEnv(t)
	const n = 12
	var ids []uuid.UUID
	for range n {
		_, c := e.book(uuid.New())
		e.expireNow(c.Booking.ID)
		ids = append(ids, c.Booking.ID)
	}
	e.pay.delay = 10 * time.Millisecond // calls take a while, so the passes overlap
	e.inv.delay = 10 * time.Millisecond

	pods := []*booking.Service{e.newService(), e.newService()}
	done := make([]int, len(pods))
	var wg sync.WaitGroup
	for i, pod := range pods {
		wg.Go(func() {
			var err error
			done[i], err = pod.RedriveBatch(ctx, 50)
			if err != nil {
				t.Errorf("pod %d: %v", i, err)
			}
		})
	}
	wg.Wait()

	if done[0]+done[1] != n {
		t.Fatalf("pods re-drove %d + %d, want %d in total", done[0], done[1], n)
	}
	if done[0] == 0 || done[1] == 0 {
		t.Logf("note: one pod did all the work (%v); still no double processing", done)
	}
	for _, id := range ids {
		e.wantStatus(id, booking.StatusExpired)
		e.wantEvents(id, "BookingExpired")
		if c := e.pay.count("CancelPayment", id); c != 1 {
			t.Fatalf("CancelPayment called %d times for %v, want 1", c, id)
		}
	}
	if c := e.inv.count("ReleaseHold"); c != n {
		t.Fatalf("ReleaseHold called %d times, want %d", c, n)
	}
}

// ---------- user cancel ----------

func TestCancelUnpaid(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	h, c := e.book(user)
	id := c.Booking.ID

	b, err := e.svc.Cancel(ctx, user, id)
	if err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("cancel = %s, %v", b.Status, err)
	}
	if e.pay.status(id) != fakepayment.StatusCancelled || e.inv.get(h.ID).hold.Status != booking.HoldReleased {
		t.Fatal("want the payment cancelled and the hold released")
	}
	evs := e.wantEvents(id, "BookingCancelled")
	if evs[0].Payload.Paid || evs[0].Payload.Reason != "USER_CANCELLED" {
		t.Fatalf("payload = %+v", evs[0].Payload)
	}
	if e.row(id).PaidAt != nil {
		t.Fatal("paid_at set on an unpaid booking")
	}

	// Again: same answer, nothing new.
	if b, err := e.svc.Cancel(ctx, user, id); err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("again = %s, %v", b.Status, err)
	}
	if e.pay.count("CancelPayment") != 1 || e.inv.count("ReleaseHold") != 1 {
		t.Fatal("second cancel called payment or inventory again")
	}
	e.wantEvents(id, "BookingCancelled")
	if n := e.redrive(); n != 0 {
		t.Fatalf("re-drove %d, want 0 (nothing to refund)", n)
	}
}

func TestCancelConfirmed(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	_, c := e.book(user)
	id := c.Booking.ID
	_ = e.pay.Pay(id)
	if _, err := e.svc.PaymentSucceeded(ctx, id); err != nil {
		t.Fatal(err)
	}

	b, err := e.svc.Cancel(ctx, user, id)
	if err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("cancel = %s, %v", b.Status, err)
	}
	if e.pay.status(id) != fakepayment.StatusRefunded || e.row(id).RefundRequestedAt == nil {
		t.Fatal("want the refund started")
	}
	if e.inv.count("ReleaseHold") != 0 {
		t.Fatal("ReleaseHold called on a confirmed hold; inventory frees booked seats from BookingCancelled")
	}
	evs := e.wantEvents(id, "BookingConfirmed", "BookingCancelled")
	if !evs[1].Payload.Paid {
		t.Fatal("BookingCancelled must say paid, so inventory frees the booked seats")
	}

	if b, err := e.svc.Cancel(ctx, user, id); err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("again = %s, %v", b.Status, err)
	}
	if n := e.pay.count("RefundPayment"); n != 1 {
		t.Fatalf("RefundPayment called %d times, want 1", n)
	}
}

// The user cancels while the payment has just gone through: CancelPayment says
// ALREADY_PAID, so booking confirms, then cancels as a paid booking with a refund.
func TestCancelPendingButAlreadyPaid(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	h, c := e.book(user)
	id := c.Booking.ID
	_ = e.pay.Pay(id)

	b, err := e.svc.Cancel(ctx, user, id)
	if err != nil || b.Status != booking.StatusCancelled {
		t.Fatalf("cancel = %s, %v", b.Status, err)
	}
	if e.inv.get(h.ID).confirmedBy != id || e.pay.status(id) != fakepayment.StatusRefunded {
		t.Fatal("want the hold confirmed and the payment refunded")
	}
	e.wantEvents(id, "BookingConfirmed", "BookingCancelled")
}

func TestCancelErrors(t *testing.T) {
	e := newEnv(t)
	user := uuid.New()
	_, c := e.book(user)
	id := c.Booking.ID

	if _, err := e.svc.Cancel(ctx, uuid.New(), id); !errors.Is(err, booking.ErrBookingNotFound) {
		t.Fatalf("other user's booking: err = %v", err)
	}
	if _, err := e.svc.Cancel(ctx, user, uuid.New()); !errors.Is(err, booking.ErrBookingNotFound) {
		t.Fatalf("missing booking: err = %v", err)
	}

	e.pay.failNext("CancelPayment", 1)
	if _, err := e.svc.Cancel(ctx, user, id); !errors.Is(err, booking.ErrUnavailable) {
		t.Fatalf("payment down: err = %v", err)
	}
	e.wantStatus(id, booking.StatusPendingPayment)

	e.expireNow(id)
	e.redrive()
	if _, err := e.svc.Cancel(ctx, user, id); !errors.Is(err, booking.ErrNotCancellable) {
		t.Fatalf("expired booking: err = %v", err)
	}
}
