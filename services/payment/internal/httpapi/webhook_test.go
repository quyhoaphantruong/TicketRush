package httpapi_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87/webhook"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/httpapi"
	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

// A made-up secret for tests only; real ones come from STRIPE_WEBHOOK_SECRET.
const testSecret = "whsec_test_only_not_a_real_secret"

type fakeHooks struct {
	mu   sync.Mutex
	got  []payment.WebhookEvent
	fail error
}

func (f *fakeHooks) HandleWebhook(_ context.Context, ev payment.WebhookEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return f.fail
	}
	f.got = append(f.got, ev)
	return nil
}

func serve(t *testing.T) (*fakeHooks, *httptest.Server) {
	t.Helper()
	h := &fakeHooks{}
	srv := httptest.NewServer(httpapi.NewRouter(h, testSecret, nil, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	return h, srv
}

// post sends body signed with secret, like Stripe does.
func post(t *testing.T, srv *httptest.Server, body, secret string, at time.Time) *http.Response {
	t.Helper()
	signed := webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{
		Payload: []byte(body), Secret: secret, Timestamp: at,
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/webhooks/stripe", bytes.NewReader(signed.Payload))
	req.Header.Set("Stripe-Signature", signed.Header)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res
}

// An API version other than stripe-go's, as a Stripe account's default may be.
const eventJSON = `{
  "id": %q, "object": "event", "api_version": "2020-08-27", "type": %q,
  "data": {"object": %s}
}`

func intentJSON(id, status, booking string) string {
	return fmt.Sprintf(`{"id": %q, "object": "payment_intent", "status": %q, "amount": 4200, "currency": "usd",
		"metadata": {"booking_id": %q, "payment_id": "p"}}`, id, status, booking)
}

func TestSucceededEvent(t *testing.T) {
	h, srv := serve(t)
	body := fmt.Sprintf(eventJSON, "evt_1", "payment_intent.succeeded", intentJSON("pi_1", "succeeded", "b-1"))
	if res := post(t, srv, body, testSecret, time.Now()); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	want := payment.WebhookEvent{ID: "evt_1", Type: payment.EventIntentSucceeded, ObjectID: "pi_1",
		Status: "succeeded", PaymentIntentID: "pi_1", BookingID: "b-1"}
	if len(h.got) != 1 || h.got[0] != want {
		t.Fatalf("got %+v", h.got)
	}
}

func TestRefundEvent(t *testing.T) {
	h, srv := serve(t)
	refund := `{"id": "re_1", "object": "refund", "status": "succeeded", "payment_intent": "pi_1", "metadata": {"booking_id": "b-1"}}`
	body := fmt.Sprintf(eventJSON, "evt_2", "refund.updated", refund)
	if res := post(t, srv, body, testSecret, time.Now()); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	want := payment.WebhookEvent{ID: "evt_2", Type: payment.EventRefundUpdated, ObjectID: "re_1",
		Status: "succeeded", PaymentIntentID: "pi_1", BookingID: "b-1"}
	if len(h.got) != 1 || h.got[0] != want {
		t.Fatalf("got %+v", h.got)
	}
}

func TestBadSignatures(t *testing.T) {
	h, srv := serve(t)
	body := fmt.Sprintf(eventJSON, "evt_3", "payment_intent.succeeded", intentJSON("pi_1", "succeeded", "b-1"))
	cases := map[string]*http.Response{
		"wrong secret": post(t, srv, body, "whsec_someone_else", time.Now()),
		"too old":      post(t, srv, body, testSecret, time.Now().Add(-time.Hour)),
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/webhooks/stripe", bytes.NewReader([]byte(body)))
	res, err := http.DefaultClient.Do(req) // no Stripe-Signature at all
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	cases["no header"] = res
	for name, res := range cases {
		if res.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, res.StatusCode)
		}
	}
	if len(h.got) != 0 {
		t.Fatalf("handled %d forged events", len(h.got))
	}
}

func TestIgnoredEventType(t *testing.T) {
	h, srv := serve(t)
	body := fmt.Sprintf(eventJSON, "evt_4", "customer.created", `{"id": "cus_1", "object": "customer"}`)
	if res := post(t, srv, body, testSecret, time.Now()); res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if len(h.got) != 0 {
		t.Fatalf("got %+v", h.got)
	}
}

func TestHandlerErrorAsksStripeToRetry(t *testing.T) {
	h, srv := serve(t)
	h.fail = errors.New("database down")
	body := fmt.Sprintf(eventJSON, "evt_5", "payment_intent.payment_failed", intentJSON("pi_1", "requires_payment_method", "b-1"))
	if res := post(t, srv, body, testSecret, time.Now()); res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", res.StatusCode)
	}
}

func TestHealthz(t *testing.T) {
	_, srv := serve(t)
	res, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
}
