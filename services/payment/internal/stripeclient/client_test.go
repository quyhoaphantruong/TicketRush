package stripeclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/stripeclient"
)

// fakeAPI answers like Stripe's REST API, just enough for the adapter. No test talks to Stripe.
type fakeAPI struct {
	mu       sync.Mutex
	requests []recorded
	answer   func(r *http.Request, form url.Values) (int, string)
}

type recorded struct {
	method, path, idempotencyKey string
	form                         url.Values
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	f.mu.Lock()
	f.requests = append(f.requests, recorded{r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"), form})
	f.mu.Unlock()
	status, out := f.answer(r, form)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, out)
}

func start(t *testing.T, answer func(r *http.Request, form url.Values) (int, string)) (*fakeAPI, *stripeclient.Client) {
	t.Helper()
	api := &fakeAPI{answer: answer}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	return api, stripeclient.New("sk_test_fake_for_tests", stripeclient.WithBaseURL(srv.URL))
}

var ctx = context.Background()

func TestCreatePaymentIntent(t *testing.T) {
	api, c := start(t, func(*http.Request, url.Values) (int, string) {
		return 200, `{"id": "pi_1", "object": "payment_intent", "client_secret": "pi_1_secret_a", "status": "requires_payment_method"}`
	})
	b, p := uuid.New(), uuid.New()
	in, err := c.CreatePaymentIntent(ctx, payment.CreateIntentInput{
		BookingID: b, PaymentID: p, AmountCents: 4200, Currency: "USD", IdempotencyKey: b.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if in != (payment.Intent{ID: "pi_1", ClientSecret: "pi_1_secret_a", Status: "requires_payment_method"}) {
		t.Fatalf("intent = %+v", in)
	}
	r := api.requests[0]
	if r.method != http.MethodPost || r.path != "/v1/payment_intents" || r.idempotencyKey != b.String() {
		t.Fatalf("request = %+v", r)
	}
	f := r.form
	if f.Get("amount") != "4200" || f.Get("currency") != "usd" || f.Get("metadata[booking_id]") != b.String() ||
		f.Get("metadata[payment_id]") != p.String() || f.Get("automatic_payment_methods[enabled]") != "true" {
		t.Fatalf("form = %v", f)
	}
}

func TestCancelPaymentIntent(t *testing.T) {
	_, c := start(t, func(r *http.Request, _ url.Values) (int, string) {
		return 200, `{"id": "pi_1", "object": "payment_intent", "status": "canceled"}`
	})
	in, err := c.CancelPaymentIntent(ctx, "pi_1")
	if err != nil || in.Status != payment.IntentCanceled {
		t.Fatalf("Cancel = %+v, %v", in, err)
	}
}

// Cancelling a PaymentIntent that already succeeded is refused by Stripe; the adapter
// reports the intent's state instead.
func TestCancelAfterSuccess(t *testing.T) {
	api, c := start(t, func(r *http.Request, _ url.Values) (int, string) {
		if r.Method == http.MethodPost {
			return 400, `{"error": {"type": "invalid_request_error", "code": "payment_intent_unexpected_state",
				"message": "You cannot cancel this PaymentIntent because it has a status of succeeded."}}`
		}
		return 200, `{"id": "pi_1", "object": "payment_intent", "status": "succeeded"}`
	})
	in, err := c.CancelPaymentIntent(ctx, "pi_1")
	if err != nil || in.Status != payment.IntentSucceeded {
		t.Fatalf("Cancel = %+v, %v", in, err)
	}
	if len(api.requests) != 2 || api.requests[1].method != http.MethodGet || api.requests[1].path != "/v1/payment_intents/pi_1" {
		t.Fatalf("requests = %+v", api.requests)
	}
}

func TestCreateRefund(t *testing.T) {
	api, c := start(t, func(*http.Request, url.Values) (int, string) {
		return 200, `{"id": "re_1", "object": "refund", "status": "pending"}`
	})
	b := uuid.New()
	r, err := c.CreateRefund(ctx, payment.CreateRefundInput{BookingID: b, PaymentIntentID: "pi_1", AmountCents: 4200, IdempotencyKey: "refund-" + b.String()})
	if err != nil || r != (payment.StripeRefund{ID: "re_1", Status: "pending"}) {
		t.Fatalf("CreateRefund = %+v, %v", r, err)
	}
	req := api.requests[0]
	if req.path != "/v1/refunds" || req.idempotencyKey != "refund-"+b.String() ||
		req.form.Get("payment_intent") != "pi_1" || req.form.Get("amount") != "4200" || req.form.Get("metadata[booking_id]") != b.String() {
		t.Fatalf("request = %+v", req)
	}
}

func TestErrorsAreClassified(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{400, payment.ErrProviderRejected},
		{402, payment.ErrProviderRejected},
		{409, payment.ErrProviderUnavailable}, // idempotent request still in progress
		{429, payment.ErrProviderUnavailable},
		{500, payment.ErrProviderUnavailable},
	} {
		_, c := start(t, func(*http.Request, url.Values) (int, string) {
			return tc.status, `{"error": {"type": "api_error", "message": "nope"}}`
		})
		_, err := c.CreatePaymentIntent(ctx, payment.CreateIntentInput{BookingID: uuid.New(), AmountCents: 1, Currency: "USD", IdempotencyKey: "k"})
		if !errors.Is(err, tc.want) {
			t.Errorf("HTTP %d: err = %v, want %v", tc.status, err, tc.want)
		}
	}
	// Nothing listening at all.
	c := stripeclient.New("sk_test_fake_for_tests", stripeclient.WithBaseURL("http://127.0.0.1:1"))
	if _, err := c.CancelPaymentIntent(ctx, "pi_1"); !errors.Is(err, payment.ErrProviderUnavailable) {
		t.Fatalf("down: err = %v", err)
	}
}
