package payment_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

func intentEvent(typ, intentID string, bookingID uuid.UUID) payment.WebhookEvent {
	status := map[string]string{
		payment.EventIntentSucceeded:     "succeeded",
		payment.EventIntentPaymentFailed: "requires_payment_method",
		payment.EventIntentCanceled:      "canceled",
	}[typ]
	return payment.WebhookEvent{
		ID: "evt_" + uuid.NewString(), Type: typ, ObjectID: intentID, Status: status,
		PaymentIntentID: intentID, BookingID: bookingID.String(),
	}
}

func refundEvent(typ, refundID, status, intentID string, bookingID uuid.UUID) payment.WebhookEvent {
	return payment.WebhookEvent{
		ID: "evt_" + uuid.NewString(), Type: typ, ObjectID: refundID, Status: status,
		PaymentIntentID: intentID, BookingID: bookingID.String(),
	}
}

func TestWebhookSucceededOnce(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 4200, "USD"); err != nil {
		t.Fatal(err)
	}
	pi := f.intentFor(t, b)
	ev := intentEvent(payment.EventIntentSucceeded, pi.ID, b)
	for range 3 { // Stripe delivers at least once
		if err := s.HandleWebhook(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	p := getPayment(t, b)
	if p.Status != payment.StatusSucceeded {
		t.Fatalf("status = %s", p.Status)
	}
	evs := outboxFor(t, p.ID)
	if len(evs) != 1 || evs[0].Type != payment.EventPaymentSucceeded {
		t.Fatalf("outbox = %v", eventTypes(evs))
	}
	env := evs[0].Payload
	if env.EventType != payment.EventPaymentSucceeded || env.AggregateID != p.ID || env.EventID == uuid.Nil {
		t.Fatalf("envelope = %+v", env)
	}
	if env.Payload.BookingID != b || env.Payload.PaymentID != p.ID || env.Payload.AmountCents != 4200 ||
		env.Payload.Currency != "USD" || env.Payload.Status != payment.StatusSucceeded {
		t.Fatalf("payload = %+v", env.Payload)
	}
}

func TestWebhookFailedThenSucceeded(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 4200, "USD"); err != nil {
		t.Fatal(err)
	}
	pi := f.intentFor(t, b)
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentPaymentFailed, pi.ID, b)); err != nil {
		t.Fatal(err)
	}
	p := getPayment(t, b)
	if p.Status != payment.StatusFailed {
		t.Fatalf("status = %s", p.Status)
	}
	// The user tries another card.
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentSucceeded, pi.ID, b)); err != nil {
		t.Fatal(err)
	}
	if p := getPayment(t, b); p.Status != payment.StatusSucceeded {
		t.Fatalf("status = %s", p.Status)
	}
	got := eventTypes(outboxFor(t, p.ID))
	if !slices.Equal(got, []string{payment.EventPaymentFailed, payment.EventPaymentSucceeded}) {
		t.Fatalf("outbox = %v", got)
	}
	// payment_failed after success (out of order) changes nothing.
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentPaymentFailed, pi.ID, b)); err != nil {
		t.Fatal(err)
	}
	if p := getPayment(t, b); p.Status != payment.StatusSucceeded {
		t.Fatalf("status = %s", p.Status)
	}
}

// The webhook can beat CreatePayment's second step (or CreatePayment crashed after Stripe
// answered): the payment is found by the booking ID in the PaymentIntent's metadata.
func TestWebhookBeforeIntentRecorded(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	f.duringNew = func() {
		pi := f.intentFor(t, b)
		if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentSucceeded, pi.ID, b)); err != nil {
			t.Error(err)
		}
	}
	secret, err := s.Create(ctx, b, 4200, "USD")
	if err != nil || secret == "" {
		t.Fatalf("Create = %q, %v", secret, err)
	}
	p := getPayment(t, b)
	if p.Status != payment.StatusSucceeded || p.ProviderRef == nil || *p.ProviderRef != f.intentFor(t, b).ID {
		t.Fatalf("payment = %+v", p)
	}
	if got := eventTypes(outboxFor(t, p.ID)); !slices.Equal(got, []string{payment.EventPaymentSucceeded}) {
		t.Fatalf("outbox = %v", got)
	}
}

func TestWebhookForUnknownIntentIsIgnored(t *testing.T) {
	s, _ := newService(t)
	// e.g. `stripe trigger payment_intent.succeeded`: no metadata, not ours.
	ev := payment.WebhookEvent{ID: "evt_" + uuid.NewString(), Type: payment.EventIntentSucceeded, ObjectID: "pi_nope", PaymentIntentID: "pi_nope"}
	if err := s.HandleWebhook(ctx, ev); err != nil {
		t.Fatal(err)
	}
	// Our metadata, but a booking this service never saw.
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentSucceeded, "pi_other", uuid.New())); err != nil {
		t.Fatal(err)
	}
}

func TestWebhookCanceled(t *testing.T) {
	s, f := newService(t)
	b := uuid.New()
	if _, err := s.Create(ctx, b, 4200, "USD"); err != nil {
		t.Fatal(err)
	}
	pi := f.intentFor(t, b)
	if err := s.HandleWebhook(ctx, intentEvent(payment.EventIntentCanceled, pi.ID, b)); err != nil {
		t.Fatal(err)
	}
	p := getPayment(t, b)
	if p.Status != payment.StatusCancelled {
		t.Fatalf("status = %s", p.Status)
	}
	if got := outboxFor(t, p.ID); len(got) != 0 {
		t.Fatalf("outbox = %v", eventTypes(got))
	}
}

// Stripe's refund webhook arrives before RefundPayment recorded the refund.
func TestRefundWebhookBeforeRecord(t *testing.T) {
	s, f := newService(t)
	b, p := paid(t, s, f)
	ev := refundEvent(payment.EventRefundCreated, "re_early", "succeeded", f.intentFor(t, b).ID, b)
	if err := s.HandleWebhook(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if st := refundStatus(t, p.ID); st != payment.RefundSucceeded {
		t.Fatalf("refund status = %s", st)
	}
	if err := s.Refund(ctx, b); err != nil { // booking's call arrives: already done
		t.Fatal(err)
	}
	if got := eventTypes(outboxFor(t, p.ID)); !slices.Equal(got, []string{payment.EventPaymentSucceeded, payment.EventPaymentRefunded}) {
		t.Fatalf("outbox = %v", got)
	}
}

func TestWebhookWithoutID(t *testing.T) {
	s, _ := newService(t)
	if err := s.HandleWebhook(ctx, payment.WebhookEvent{Type: payment.EventIntentSucceeded}); err == nil {
		t.Fatal("want an error")
	}
}
