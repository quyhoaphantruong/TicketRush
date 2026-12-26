package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/booking"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/fakepayment"
	"github.com/quyhoaphantruong/TicketRush/services/booking/internal/httpapi"
)

// fakeBookings answers with canned values and records what it was asked.
type fakeBookings struct {
	err       error
	booking   booking.Booking
	secret    string
	page      booking.Page
	gotCreate booking.CreateInput
	gotList   booking.ListInput
	gotUser   uuid.UUID
	gotID     uuid.UUID
	paid      int
}

func (f *fakeBookings) Create(_ context.Context, in booking.CreateInput) (booking.Created, error) {
	f.gotCreate = in
	return booking.Created{Booking: f.booking, ClientSecret: f.secret}, f.err
}

func (f *fakeBookings) Get(_ context.Context, user, id uuid.UUID) (booking.Booking, error) {
	f.gotUser, f.gotID = user, id
	return f.booking, f.err
}

func (f *fakeBookings) List(_ context.Context, in booking.ListInput) (booking.Page, error) {
	f.gotList = in
	return f.page, f.err
}

func (f *fakeBookings) Cancel(_ context.Context, user, id uuid.UUID) (booking.Booking, error) {
	f.gotUser, f.gotID = user, id
	return f.booking, f.err
}

func (f *fakeBookings) PaymentSucceeded(_ context.Context, id uuid.UUID) (booking.Booking, error) {
	f.paid++
	b := f.booking
	b.Status = booking.StatusConfirmed
	return b, nil
}

var (
	user      = uuid.New()
	expiresAt = time.Date(2026, 12, 20, 13, 10, 0, 0, time.UTC)
	sample    = booking.Booking{
		ID: uuid.New(), UserID: user, EventID: uuid.New(), HoldID: uuid.New(),
		Status: booking.StatusPendingPayment, TotalCents: 10000, Currency: "USD",
		ExpiresAt: expiresAt, CreatedAt: expiresAt.Add(-10 * time.Minute),
		Items: []booking.Item{{SeatID: uuid.New(), PriceCents: 5000}, {SeatID: uuid.New(), PriceCents: 5000}},
	}
)

type request struct {
	method, path, body string
	user               string // "" = no X-User-ID
	key                string // Idempotency-Key
}

func do(t *testing.T, h http.Handler, r request) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
	if r.user != "" {
		req.Header.Set("X-User-ID", r.user)
	}
	if r.key != "" {
		req.Header.Set("Idempotency-Key", r.key)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var body map[string]any
	if rec.Header().Get("Content-Type") == "application/json" {
		b, _ := io.ReadAll(rec.Body)
		if err := json.Unmarshal(b, &body); err != nil {
			t.Fatalf("body is not JSON: %s", b)
		}
	}
	return rec, body
}

func wantError(t *testing.T, rec *httptest.ResponseRecorder, body map[string]any, status int, code string) {
	t.Helper()
	if rec.Code != status || body["code"] != code {
		t.Fatalf("got %d %v, want %d %s", rec.Code, body, status, code)
	}
	if _, ok := body["details"].(map[string]any); !ok {
		t.Fatalf("error has no details object: %v", body)
	}
}

func router(f *fakeBookings) http.Handler {
	return httpapi.NewRouter(f, nil, nil, slog.New(slog.DiscardHandler))
}

func TestCreate(t *testing.T) {
	f := &fakeBookings{booking: sample, secret: "fake_secret_x"}
	key := uuid.NewString()
	rec, body := do(t, router(f), request{
		method: "POST", path: "/api/v1/bookings", user: user.String(), key: key,
		body: fmt.Sprintf(`{"hold_id":%q}`, sample.HoldID),
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d %v", rec.Code, body)
	}
	want := map[string]any{
		"booking_id": sample.ID.String(), "status": "PENDING_PAYMENT", "total_cents": 10000.0,
		"currency": "USD", "expires_at": "2026-12-20T13:10:00Z", "client_secret": "fake_secret_x",
	}
	for k, v := range want {
		if body[k] != v {
			t.Fatalf("%s = %v, want %v (body %v)", k, body[k], v, body)
		}
	}
	if f.gotCreate != (booking.CreateInput{UserID: user, HoldID: sample.HoldID, IdempotencyKey: key}) {
		t.Fatalf("service got %+v", f.gotCreate)
	}
}

func TestCreateErrors(t *testing.T) {
	good := fmt.Sprintf(`{"hold_id":%q}`, uuid.New())
	cases := []struct {
		name        string
		req         request
		err         error
		status      int
		code        string
		retryHeader bool
	}{
		{"no user", request{body: good, key: uuid.NewString()}, nil, 401, "UNAUTHORIZED", false},
		{"no key", request{body: good, user: user.String()}, nil, 400, "MISSING_IDEMPOTENCY_KEY", false},
		{"key not a uuid", request{body: good, user: user.String(), key: "abc"}, nil, 400, "MISSING_IDEMPOTENCY_KEY", false},
		{"bad json", request{body: `{`, user: user.String(), key: uuid.NewString()}, nil, 400, "BAD_REQUEST", false},
		{"no hold_id", request{body: `{}`, user: user.String(), key: uuid.NewString()}, nil, 400, "BAD_REQUEST", false},
		{"client sends a price", request{body: fmt.Sprintf(`{"hold_id":%q,"total_cents":1}`, uuid.New()), user: user.String(), key: uuid.NewString()}, nil, 400, "BAD_REQUEST", false},
		{"hold not found", request{body: good, user: user.String(), key: uuid.NewString()}, booking.ErrHoldNotFound, 404, "HOLD_NOT_FOUND", false},
		{"hold expired", request{body: good, user: user.String(), key: uuid.NewString()}, booking.ErrHoldExpired, 409, "HOLD_EXPIRED", false},
		{"hold used", request{body: good, user: user.String(), key: uuid.NewString()}, booking.ErrHoldAlreadyUsed, 409, "HOLD_ALREADY_USED", false},
		{"key reused", request{body: good, user: user.String(), key: uuid.NewString()}, booking.ErrIdempotencyKeyReused, 422, "IDEMPOTENCY_KEY_REUSED", false},
		{"dependency down", request{body: good, user: user.String(), key: uuid.NewString()}, fmt.Errorf("x: %w", booking.ErrUnavailable), 503, "SERVICE_UNAVAILABLE", true},
		{"other failure", request{body: good, user: user.String(), key: uuid.NewString()}, fmt.Errorf("db exploded"), 500, "INTERNAL", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.method, tc.req.path = "POST", "/api/v1/bookings"
			rec, body := do(t, router(&fakeBookings{err: tc.err}), tc.req)
			wantError(t, rec, body, tc.status, tc.code)
			if tc.retryHeader != (rec.Header().Get("Retry-After") != "") {
				t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
			}
		})
	}
}

func TestGet(t *testing.T) {
	f := &fakeBookings{booking: sample}
	rec, body := do(t, router(f), request{method: "GET", path: "/api/v1/bookings/" + sample.ID.String(), user: user.String()})
	if rec.Code != 200 {
		t.Fatalf("status %d %v", rec.Code, body)
	}
	if body["booking_id"] != sample.ID.String() || body["event_id"] != sample.EventID.String() ||
		body["status"] != "PENDING_PAYMENT" || body["total_cents"] != 10000.0 || body["currency"] != "USD" {
		t.Fatalf("body = %v", body)
	}
	items := body["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["seat_id"] != sample.Items[0].SeatID.String() {
		t.Fatalf("items = %v", items)
	}
	if f.gotUser != user || f.gotID != sample.ID {
		t.Fatal("service got the wrong user or id")
	}

	for name, tc := range map[string]struct {
		path, user string
		err        error
		status     int
		code       string
	}{
		"no user":       {"/api/v1/bookings/" + sample.ID.String(), "", nil, 401, "UNAUTHORIZED"},
		"bad id":        {"/api/v1/bookings/nope", user.String(), nil, 404, "BOOKING_NOT_FOUND"},
		"not found":     {"/api/v1/bookings/" + sample.ID.String(), user.String(), booking.ErrBookingNotFound, 404, "BOOKING_NOT_FOUND"},
		"other failure": {"/api/v1/bookings/" + sample.ID.String(), user.String(), fmt.Errorf("x"), 500, "INTERNAL"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, body := do(t, router(&fakeBookings{err: tc.err}), request{method: "GET", path: tc.path, user: tc.user})
			wantError(t, rec, body, tc.status, tc.code)
		})
	}
}

func TestList(t *testing.T) {
	event := uuid.New()
	f := &fakeBookings{page: booking.Page{Items: []booking.Booking{sample}, NextCursor: "abc"}}
	rec, body := do(t, router(f), request{
		method: "GET", path: "/api/v1/bookings?limit=5&cursor=xyz&event_id=" + event.String(), user: user.String(),
	})
	if rec.Code != 200 || body["next_cursor"] != "abc" || len(body["items"].([]any)) != 1 {
		t.Fatalf("got %d %v", rec.Code, body)
	}
	if f.gotList != (booking.ListInput{UserID: user, EventID: event, Limit: 5, Cursor: "xyz"}) {
		t.Fatalf("service got %+v", f.gotList)
	}

	// Last page: next_cursor is null, items is [] not null; default limit.
	f = &fakeBookings{}
	rec, body = do(t, router(f), request{method: "GET", path: "/api/v1/bookings", user: user.String()})
	if rec.Code != 200 || body["next_cursor"] != nil || body["items"] == nil {
		t.Fatalf("got %d %v", rec.Code, body)
	}
	if f.gotList.Limit != booking.DefaultPageSize || f.gotList.EventID != uuid.Nil {
		t.Fatalf("service got %+v", f.gotList)
	}

	for name, tc := range map[string]struct {
		query, user string
		err         error
		status      int
		code        string
	}{
		"no user":      {"", "", nil, 401, "UNAUTHORIZED"},
		"limit 0":      {"?limit=0", user.String(), nil, 400, "BAD_REQUEST"},
		"limit 101":    {"?limit=101", user.String(), nil, 400, "BAD_REQUEST"},
		"bad event_id": {"?event_id=x", user.String(), nil, 400, "BAD_REQUEST"},
		"bad cursor":   {"?cursor=x", user.String(), booking.ErrInvalidCursor, 400, "INVALID_CURSOR"},
		"failure":      {"", user.String(), fmt.Errorf("x"), 500, "INTERNAL"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, body := do(t, router(&fakeBookings{err: tc.err}), request{method: "GET", path: "/api/v1/bookings" + tc.query, user: tc.user})
			wantError(t, rec, body, tc.status, tc.code)
		})
	}
}

func TestCancel(t *testing.T) {
	cancelled := sample
	cancelled.Status = booking.StatusCancelled
	f := &fakeBookings{booking: cancelled}
	path := "/api/v1/bookings/" + sample.ID.String() + "/cancel"
	for range 2 { // twice: same answer
		rec, body := do(t, router(f), request{method: "POST", path: path, user: user.String()})
		if rec.Code != http.StatusAccepted || body["booking_id"] != sample.ID.String() || body["status"] != "CANCELLED" || len(body) != 2 {
			t.Fatalf("got %d %v", rec.Code, body)
		}
	}

	for name, tc := range map[string]struct {
		path, user string
		err        error
		status     int
		code       string
	}{
		"no user":         {path, "", nil, 401, "UNAUTHORIZED"},
		"bad id":          {"/api/v1/bookings/x/cancel", user.String(), nil, 404, "BOOKING_NOT_FOUND"},
		"not found":       {path, user.String(), booking.ErrBookingNotFound, 404, "BOOKING_NOT_FOUND"},
		"expired":         {path, user.String(), booking.ErrNotCancellable, 409, "NOT_CANCELLABLE"},
		"dependency down": {path, user.String(), booking.ErrUnavailable, 503, "SERVICE_UNAVAILABLE"},
		"failure":         {path, user.String(), fmt.Errorf("x"), 500, "INTERNAL"},
	} {
		t.Run(name, func(t *testing.T) {
			rec, body := do(t, router(&fakeBookings{err: tc.err}), request{method: "POST", path: tc.path, user: tc.user})
			wantError(t, rec, body, tc.status, tc.code)
		})
	}
}

func TestDevPay(t *testing.T) {
	path := "/dev/bookings/" + sample.ID.String() + "/pay"

	// Not registered unless the fake payer is passed (DEV_FAKE_PAYMENTS=true).
	rec, _ := do(t, router(&fakeBookings{booking: sample}), request{method: "POST", path: path, user: user.String()})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("dev route without DEV_FAKE_PAYMENTS: %d, want 404", rec.Code)
	}

	payments := fakepayment.New()
	_, _ = payments.CreatePayment(context.Background(), sample.ID, 10000, "USD")
	f := &fakeBookings{booking: sample}
	h := httpapi.NewRouter(f, payments, nil, slog.New(slog.DiscardHandler))
	rec, body := do(t, h, request{method: "POST", path: path, user: user.String()})
	if rec.Code != 200 || body["status"] != "CONFIRMED" || f.paid != 1 {
		t.Fatalf("got %d %v, paid %d", rec.Code, body, f.paid)
	}
	if p, _ := payments.Get(sample.ID); p.Status != fakepayment.StatusSucceeded {
		t.Fatalf("payment = %s", p.Status)
	}

	// A cancelled payment can't be paid.
	other := uuid.New()
	_, _ = payments.CancelPayment(context.Background(), other)
	rec, body = do(t, h, request{method: "POST", path: "/dev/bookings/" + other.String() + "/pay", user: user.String()})
	wantError(t, rec, body, 409, "PAYMENT_NOT_PAYABLE")

	// Other user's booking.
	h = httpapi.NewRouter(&fakeBookings{err: booking.ErrBookingNotFound}, payments, nil, slog.New(slog.DiscardHandler))
	rec, body = do(t, h, request{method: "POST", path: path, user: uuid.NewString()})
	wantError(t, rec, body, 404, "BOOKING_NOT_FOUND")
	rec, body = do(t, h, request{method: "POST", path: path})
	wantError(t, rec, body, 401, "UNAUTHORIZED")
}

func TestHealthz(t *testing.T) {
	rec, _ := do(t, router(&fakeBookings{}), request{method: "GET", path: "/healthz"})
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
}
