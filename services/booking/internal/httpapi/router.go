// Package httpapi is the booking service's REST layer.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
)

// Bookings is what the handlers need. *booking.Service implements it.
type Bookings interface {
	Create(ctx context.Context, in booking.CreateInput) (booking.Created, error)
	Get(ctx context.Context, userID, id uuid.UUID) (booking.Booking, error)
	List(ctx context.Context, in booking.ListInput) (booking.Page, error)
	Cancel(ctx context.Context, userID, id uuid.UUID) (booking.Booking, error)
	PaymentSucceeded(ctx context.Context, bookingID uuid.UUID) (booking.Booking, error)
}

// FakePayer marks a fake payment as paid. *fakepayment.Payments implements it.
type FakePayer interface {
	Pay(bookingID uuid.UUID) error
}

// NewRouter wires all routes. devPay non-nil adds the DEV-ONLY POST /dev/bookings/{id}/pay;
// main passes it only when DEV_FAKE_PAYMENTS=true.
func NewRouter(bookings Bookings, devPay FakePayer, db Pinger, log *slog.Logger) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", readyz(db, log))

	h := &bookingsHandler{bookings: bookings, log: log}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/bookings", h.create)
		r.Get("/bookings", h.list)
		r.Get("/bookings/{id}", h.get)
		r.Post("/bookings/{id}/cancel", h.cancel)
	})

	if devPay != nil {
		// Not under /api/v1, so the gateway never routes to it.
		d := &devHandler{bookings: bookings, payer: devPay, log: log}
		r.Post("/dev/bookings/{id}/pay", d.pay)
	}
	return r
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

func writeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	writeJSON(w, status, errorBody{Code: code, Message: message, Details: details})
}

// callerID reads the caller's ID. The gateway validates the JWT and sets X-User-ID;
// this service trusts it. On failure it has already written 401.
func callerID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.Header.Get("X-User-ID"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Missing or invalid user", nil)
		return uuid.Nil, false
	}
	return id, true
}
