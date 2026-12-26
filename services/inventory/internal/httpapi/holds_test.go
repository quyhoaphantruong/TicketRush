package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/inventory/internal/hold"
)

type fakeHolds struct {
	hold  hold.Hold
	err   error
	got   hold.CreateInput
	calls int

	releaseErr   error
	releaseUser  uuid.UUID
	releaseHold  uuid.UUID
	releaseCalls int
}

func (f *fakeHolds) Create(_ context.Context, in hold.CreateInput) (hold.Hold, error) {
	f.calls++
	f.got = in
	return f.hold, f.err
}

func (f *fakeHolds) Release(_ context.Context, user, holdID uuid.UUID) error {
	f.releaseCalls++
	f.releaseUser, f.releaseHold = user, holdID
	return f.releaseErr
}

func newTestRouter(f *fakeHolds, a *fakeAvailability) http.Handler {
	if a == nil {
		a = &fakeAvailability{}
	}
	return NewRouter(f, a, fakeDB{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// decode parses a JSON response body; an empty body gives nil.
func decode(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("response is not JSON: %v: %s", err, w.Body.String())
		}
	}
	return body
}

var (
	userID  = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	eventID = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	seatA   = uuid.MustParse("33333333-3333-3333-3333-333333333333")
	seatB   = uuid.MustParse("44444444-4444-4444-4444-444444444444")
	holdID  = uuid.MustParse("55555555-5555-5555-5555-555555555555")
	idemKey = "66666666-6666-6666-6666-666666666666"
)

func validBody() string {
	return `{"event_id":"` + eventID.String() + `","seat_ids":["` + seatA.String() + `","` + seatB.String() + `"]}`
}

type request struct {
	userID string
	key    string
	body   string
}

func validRequest() request {
	return request{userID: userID.String(), key: idemKey, body: validBody()}
}

func do(t *testing.T, f *fakeHolds, req request) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/holds", strings.NewReader(req.body))
	if req.userID != "" {
		r.Header.Set("X-User-ID", req.userID)
	}
	if req.key != "" {
		r.Header.Set("Idempotency-Key", req.key)
	}
	w := httptest.NewRecorder()
	newTestRouter(f, nil).ServeHTTP(w, r)
	return w, decode(t, w)
}

func TestCreateHold_Success(t *testing.T) {
	expires := time.Date(2026, 12, 20, 13, 10, 0, 0, time.FixedZone("ICT", 7*3600))
	f := &fakeHolds{hold: hold.Hold{
		ID: holdID, EventID: eventID, SeatIDs: []uuid.UUID{seatA, seatB},
		TotalCents: 10000, Currency: "USD", ExpiresAt: expires,
	}}

	w, body := do(t, f, validRequest())

	if w.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", w.Code, w.Body.String())
	}
	if body["hold_id"] != holdID.String() || body["currency"] != "USD" || body["total_cents"] != float64(10000) {
		t.Errorf("unexpected body: %v", body)
	}
	if body["expires_at"] != "2026-12-20T06:10:00Z" {
		t.Errorf("expires_at = %v, want UTC RFC 3339", body["expires_at"])
	}
	if seats, _ := body["seat_ids"].([]any); len(seats) != 2 {
		t.Errorf("seat_ids = %v", body["seat_ids"])
	}
	want := hold.CreateInput{UserID: userID, EventID: eventID, SeatIDs: []uuid.UUID{seatA, seatB}, IdempotencyKey: idemKey}
	if f.got.UserID != want.UserID || f.got.EventID != want.EventID ||
		f.got.IdempotencyKey != want.IdempotencyKey || len(f.got.SeatIDs) != 2 {
		t.Errorf("service got %+v, want %+v", f.got, want)
	}
}

func TestCreateHold_Errors(t *testing.T) {
	tests := []struct {
		name       string
		req        func(r *request)
		serviceErr error
		wantStatus int
		wantCode   string
	}{
		{name: "missing user", req: func(r *request) { r.userID = "" }, wantStatus: 401, wantCode: "UNAUTHORIZED"},
		{name: "invalid user", req: func(r *request) { r.userID = "abc" }, wantStatus: 401, wantCode: "UNAUTHORIZED"},
		{name: "missing key", req: func(r *request) { r.key = "" }, wantStatus: 400, wantCode: "MISSING_IDEMPOTENCY_KEY"},
		{name: "key not a uuid", req: func(r *request) { r.key = "retry-1" }, wantStatus: 400, wantCode: "MISSING_IDEMPOTENCY_KEY"},
		{name: "body not json", req: func(r *request) { r.body = "{" }, wantStatus: 400, wantCode: "BAD_REQUEST"},
		{name: "missing event", req: func(r *request) { r.body = `{"seat_ids":[]}` }, wantStatus: 400, wantCode: "BAD_REQUEST"},
		{name: "seat not a uuid", req: func(r *request) {
			r.body = `{"event_id":"` + eventID.String() + `","seat_ids":["x"]}`
		}, wantStatus: 400, wantCode: "BAD_REQUEST"},
		{name: "invalid seats", serviceErr: hold.ErrInvalidSeats, wantStatus: 400, wantCode: "INVALID_SEATS"},
		{name: "active hold", serviceErr: hold.ErrActiveHoldExists, wantStatus: 409, wantCode: "ACTIVE_HOLD_EXISTS"},
		{name: "key reused", serviceErr: hold.ErrIdempotencyKeyReused, wantStatus: 422, wantCode: "IDEMPOTENCY_KEY_REUSED"},
		{name: "internal", serviceErr: errors.New("db down"), wantStatus: 500, wantCode: "INTERNAL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := validRequest()
			if tc.req != nil {
				tc.req(&req)
			}
			f := &fakeHolds{err: tc.serviceErr}

			w, body := do(t, f, req)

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
		})
	}
}

func TestCreateHold_SeatTaken(t *testing.T) {
	// Wrapped, to check the handler uses errors.As rather than a type switch.
	f := &fakeHolds{err: errors.Join(errors.New("ctx"), hold.SeatTakenError{SeatIDs: []uuid.UUID{seatB}})}

	w, body := do(t, f, validRequest())

	if w.Code != http.StatusConflict || body["code"] != "SEAT_TAKEN" {
		t.Fatalf("got %d %v, want 409 SEAT_TAKEN", w.Code, body["code"])
	}
	details, _ := body["details"].(map[string]any)
	seats, _ := details["seat_ids"].([]any)
	if len(seats) != 1 || seats[0] != seatB.String() {
		t.Errorf("details.seat_ids = %v, want [%s]", details["seat_ids"], seatB)
	}
}

func TestHealthz(t *testing.T) {
	w := httptest.NewRecorder()
	newTestRouter(&fakeHolds{}, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
}

// ---------- DELETE /holds/{id} ----------

func doRelease(t *testing.T, f *fakeHolds, user, id string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodDelete, "/api/v1/holds/"+id, nil)
	if user != "" {
		r.Header.Set("X-User-ID", user)
	}
	w := httptest.NewRecorder()
	newTestRouter(f, nil).ServeHTTP(w, r)
	return w, decode(t, w)
}

func TestReleaseHold_Success(t *testing.T) {
	f := &fakeHolds{}

	w, _ := doRelease(t, f, userID.String(), holdID.String())

	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("got %d %q, want 204 with no body", w.Code, w.Body.String())
	}
	if f.releaseUser != userID || f.releaseHold != holdID {
		t.Errorf("service got user %s hold %s, want %s %s", f.releaseUser, f.releaseHold, userID, holdID)
	}
}

func TestReleaseHold_Errors(t *testing.T) {
	tests := []struct {
		name       string
		user, id   string
		serviceErr error
		wantStatus int
		wantCode   string
	}{
		{name: "missing user", id: holdID.String(), wantStatus: 401, wantCode: "UNAUTHORIZED"},
		{name: "id not a uuid", user: userID.String(), id: "abc", wantStatus: 404, wantCode: "HOLD_NOT_FOUND"},
		{name: "not found", user: userID.String(), id: holdID.String(), serviceErr: hold.ErrHoldNotFound, wantStatus: 404, wantCode: "HOLD_NOT_FOUND"},
		{name: "already used", user: userID.String(), id: holdID.String(), serviceErr: hold.ErrHoldAlreadyUsed, wantStatus: 409, wantCode: "HOLD_ALREADY_USED"},
		{name: "internal", user: userID.String(), id: holdID.String(), serviceErr: errors.New("db down"), wantStatus: 500, wantCode: "INTERNAL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeHolds{releaseErr: tc.serviceErr}

			w, body := doRelease(t, f, tc.user, tc.id)

			if w.Code != tc.wantStatus || body["code"] != tc.wantCode {
				t.Fatalf("got %d %v, want %d %s", w.Code, body["code"], tc.wantStatus, tc.wantCode)
			}
			if tc.serviceErr == nil && f.releaseCalls != 0 {
				t.Errorf("service called for a request that should fail early")
			}
		})
	}
}
