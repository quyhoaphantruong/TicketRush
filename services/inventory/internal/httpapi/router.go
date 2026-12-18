// Package httpapi is the inventory service's REST layer.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
)

// HoldCreator is what the holds handler needs. *hold.Service implements it.
type HoldCreator interface {
	Create(ctx context.Context, in hold.CreateInput) (hold.Hold, error)
}

// NewRouter wires all routes.
func NewRouter(holds HoldCreator, log *slog.Logger) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	h := &holdsHandler{holds: holds, log: log}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/holds", h.create)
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
