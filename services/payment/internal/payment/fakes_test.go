package payment_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/testdb"
)

func TestMain(m *testing.M) { os.Exit(testdb.Start(m)) }

// fakeStripe is an in-memory Stripe: idempotency keys return the first answer, like the real one.
type fakeStripe struct {
	mu        sync.Mutex
	byKey     map[string]payment.Intent
	intents   map[string]*payment.Intent
	refunds   map[string]payment.StripeRefund // by idempotency key
	inputs    map[string]payment.CreateIntentInput
	creates   int
	cancels   int
	refundsN  int
	failNext  error  // the next call fails with this
	refundSt  string // status of new refunds; default "pending"
	duringNew func() // runs inside CreatePaymentIntent, after the intent exists
}

func newFakeStripe() *fakeStripe {
	return &fakeStripe{
		byKey: map[string]payment.Intent{}, intents: map[string]*payment.Intent{},
		refunds: map[string]payment.StripeRefund{}, inputs: map[string]payment.CreateIntentInput{},
	}
}

func (f *fakeStripe) takeFail() error {
	err := f.failNext
	f.failNext = nil
	return err
}

func (f *fakeStripe) CreatePaymentIntent(_ context.Context, in payment.CreateIntentInput) (payment.Intent, error) {
	f.mu.Lock()
	f.creates++
	if err := f.takeFail(); err != nil {
		f.mu.Unlock()
		return payment.Intent{}, err
	}
	in2, ok := f.byKey[in.IdempotencyKey]
	if !ok {
		id := "pi_" + uuid.NewString()[:8]
		in2 = payment.Intent{ID: id, ClientSecret: id + "_secret_x", Status: "requires_payment_method"}
		f.byKey[in.IdempotencyKey] = in2
		cp := in2
		f.intents[id] = &cp
		f.inputs[id] = in
	}
	during := f.duringNew
	f.duringNew = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return in2, nil
}

func (f *fakeStripe) CancelPaymentIntent(_ context.Context, id string) (payment.Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels++
	if err := f.takeFail(); err != nil {
		return payment.Intent{}, err
	}
	pi, ok := f.intents[id]
	if !ok {
		return payment.Intent{}, fmt.Errorf("%w: no such intent", payment.ErrProviderRejected)
	}
	switch pi.Status {
	case payment.IntentSucceeded, payment.IntentProcessing, payment.IntentCanceled:
	default:
		pi.Status = payment.IntentCanceled
	}
	return *pi, nil
}

func (f *fakeStripe) CreateRefund(_ context.Context, in payment.CreateRefundInput) (payment.StripeRefund, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refundsN++
	if err := f.takeFail(); err != nil {
		return payment.StripeRefund{}, err
	}
	if r, ok := f.refunds[in.IdempotencyKey]; ok {
		return r, nil
	}
	st := f.refundSt
	if st == "" {
		st = "pending"
	}
	r := payment.StripeRefund{ID: "re_" + uuid.NewString()[:8], Status: st}
	f.refunds[in.IdempotencyKey] = r
	return r, nil
}

// setStatus plays the user (or Stripe) moving a PaymentIntent.
func (f *fakeStripe) setStatus(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intents[id].Status = status
}

func (f *fakeStripe) intentFor(t *testing.T, bookingID uuid.UUID) payment.Intent {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	in, ok := f.byKey[bookingID.String()]
	if !ok {
		t.Fatalf("no payment intent for booking %s", bookingID)
	}
	return *f.intents[in.ID]
}

var errStripeDown = fmt.Errorf("%w: connection refused", payment.ErrProviderUnavailable)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newService(t *testing.T) (*payment.Service, *fakeStripe) {
	t.Helper()
	f := newFakeStripe()
	return payment.NewService(testdb.Pool(t), f, quietLog()), f
}

// ---------- reading the database ----------

type paymentRow struct {
	ID          uuid.UUID
	Status      string
	ProviderRef *string
	Amount      int64
	Currency    string
}

func getPayment(t *testing.T, bookingID uuid.UUID) paymentRow {
	t.Helper()
	var p paymentRow
	err := testdb.Pool(t).QueryRow(context.Background(),
		`SELECT id, status, provider_ref, amount_cents, currency FROM payments WHERE booking_id = $1`, bookingID).
		Scan(&p.ID, &p.Status, &p.ProviderRef, &p.Amount, &p.Currency)
	if err != nil {
		t.Fatalf("get payment for booking %s: %v", bookingID, err)
	}
	return p
}

func refundStatus(t *testing.T, paymentID uuid.UUID) string {
	t.Helper()
	var s string
	err := testdb.Pool(t).QueryRow(context.Background(), `SELECT status FROM refunds WHERE payment_id = $1`, paymentID).Scan(&s)
	if err != nil {
		t.Fatalf("refund for payment %s: %v", paymentID, err)
	}
	return s
}

type outboxEvent struct {
	Type    string
	Payload struct {
		EventID     uuid.UUID `json:"event_id"`
		EventType   string    `json:"event_type"`
		AggregateID uuid.UUID `json:"aggregate_id"`
		Payload     struct {
			BookingID   uuid.UUID  `json:"booking_id"`
			PaymentID   uuid.UUID  `json:"payment_id"`
			AmountCents int64      `json:"amount_cents"`
			Currency    string     `json:"currency"`
			Status      string     `json:"status"`
			RefundID    *uuid.UUID `json:"refund_id"`
		} `json:"payload"`
	}
}

func outboxFor(t *testing.T, paymentID uuid.UUID) []outboxEvent {
	t.Helper()
	rows, err := testdb.Pool(t).Query(context.Background(),
		`SELECT event_type, payload FROM outbox WHERE aggregate_id = $1 ORDER BY created_at`, paymentID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []outboxEvent
	for rows.Next() {
		var e outboxEvent
		var raw []byte
		if err := rows.Scan(&e.Type, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &e.Payload); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func eventTypes(evs []outboxEvent) []string {
	var ts []string
	for _, e := range evs {
		ts = append(ts, e.Type)
	}
	return ts
}

func mustBe(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
}
