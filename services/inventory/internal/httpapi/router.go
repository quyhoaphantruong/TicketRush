// Package httpapi is the inventory service's REST layer.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/availability"
	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
)

// Holds is what the holds handlers need. *hold.Service implements it.
type Holds interface {
	Create(ctx context.Context, in hold.CreateInput) (hold.Hold, error)
	Release(ctx context.Context, userID, holdID uuid.UUID) error
}

// Availability is what the availability handler needs. *availability.Service implements it.
type Availability interface {
	Get(ctx context.Context, eventID uuid.UUID) (availability.Event, error)
}

// NewRouter wires all routes.
func NewRouter(holds Holds, avail Availability, db Pinger, log *slog.Logger) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", readyz(db, log))

	h := &holdsHandler{holds: holds, log: log}
	a := &availabilityHandler{avail: avail, log: log}
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/events/{id}/availability", a.get)
		r.Post("/holds", h.create)
		r.Delete("/holds/{id}", h.release)
	})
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
