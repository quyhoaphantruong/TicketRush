package payment_test

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

var ctx = context.Background()

func TestCreateIsIdempotentPerBooking(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	secret, err := s.Create(ctx, b, 10000, "usd")
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Create(ctx, b, 10000, "USD")
	if err != nil || again != secret {
		t.Fatalf("second Create = %q, %v; want %q", again, err, secret)
	}
	if f.creates != 1 {
		t.Fatalf("stripe creates = %d, want 1 (the second call is answered from the database)", f.creates)
	}
	pi := f.intentFor(t, b) // the idempotency key is the booking ID
	in := f.inputs[pi.ID]
	if in.BookingID != b || in.AmountCents != 10000 || in.Currency != "USD" {
		t.Fatalf("stripe input = %+v", in)
	}
	p := getPayment(t, b)
	if p.Status != payment.StatusPending || p.ProviderRef == nil || *p.ProviderRef != pi.ID || in.PaymentID != p.ID {
		t.Fatalf("payment = %+v", p)
	}
}

func TestCreateRejectsBadInput(t *testing.T) {
	s, _ := newService(t)
	for _, c := range []struct {
		booking  uuid.UUID
		amount   int64
		currency string
	}{
		{uuid.Nil, 100, "USD"}, {uuid.New(), 0, "USD"}, {uuid.New(), -5, "USD"},
		{uuid.New(), 100, "US"}, {uuid.New(), 100, "U1D"},
	} {
		_, err := s.Create(ctx, c.booking, c.amount, c.currency)
		mustBe(t, err, payment.ErrInvalidInput)
	}
}

func TestCreateWithAnotherAmountIsRefused(t *testing.T) {
	s, _ := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 10000, "USD"); err != nil {
		t.Fatal(err)
	}
	_, err := s.Create(ctx, b, 9000, "USD")
	mustBe(t, err, payment.ErrAmountMismatch)
	_, err = s.Create(ctx, b, 10000, "EUR")
	mustBe(t, err, payment.ErrAmountMismatch)
}

func TestCreateRetriesAfterStripeFailure(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	f.failNext = errStripeDown
	_, err := s.Create(ctx, b, 500, "USD")
	mustBe(t, err, payment.ErrProviderUnavailable)
	if p := getPayment(t, b); p.Status != payment.StatusPending || p.ProviderRef != nil {
		t.Fatalf("after failure: %+v", p)
	}
	secret, err := s.Create(ctx, b, 500, "USD")
	if err != nil || secret == "" {
		t.Fatalf("retry = %q, %v", secret, err)
	}
}

func TestCancelPendingPayment(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 500, "USD"); err != nil {
		t.Fatal(err)
	}
	for range 2 { // twice: same answer
		res, err := s.Cancel(ctx, b)
		if err != nil || res != payment.Cancelled {
			t.Fatalf("Cancel = %v, %v", res, err)
		}
	}
	if st := f.intentFor(t, b).Status; st != payment.IntentCanceled {
		t.Fatalf("stripe intent status = %s", st)
	}
	if p := getPayment(t, b); p.Status != payment.StatusCancelled {
		t.Fatalf("status = %s", p.Status)
	}
	_, err := s.Create(ctx, b, 500, "USD")
	mustBe(t, err, payment.ErrPaymentCancelled)
}

func TestCancelBeforeCreate(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	res, err := s.Cancel(ctx, b)
	if err != nil || res != payment.Cancelled {
		t.Fatalf("Cancel = %v, %v", res, err)
	}
	_, err = s.Create(ctx, b, 500, "USD")
	mustBe(t, err, payment.ErrPaymentCancelled)
	if f.creates != 0 {
		t.Fatalf("stripe creates = %d, want 0", f.creates)
	}
}

func TestCancelWhileCreateIsCallingStripe(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	f.duringNew = func() {
		// Booking's timer fires while CreatePayment waits on Stripe.
		if res, err := s.Cancel(ctx, b); err != nil || res != payment.Cancelled {
			t.Errorf("Cancel = %v, %v", res, err)
		}
	}
	_, err := s.Create(ctx, b, 500, "USD")
	mustBe(t, err, payment.ErrPaymentCancelled)
	if st := f.intentFor(t, b).Status; st != payment.IntentCanceled {
		t.Fatalf("orphaned intent status = %s, want canceled", st)
	}
	if p := getPayment(t, b); p.Status != payment.StatusCancelled || p.ProviderRef != nil {
		t.Fatalf("payment = %+v", p)
	}
}

func TestCancelAfterUserPaid(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 500, "USD"); err != nil {
		t.Fatal(err)
	}
	pi := f.intentFor(t, b)
	f.setStatus(pi.ID, payment.IntentSucceeded) // paid, webhook not here yet

	res, err := s.Cancel(ctx, b)
	if err != nil || res != payment.AlreadyPaid {
		t.Fatalf("Cancel = %v, %v", res, err)
	}
	p := getPayment(t, b)
	if p.Status != payment.StatusSucceeded {
		t.Fatalf("status = %s", p.Status)
	}
	// The late webhook changes nothing: still exactly one PaymentSucceeded.
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentSucceeded, pi.ID, b)); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Cancel(ctx, b); err != nil || res != payment.AlreadyPaid {
		t.Fatalf("Cancel again = %v, %v", res, err)
	}
	evs := outboxFor(t, p.ID)
	if !slices.Equal(eventTypes(evs), []string{payment.EventPaymentSucceeded}) {
		t.Fatalf("outbox = %v", eventTypes(evs))
	}
}

func TestCancelWhileProcessing(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 500, "USD"); err != nil {
		t.Fatal(err)
	}
	f.setStatus(f.intentFor(t, b).ID, payment.IntentProcessing)
	_, err := s.Cancel(ctx, b)
	mustBe(t, err, payment.ErrProcessing)
	if p := getPayment(t, b); p.Status != payment.StatusPending {
		t.Fatalf("status = %s", p.Status)
	}
}

func TestCancelWhenStripeIsDown(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 500, "USD"); err != nil {
		t.Fatal(err)
	}
	f.failNext = errStripeDown
	_, err := s.Cancel(ctx, b)
	mustBe(t, err, payment.ErrProviderUnavailable)
	if p := getPayment(t, b); p.Status != payment.StatusPending {
		t.Fatalf("status = %s", p.Status)
	}
}

// paid creates a payment and plays a successful payment through the webhook.
func paid(t *testing.T, s *payment.Service, f *fakeStripe) (uuid.UUID, paymentRow) {
	t.Helper()
	b := uuid.New()
	if _, err := s.Create(ctx, b, 4200, "USD"); err != nil {
		t.Fatal(err)
	}
	pi := f.intentFor(t, b)
	f.setStatus(pi.ID, payment.IntentSucceeded)
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentSucceeded, pi.ID, b)); err != nil {
		t.Fatal(err)
	}
	return b, getPayment(t, b)
}

func TestRefundErrors(t *testing.T) {
	s, _ := newService(t)
	mustBe(t, s.Refund(ctx, uuid.New()), payment.ErrPaymentNotFound)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 500, "USD"); err != nil {
		t.Fatal(err)
	}
	mustBe(t, s.Refund(ctx, b), payment.ErrNotPaid)
}

func TestRefundPendingThenWebhook(t *testing.T) {
	s, f := newService(t)
	b, p := paid(t, s, f)
	if err := s.Refund(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := s.Refund(ctx, b); err != nil { // again: nothing new
		t.Fatal(err)
	}
	if f.refundsN != 1 {
		t.Fatalf("stripe refunds = %d, want 1", f.refundsN)
	}
	if st := refundStatus(t, p.ID); st != payment.RefundPending {
		t.Fatalf("refund status = %s", st)
	}
	if got := eventTypes(outboxFor(t, p.ID)); !slices.Equal(got, []string{payment.EventPaymentSucceeded}) {
		t.Fatalf("outbox = %v (no PaymentRefunded before Stripe finishes)", got)
	}

	re := f.refunds["refund-"+b.String()]
	ev := refundEvent(payment.EventRefundUpdated, re.ID, "succeeded", f.intentFor(t, b).ID, b)
	for range 2 { // a duplicate delivery changes nothing
		if err := s.HandleWebhook(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if p := getPayment(t, b); p.Status != payment.StatusRefunded {
		t.Fatalf("status = %s", p.Status)
	}
	evs := outboxFor(t, p.ID)
	if got := eventTypes(evs); !slices.Equal(got, []string{payment.EventPaymentSucceeded, payment.EventPaymentRefunded}) {
		t.Fatalf("outbox = %v", got)
	}
	last := evs[1].Payload
	if last.Payload.BookingID != b || last.Payload.Status != payment.StatusRefunded || last.Payload.RefundID == nil {
		t.Fatalf("PaymentRefunded = %+v", last)
	}
	if err := s.Refund(ctx, b); err != nil { // refunded: still fine
		t.Fatal(err)
	}
	// CancelPayment on a refunded payment still says it was paid.
	if res, err := s.Cancel(ctx, b); err != nil || res != payment.AlreadyPaid {
		t.Fatalf("Cancel = %v, %v", res, err)
	}
}

func TestRefundSucceedsAtOnce(t *testing.T) {
	s, f := newService(t)
	f.refundSt = "succeeded"
	b, p := paid(t, s, f)
	if err := s.Refund(ctx, b); err != nil {
		t.Fatal(err)
	}
	if st := refundStatus(t, p.ID); st != payment.RefundSucceeded {
		t.Fatalf("refund status = %s", st)
	}
	// Stripe's webhook for the same refund arrives later: no second event.
	re := f.refunds["refund-"+b.String()]
	if err := s.HandleWebhook(ctx, refundEvent(payment.EventRefundCreated, re.ID, "succeeded", f.intentFor(t, b).ID, b)); err != nil {
		t.Fatal(err)
	}
	if got := eventTypes(outboxFor(t, p.ID)); !slices.Equal(got, []string{payment.EventPaymentSucceeded, payment.EventPaymentRefunded}) {
		t.Fatalf("outbox = %v", got)
	}
}

func TestRefundFailed(t *testing.T) {
	s, f := newService(t)
	b, p := paid(t, s, f)
	if err := s.Refund(ctx, b); err != nil {
		t.Fatal(err)
	}
	re := f.refunds["refund-"+b.String()]
	if err := s.HandleWebhook(ctx, refundEvent(payment.EventRefundFailed, re.ID, "failed", f.intentFor(t, b).ID, b)); err != nil {
		t.Fatal(err)
	}
	if st := refundStatus(t, p.ID); st != payment.RefundFailed {
		t.Fatalf("refund status = %s", st)
	}
	if p := getPayment(t, b); p.Status != payment.StatusSucceeded {
		t.Fatalf("payment status = %s", p.Status)
	}
	if got := eventTypes(outboxFor(t, p.ID)); len(got) != 1 {
		t.Fatalf("outbox = %v", got)
	}
}

func TestRefundWhenStripeIsDown(t *testing.T) {
	s, f := newService(t)
	b, p := paid(t, s, f)
	f.failNext = errStripeDown
	mustBe(t, s.Refund(ctx, b), payment.ErrProviderUnavailable)
	if err := s.Refund(ctx, b); err != nil { // booking's re-driver tries again
		t.Fatal(err)
	}
	if st := refundStatus(t, p.ID); st != payment.RefundPending {
		t.Fatalf("refund status = %s", st)
	}
}
