package httpapi

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/availability"
)

type availabilityHandler struct {
	avail Availability
	log   *slog.Logger
}

type availabilityResponse struct {
	Currency string             `json:"currency"`
	Seats    []availabilitySeat `json:"seats"`
}

type availabilitySeat struct {
	SeatID     uuid.UUID `json:"seat_id"`
	PriceCents int64     `json:"price_cents"`
	Available  bool      `json:"available"`
}

// get handles GET /api/v1/events/{id}/availability. No login needed.
func (h *availabilityHandler) get(w http.ResponseWriter, r *http.Request) {
	eventID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "EVENT_NOT_FOUND", "Event not found", nil)
		return
	}

	ev, err := h.avail.Get(r.Context(), eventID)
	switch {
	case errors.Is(err, availability.ErrEventNotFound):
		writeError(w, http.StatusNotFound, "EVENT_NOT_FOUND", "Event not found", nil)
		return
	case err != nil:
		h.log.ErrorContext(r.Context(), "get availability failed", "err", err, "event_id", eventID)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong", nil)
		return
	}

	resp := availabilityResponse{Currency: ev.Currency, Seats: make([]availabilitySeat, len(ev.Seats))}
	for i, s := range ev.Seats {
		resp.Seats[i] = availabilitySeat{SeatID: s.SeatID, PriceCents: s.PriceCents, Available: s.Available}
	}
	// Display only, and allowed to be a few seconds old: let the CDN absorb the refreshes.
	w.Header().Set("Cache-Control", "public, max-age=2")
	writeJSON(w, http.StatusOK, resp)
}
