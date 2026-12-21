package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/availability"
)

type fakeAvailability struct {
	ev  availability.Event
	err error
	got uuid.UUID
}

func (f *fakeAvailability) Get(_ context.Context, eventID uuid.UUID) (availability.Event, error) {
	f.got = eventID
	return f.ev, f.err
}

func doAvailability(t *testing.T, a *fakeAvailability, id string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	// No X-User-ID: this endpoint is public.
	newTestRouter(&fakeHolds{}, a).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/events/"+id+"/availability", nil))
	return w, decode(t, w)
}

func TestAvailability_Success(t *testing.T) {
	a := &fakeAvailability{ev: availability.Event{Currency: "USD", Seats: []availability.Seat{
		{SeatID: seatA, PriceCents: 5000, Available: true},
		{SeatID: seatB, PriceCents: 7000, Available: false},
	}}}

	w, body := doAvailability(t, a, eventID.String())

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", w.Code, w.Body.String())
	}
	if a.got != eventID {
		t.Errorf("service got event %s, want %s", a.got, eventID)
	}
	if body["currency"] != "USD" {
		t.Errorf("currency = %v", body["currency"])
	}
	seats, _ := body["seats"].([]any)
	if len(seats) != 2 {
		t.Fatalf("seats = %v", body["seats"])
	}
	first, _ := seats[0].(map[string]any)
	second, _ := seats[1].(map[string]any)
	if first["seat_id"] != seatA.String() || first["price_cents"] != float64(5000) || first["available"] != true {
		t.Errorf("first seat = %v", first)
	}
	if second["available"] != false {
		t.Errorf("second seat = %v, want available false", second)
	}
	if cc := w.Header().Get("Cache-Control"); cc == "" {
		t.Error("Cache-Control missing")
	}
}

func TestAvailability_Errors(t *testing.T) {
	tests := []struct {
		name       string
		id         string
		serviceErr error
		wantStatus int
		wantCode   string
	}{
		{name: "id not a uuid", id: "abc", wantStatus: 404, wantCode: "EVENT_NOT_FOUND"},
		{name: "unknown event", id: eventID.String(), serviceErr: availability.ErrEventNotFound, wantStatus: 404, wantCode: "EVENT_NOT_FOUND"},
		{name: "internal", id: eventID.String(), serviceErr: errors.New("db down"), wantStatus: 500, wantCode: "INTERNAL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w, body := doAvailability(t, &fakeAvailability{err: tc.serviceErr}, tc.id)
			if w.Code != tc.wantStatus || body["code"] != tc.wantCode {
				t.Fatalf("got %d %v, want %d %s", w.Code, body["code"], tc.wantStatus, tc.wantCode)
			}
		})
	}
}
