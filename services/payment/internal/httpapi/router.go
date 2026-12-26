// Package httpapi is the payment service's public HTTP layer: Stripe's webhook and /healthz.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"

	"github.com/quyhoaphantruong/TicketRush/services/payment/internal/payment"
)

// maxBody caps a webhook body. Stripe's events are far smaller.
const maxBody = 1 << 20

// Webhooks is what the handler needs. *payment.Service implements it.
type Webhooks interface {
	HandleWebhook(ctx context.Context, ev payment.WebhookEvent) error
}

// NewRouter wires the routes. secret is the webhook signing secret (whsec_...).
func NewRouter(hooks Webhooks, secret string, db Pinger, log *slog.Logger) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", readyz(db, log))
	h := &webhookHandler{hooks: hooks, secret: secret, log: log}
	r.Post("/api/v1/webhooks/stripe", h.stripe)
	return r
}

type webhookHandler struct {
	hooks  Webhooks
	secret string
	log    *slog.Logger
}

// stripe handles POST /api/v1/webhooks/stripe (docs/03-api-design.md):
//  1. verify Stripe-Signature with the webhook secret, else 400 (anyone could post a fake "paid")
//  2. record the event in one transaction (dedupe, payment/refund, outbox)
//  3. 200. A duplicate is 200 too; any error is 500, so Stripe sends the event again.
func (h *webhookHandler) stripe(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "Could not read the body")
		return
	}
	// The API version check is off on purpose: Stripe sends events in the account's API
	// version, which may differ from stripe-go's, and only a few stable fields are read.
	ev, err := webhook.ConstructEventWithOptions(body, r.Header.Get("Stripe-Signature"), h.secret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		h.log.WarnContext(r.Context(), "stripe webhook rejected", "err", err)
		writeError(w, http.StatusBadRequest, "INVALID_SIGNATURE", "Stripe-Signature does not match")
		return
	}

	we, handled, err := toWebhookEvent(ev)
	if err != nil {
		h.log.ErrorContext(r.Context(), "decode stripe event", "stripe_event", ev.ID, "type", ev.Type, "err", err)
		writeError(w, http.StatusBadRequest, "BAD_EVENT", "Could not decode the event")
		return
	}
	if handled {
		if err := h.hooks.HandleWebhook(r.Context(), we); err != nil {
			h.log.ErrorContext(r.Context(), "handle stripe event", "stripe_event", ev.ID, "type", ev.Type, "err", err)
			writeError(w, http.StatusInternalServerError, "INTERNAL", "Try again")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"received": true})
}

// toWebhookEvent reads the fields the service needs. handled is false for event types the
// service ignores.
func toWebhookEvent(ev stripe.Event) (payment.WebhookEvent, bool, error) {
	t := string(ev.Type)
	we := payment.WebhookEvent{ID: ev.ID, Type: t}
	if ev.Data == nil {
		return we, false, errors.New("event has no data")
	}
	switch {
	case payment.IsIntentEvent(t):
		var pi stripe.PaymentIntent
		if err := json.Unmarshal(ev.Data.Raw, &pi); err != nil {
			return we, false, err
		}
		we.ObjectID, we.PaymentIntentID, we.Status = pi.ID, pi.ID, string(pi.Status)
		we.BookingID = pi.Metadata["booking_id"]
	case payment.IsRefundEvent(t):
		var re stripe.Refund
		if err := json.Unmarshal(ev.Data.Raw, &re); err != nil {
			return we, false, err
		}
		we.ObjectID, we.Status = re.ID, string(re.Status)
		if re.PaymentIntent != nil {
			we.PaymentIntentID = re.PaymentIntent.ID
		}
		we.BookingID = re.Metadata["booking_id"]
	default:
		return we, false, nil
	}
	if we.ObjectID == "" {
		return we, false, errors.New("event object has no id")
	}
	return we, true, nil
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Code: code, Message: message, Details: map[string]any{}})
}
