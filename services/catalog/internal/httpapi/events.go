package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
)

// seatsCacheControl: the layout almost never changes, so the CDN and browsers keep it for an hour.
const seatsCacheControl = "public, max-age=3600"

type eventsHandler struct {
	cat Catalog
	log *slog.Logger
}

type listEventsResponse struct {
	Items      []eventItem `json:"items"`
	NextCursor *string     `json:"next_cursor"` // null on the last page
}

type eventItem struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	VenueName string    `json:"venue_name"`
	StartsAt  string    `json:"starts_at"`
}

type eventResponse struct {
	ID          uuid.UUID     `json:"id"`
	Name        string        `json:"name"`
	Status      string        `json:"status"`
	StartsAt    string        `json:"starts_at"`
	SalesOpenAt string        `json:"sales_open_at"`
	Venue       venueResponse `json:"venue"`
}

type venueResponse struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Address string    `json:"address"`
	City    string    `json:"city"`
}

type seatsResponse struct {
	Seats []seatItem `json:"seats"`
}

type seatItem struct {
	ID         uuid.UUID `json:"id"`
	RowLabel   string    `json:"row_label"`
	SeatNumber string    `json:"seat_number"` // a string in the API, so labels like "12A" can come later
	SeatType   string    `json:"seat_type"`
}

func utc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// list handles GET /api/v1/events?limit=&cursor=.
func (h *eventsHandler) list(w http.ResponseWriter, r *http.Request) {
	limit := catalog.DefaultPageSize
	if s := r.URL.Query().Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > catalog.MaxPageSize {
			writeError(w, http.StatusBadRequest, "BAD_REQUEST", "limit must be between 1 and 100", nil)
			return
		}
		limit = n
	}

	page, err := h.cat.ListEvents(r.Context(), limit, r.URL.Query().Get("cursor"))
	switch {
	case errors.Is(err, catalog.ErrInvalidCursor):
		writeError(w, http.StatusBadRequest, "INVALID_CURSOR", "cursor is not valid; start again without it", nil)
		return
	case err != nil:
		h.log.ErrorContext(r.Context(), "list events failed", "err", err)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong", nil)
		return
	}

	resp := listEventsResponse{Items: make([]eventItem, len(page.Items))}
	for i, e := range page.Items {
		resp.Items[i] = eventItem{ID: e.ID, Name: e.Name, VenueName: e.VenueName, StartsAt: utc(e.StartsAt)}
	}
	if page.NextCursor != "" {
		resp.NextCursor = &page.NextCursor
	}
	writeJSON(w, http.StatusOK, resp)
}

// get handles GET /api/v1/events/{id}.
func (h *eventsHandler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := h.eventID(w, r)
	if !ok {
		return
	}
	ev, err := h.cat.GetEvent(r.Context(), id)
	if err != nil {
		h.writeEventError(w, r, err, id)
		return
	}
	writeJSON(w, http.StatusOK, eventResponse{
		ID: ev.ID, Name: ev.Name, Status: ev.Status,
		StartsAt: utc(ev.StartsAt), SalesOpenAt: utc(ev.SalesOpenAt),
		Venue: venueResponse{ID: ev.Venue.ID, Name: ev.Venue.Name, Address: ev.Venue.Address, City: ev.Venue.City},
	})
}

// seats handles GET /api/v1/events/{id}/seats.
func (h *eventsHandler) seats(w http.ResponseWriter, r *http.Request) {
	id, ok := h.eventID(w, r)
	if !ok {
		return
	}
	seats, err := h.cat.ListSeats(r.Context(), id)
	if err != nil {
		h.writeEventError(w, r, err, id)
		return
	}
	resp := seatsResponse{Seats: make([]seatItem, len(seats))}
	for i, s := range seats {
		resp.Seats[i] = seatItem{
			ID: s.ID, RowLabel: s.RowLabel, SeatNumber: strconv.Itoa(int(s.SeatNumber)), SeatType: s.SeatType,
		}
	}
	w.Header().Set("Cache-Control", seatsCacheControl)
	writeJSON(w, http.StatusOK, resp)
}

// eventID parses {id}. A malformed ID can't name an event, so it is a 404 like any unknown ID.
func (h *eventsHandler) eventID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "EVENT_NOT_FOUND", "Event not found", nil)
		return uuid.Nil, false
	}
	return id, true
}

func (h *eventsHandler) writeEventError(w http.ResponseWriter, r *http.Request, err error, id uuid.UUID) {
	if errors.Is(err, catalog.ErrEventNotFound) {
		writeError(w, http.StatusNotFound, "EVENT_NOT_FOUND", "Event not found", nil)
		return
	}
	h.log.ErrorContext(r.Context(), "read event failed", "err", err, "event_id", id)
	writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong", nil)
}
