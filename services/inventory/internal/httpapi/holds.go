package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
)

const maxBodyBytes = 4 << 10

type holdsHandler struct {
	holds Holds
	log   *slog.Logger
}

type createHoldRequest struct {
	EventID uuid.UUID   `json:"event_id"`
	SeatIDs []uuid.UUID `json:"seat_ids"`
}

type createHoldResponse struct {
	HoldID     uuid.UUID   `json:"hold_id"`
	SeatIDs    []uuid.UUID `json:"seat_ids"`
	TotalCents int64       `json:"total_cents"`
	Currency   string      `json:"currency"`
	ExpiresAt  string      `json:"expires_at"`
}

// create handles POST /api/v1/holds.
func (h *holdsHandler) create(w http.ResponseWriter, r *http.Request) {
	user, ok := callerID(w, r)
	if !ok {
		return
	}
	key, err := uuid.Parse(r.Header.Get("Idempotency-Key"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header must be a UUID", nil)
		return
	}

	var req createHoldRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.EventID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "Body must be {\"event_id\", \"seat_ids\"}", nil)
		return
	}

	created, err := h.holds.Create(r.Context(), hold.CreateInput{
		UserID:         user,
		EventID:        req.EventID,
		SeatIDs:        req.SeatIDs,
		IdempotencyKey: key.String(),
	})
	if err != nil {
		h.writeCreateError(w, r, err)
		return
	}

	writeJSON(w, http.StatusCreated, createHoldResponse{
		HoldID:     created.ID,
		SeatIDs:    created.SeatIDs,
		TotalCents: created.TotalCents,
		Currency:   created.Currency,
		ExpiresAt:  created.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

func (h *holdsHandler) writeCreateError(w http.ResponseWriter, r *http.Request, err error) {
	var taken hold.SeatTakenError
	switch {
	case errors.As(err, &taken):
		writeError(w, http.StatusConflict, "SEAT_TAKEN", "Some seats are no longer available",
			map[string]any{"seat_ids": taken.SeatIDs})
	case errors.Is(err, hold.ErrInvalidSeats):
		writeError(w, http.StatusBadRequest, "INVALID_SEATS", "Choose 1 to 6 different seats from this event", nil)
	case errors.Is(err, hold.ErrActiveHoldExists):
		writeError(w, http.StatusConflict, "ACTIVE_HOLD_EXISTS", "You already have an active hold for this event", nil)
	case errors.Is(err, hold.ErrIdempotencyKeyReused):
		writeError(w, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REUSED", "Idempotency-Key was used for a different request", nil)
	default:
		h.log.ErrorContext(r.Context(), "create hold failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong", nil)
	}
}

// release handles DELETE /api/v1/holds/{id}. Releasing twice also answers 204.
func (h *holdsHandler) release(w http.ResponseWriter, r *http.Request) {
	user, ok := callerID(w, r)
	if !ok {
		return
	}
	holdID, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "HOLD_NOT_FOUND", "Hold not found", nil)
		return
	}

	switch err := h.holds.Release(r.Context(), user, holdID); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, hold.ErrHoldNotFound):
		writeError(w, http.StatusNotFound, "HOLD_NOT_FOUND", "Hold not found", nil)
	case errors.Is(err, hold.ErrHoldAlreadyUsed):
		writeError(w, http.StatusConflict, "HOLD_ALREADY_USED", "This hold is part of a booking; cancel the booking instead", nil)
	default:
		h.log.ErrorContext(r.Context(), "release hold failed", "err", err, "hold_id", holdID)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong", nil)
	}
}
