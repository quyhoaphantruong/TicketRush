package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
)

const maxBodyBytes = 4 << 10

type bookingsHandler struct {
	bookings Bookings
	log      *slog.Logger
}

type createBookingRequest struct {
	HoldID uuid.UUID `json:"hold_id"`
}

type createBookingResponse struct {
	BookingID    uuid.UUID `json:"booking_id"`
	Status       string    `json:"status"`
	TotalCents   int64     `json:"total_cents"`
	Currency     string    `json:"currency"`
	ExpiresAt    string    `json:"expires_at"`
	ClientSecret string    `json:"client_secret,omitempty"` // empty once the booking is no longer PENDING_PAYMENT
}

type itemJSON struct {
	SeatID     uuid.UUID `json:"seat_id"`
	PriceCents int64     `json:"price_cents"`
}

type bookingJSON struct {
	BookingID  uuid.UUID  `json:"booking_id"`
	EventID    uuid.UUID  `json:"event_id"`
	Status     string     `json:"status"`
	Items      []itemJSON `json:"items"`
	TotalCents int64      `json:"total_cents"`
	Currency   string     `json:"currency"`
	ExpiresAt  string     `json:"expires_at"`
	CreatedAt  string     `json:"created_at"`
}

type listBookingsResponse struct {
	Items      []bookingJSON `json:"items"`
	NextCursor *string       `json:"next_cursor"` // null on the last page
}

type cancelBookingResponse struct {
	BookingID uuid.UUID `json:"booking_id"`
	Status    string    `json:"status"`
}

func utc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toJSON(b booking.Booking) bookingJSON {
	items := make([]itemJSON, len(b.Items))
	for i, it := range b.Items {
		items[i] = itemJSON{SeatID: it.SeatID, PriceCents: it.PriceCents}
	}
	return bookingJSON{
		BookingID: b.ID, EventID: b.EventID, Status: b.Status, Items: items,
		TotalCents: b.TotalCents, Currency: b.Currency, ExpiresAt: utc(b.ExpiresAt), CreatedAt: utc(b.CreatedAt),
	}
}

// create handles POST /api/v1/bookings.
func (h *bookingsHandler) create(w http.ResponseWriter, r *http.Request) {
	user, ok := callerID(w, r)
	if !ok {
		return
	}
	key, err := uuid.Parse(r.Header.Get("Idempotency-Key"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "MISSING_IDEMPOTENCY_KEY", "Idempotency-Key header must be a UUID", nil)
		return
	}
	var req createBookingRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields() // a client-sent price is refused, not silently trusted
	if err := dec.Decode(&req); err != nil || req.HoldID == uuid.Nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "Body must be {\"hold_id\"}", nil)
		return
	}

	c, err := h.bookings.Create(r.Context(), booking.CreateInput{UserID: user, HoldID: req.HoldID, IdempotencyKey: key.String()})
	switch {
	case err == nil:
	case errors.Is(err, booking.ErrHoldNotFound):
		writeError(w, http.StatusNotFound, "HOLD_NOT_FOUND", "Hold not found", nil)
		return
	case errors.Is(err, booking.ErrHoldExpired):
		writeError(w, http.StatusConflict, "HOLD_EXPIRED", "The hold has expired; choose your seats again", nil)
		return
	case errors.Is(err, booking.ErrHoldAlreadyUsed):
		writeError(w, http.StatusConflict, "HOLD_ALREADY_USED", "A booking already exists for this hold", nil)
		return
	case errors.Is(err, booking.ErrIdempotencyKeyReused):
		writeError(w, http.StatusUnprocessableEntity, "IDEMPOTENCY_KEY_REUSED", "Idempotency-Key was used for a different request", nil)
		return
	default:
		h.writeInternal(w, r, "create booking", err)
		return
	}

	b := c.Booking
	writeJSON(w, http.StatusCreated, createBookingResponse{
		BookingID: b.ID, Status: b.Status, TotalCents: b.TotalCents, Currency: b.Currency,
		ExpiresAt: utc(b.ExpiresAt), ClientSecret: c.ClientSecret,
	})
}

// list handles GET /api/v1/bookings?limit=&cursor=&event_id=.
func (h *bookingsHandler) list(w http.ResponseWriter, r *http.Request) {
	user, ok := callerID(w, r)
	if !ok {
		return
	}
	in := booking.ListInput{UserID: user, Limit: booking.DefaultPageSize, Cursor: r.URL.Query().Get("cursor")}
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > booking.MaxPageSize {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "limit must be between 1 and 100", nil)
			return
		}
		in.Limit = n
	}
	if s := r.URL.Query().Get("event_id"); s != "" {
		id, err := uuid.Parse(s)
		if err != nil {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "event_id must be a UUID", nil)
			return
		}
		in.EventID = id
	}

	page, err := h.bookings.List(r.Context(), in)
	switch {
	case errors.Is(err, booking.ErrInvalidCursor):
		writeError(w, http.StatusBadRequest, "INVALID_CURSOR", "cursor is not valid; start again without it", nil)
		return
	case err != nil:
		h.writeInternal(w, r, "list bookings", err)
		return
	}
	resp := listBookingsResponse{Items: make([]bookingJSON, len(page.Items))}
	for i, b := range page.Items {
		resp.Items[i] = toJSON(b)
	}
	if page.NextCursor != "" {
		resp.NextCursor = &page.NextCursor
	}
	writeJSON(w, http.StatusOK, resp)
}

// get handles GET /api/v1/bookings/{id}. The frontend polls it until the status is no
// longer PENDING_PAYMENT.
func (h *bookingsHandler) get(w http.ResponseWriter, r *http.Request) {
	user, id, ok := userAndBooking(w, r)
	if !ok {
		return
	}
	b, err := h.bookings.Get(r.Context(), user, id)
	switch {
	case errors.Is(err, booking.ErrBookingNotFound):
		writeNotFound(w)
	case err != nil:
		h.writeInternal(w, r, "get booking", err)
	default:
		writeJSON(w, http.StatusOK, toJSON(b))
	}
}

// cancel handles POST /api/v1/bookings/{id}/cancel. Cancelling twice gives the same 202.
func (h *bookingsHandler) cancel(w http.ResponseWriter, r *http.Request) {
	user, id, ok := userAndBooking(w, r)
	if !ok {
		return
	}
	b, err := h.bookings.Cancel(r.Context(), user, id)
	switch {
	case errors.Is(err, booking.ErrBookingNotFound):
		writeNotFound(w)
	case errors.Is(err, booking.ErrNotCancellable):
		writeError(w, http.StatusConflict, "NOT_CANCELLABLE", "This booking has expired", nil)
	case err != nil:
		h.writeInternal(w, r, "cancel booking", err)
	default:
		// 202: a paid booking's refund is still on its way (REFUNDED comes later).
		writeJSON(w, http.StatusAccepted, cancelBookingResponse{BookingID: b.ID, Status: b.Status})
	}
}

func userAndBooking(w http.ResponseWriter, r *http.Request) (user, id uuid.UUID, ok bool) {
	if user, ok = callerID(w, r); !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeNotFound(w)
		return user, id, false
	}
	return user, id, true
}

func writeNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "BOOKING_NOT_FOUND", "Booking not found", nil)
}

// writeInternal answers 503 when inventory or payment didn't answer (the booking is in a
// known state, so trying again is safe) and 500 for anything else. Both are logged here.
func (h *bookingsHandler) writeInternal(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.ErrorContext(r.Context(), what+" failed", "err", err)
	if errors.Is(err, booking.ErrUnavailable) {
		w.Header().Set("Retry-After", "2")
		writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Please try again in a moment", nil)
		return
	}
	writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong", nil)
}
