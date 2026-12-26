package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/catalog/internal/catalog"
)

type fakeCatalog struct {
	page      catalog.Page
	event     catalog.Event
	seats     []catalog.Seat
	err       error
	gotLimit  int
	gotCursor string
	gotID     uuid.UUID
	calls     int
}

func (f *fakeCatalog) ListEvents(_ context.Context, limit int, after string) (catalog.Page, error) {
	f.calls++
	f.gotLimit, f.gotCursor = limit, after
	return f.page, f.err
}

func (f *fakeCatalog) GetEvent(_ context.Context, id uuid.UUID) (catalog.Event, error) {
	f.calls++
	f.gotID = id
	return f.event, f.err
}

func (f *fakeCatalog) ListSeats(_ context.Context, id uuid.UUID) ([]catalog.Seat, error) {
	f.calls++
	f.gotID = id
	return f.seats, f.err
}

var (
	eventID = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	venueID = uuid.MustParse("77777777-7777-7777-7777-777777777777")
	seatA   = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	ict     = time.FixedZone("ICT", 7*3600)
)

func do(t *testing.T, f *fakeCatalog, path string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	NewRouter(f, fakeDB{}, slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	var body map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not JSON: %v: %s", err, w.Body.String())
		}
	}
	return w, body
}

func TestListEvents(t *testing.T) {
	f := &fakeCatalog{page: catalog.Page{
		Items: []catalog.EventSummary{{
			ID: eventID, Name: "Swan Lake", VenueName: "Saigon Opera House",
			StartsAt: time.Date(2026, 12, 20, 20, 0, 0, 0, ict),
		}},
		NextCursor: "abc",
	}}

	w, body := do(t, f, "/api/v1/events?limit=1&cursor=xyz")

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d; body %s", w.Code, w.Body.String())
	}
	if f.gotLimit != 1 || f.gotCursor != "xyz" {
		t.Errorf("service got limit=%d cursor=%q", f.gotLimit, f.gotCursor)
	}
	items, _ := body["items"].([]any)
	if len(items) != 1 || body["next_cursor"] != "abc" {
		t.Fatalf("body = %v", body)
	}
	item := items[0].(map[string]any)
	if item["id"] != eventID.String() || item["name"] != "Swan Lake" ||
		item["venue_name"] != "Saigon Opera House" || item["starts_at"] != "2026-12-20T13:00:00Z" {
		t.Errorf("item = %v", item)
	}
}

func TestListEvents_LastPage(t *testing.T) {
	f := &fakeCatalog{page: catalog.Page{Items: []catalog.EventSummary{}}}

	w, body := do(t, f, "/api/v1/events")

	if w.Code != http.StatusOK || f.gotLimit != catalog.DefaultPageSize || f.gotCursor != "" {
		t.Fatalf("status %d, limit %d, cursor %q", w.Code, f.gotLimit, f.gotCursor)
	}
	// next_cursor must be present and null, and items an empty array, not null.
	if v, ok := body["next_cursor"]; !ok || v != nil {
		t.Errorf("next_cursor = %v (present %v), want null", v, ok)
	}
	if items, ok := body["items"].([]any); !ok || len(items) != 0 {
		t.Errorf("items = %v, want []", body["items"])
	}
}

func TestGetEvent(t *testing.T) {
	f := &fakeCatalog{event: catalog.Event{
		ID: eventID, Name: "Swan Lake", Status: "ACTIVE",
		StartsAt:    time.Date(2026, 12, 20, 20, 0, 0, 0, ict),
		SalesOpenAt: time.Date(2026, 12, 1, 10, 0, 0, 0, ict),
		Venue:       catalog.Venue{ID: venueID, Name: "Saigon Opera House", Address: "7 Lam Son Square", City: "Ho Chi Minh City"},
	}}

	w, body := do(t, f, "/api/v1/events/"+eventID.String())

	if w.Code != http.StatusOK || f.gotID != eventID {
		t.Fatalf("status %d, id %s; body %s", w.Code, f.gotID, w.Body.String())
	}
	if body["id"] != eventID.String() || body["name"] != "Swan Lake" || body["status"] != "ACTIVE" ||
		body["starts_at"] != "2026-12-20T13:00:00Z" || body["sales_open_at"] != "2026-12-01T03:00:00Z" {
		t.Errorf("body = %v", body)
	}
	venue, _ := body["venue"].(map[string]any)
	if venue["id"] != venueID.String() || venue["name"] != "Saigon Opera House" ||
		venue["address"] != "7 Lam Son Square" || venue["city"] != "Ho Chi Minh City" {
		t.Errorf("venue = %v", venue)
	}
}

func TestSeats(t *testing.T) {
	f := &fakeCatalog{seats: []catalog.Seat{{ID: seatA, RowLabel: "A", SeatNumber: 1, SeatType: "VIP"}}}

	w, body := do(t, f, "/api/v1/events/"+eventID.String()+"/seats")

	if w.Code != http.StatusOK || f.gotID != eventID {
		t.Fatalf("status %d, id %s; body %s", w.Code, f.gotID, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q", got)
	}
	seats, _ := body["seats"].([]any)
	if len(seats) != 1 {
		t.Fatalf("seats = %v", body["seats"])
	}
	s := seats[0].(map[string]any)
	if s["id"] != seatA.String() || s["row_label"] != "A" || s["seat_number"] != "1" || s["seat_type"] != "VIP" {
		t.Errorf("seat = %v", s)
	}
}

func TestSeats_NoSeatsIsEmptyArray(t *testing.T) {
	w, body := do(t, &fakeCatalog{}, "/api/v1/events/"+eventID.String()+"/seats")
	if seats, ok := body["seats"].([]any); w.Code != http.StatusOK || !ok || len(seats) != 0 {
		t.Fatalf("status %d, seats %v; want 200 and []", w.Code, body["seats"])
	}
}

func TestErrors(t *testing.T) {
	id := eventID.String()
	tests := []struct {
		name       string
		path       string
		serviceErr error
		wantStatus int
		wantCode   string
	}{
		{name: "limit not a number", path: "/api/v1/events?limit=abc", wantStatus: 400, wantCode: "BAD_REQUEST"},
		{name: "limit zero", path: "/api/v1/events?limit=0", wantStatus: 400, wantCode: "BAD_REQUEST"},
		{name: "limit too big", path: "/api/v1/events?limit=101", wantStatus: 400, wantCode: "BAD_REQUEST"},
		{name: "bad cursor", path: "/api/v1/events?cursor=x", serviceErr: catalog.ErrInvalidCursor, wantStatus: 400, wantCode: "INVALID_CURSOR"},
		{name: "list internal", path: "/api/v1/events", serviceErr: errors.New("db down"), wantStatus: 500, wantCode: "INTERNAL"},
		{name: "event id not a uuid", path: "/api/v1/events/abc", wantStatus: 404, wantCode: "EVENT_NOT_FOUND"},
		{name: "event not found", path: "/api/v1/events/" + id, serviceErr: catalog.ErrEventNotFound, wantStatus: 404, wantCode: "EVENT_NOT_FOUND"},
		{name: "event internal", path: "/api/v1/events/" + id, serviceErr: errors.New("db down"), wantStatus: 500, wantCode: "INTERNAL"},
		{name: "seats id not a uuid", path: "/api/v1/events/abc/seats", wantStatus: 404, wantCode: "EVENT_NOT_FOUND"},
		{name: "seats not found", path: "/api/v1/events/" + id + "/seats", serviceErr: catalog.ErrEventNotFound, wantStatus: 404, wantCode: "EVENT_NOT_FOUND"},
		{name: "seats internal", path: "/api/v1/events/" + id + "/seats", serviceErr: errors.New("db down"), wantStatus: 500, wantCode: "INTERNAL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeCatalog{err: tc.serviceErr}

			w, body := do(t, f, tc.path)

			if w.Code != tc.wantStatus || body["code"] != tc.wantCode {
				t.Fatalf("got %d %v, want %d %s", w.Code, body["code"], tc.wantStatus, tc.wantCode)
			}
			if _, ok := body["message"].(string); !ok {
				t.Errorf("message missing: %v", body)
			}
			if _, ok := body["details"].(map[string]any); !ok {
				t.Errorf("details missing: %v", body)
			}
			if tc.serviceErr == nil && f.calls != 0 {
				t.Errorf("service called for a request that should fail early")
			}
			// Errors must not be cached by the CDN.
			if cc := w.Header().Get("Cache-Control"); cc != "" {
				t.Errorf("Cache-Control = %q on an error", cc)
			}
		})
	}
}

func TestHealthz(t *testing.T) {
	w := httptest.NewRecorder()
	NewRouter(&fakeCatalog{}, fakeDB{}, slog.Default()).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}
