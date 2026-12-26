// Package httpapi is the catalog service's REST layer. All routes are public.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
)

// Catalog is what the handlers need. *catalog.Service and *cache.Catalog implement it.
type Catalog interface {
	ListEvents(ctx context.Context, limit int, after string) (catalog.Page, error)
	GetEvent(ctx context.Context, id uuid.UUID) (catalog.Event, error)
	ListSeats(ctx context.Context, eventID uuid.UUID) ([]catalog.Seat, error)
}

// NewRouter wires all routes.
func NewRouter(cat Catalog, db Pinger, log *slog.Logger) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", readyz(db, log))

	h := &eventsHandler{cat: cat, log: log}
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/events", h.list)
		r.Get("/events/{id}", h.get)
		r.Get("/events/{id}/seats", h.seats)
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
