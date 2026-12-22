package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/auth"
	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/ratelimit"
)

// seen is what an upstream received.
type seen struct {
	Service, Method, Path, Query, UserID, Auth, RequestID, Forwarded string
	Body                                                             string
}

func upstream(t *testing.T, name string) *url.URL {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.NewEncoder(w).Encode(seen{
			Service: name, Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			UserID: r.Header.Get("X-User-ID"), Auth: r.Header.Get("Authorization"),
			RequestID: r.Header.Get("X-Request-ID"), Forwarded: r.Header.Get("X-Forwarded-For"),
			Body: string(body),
		})
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	return u
}

// fakeVerifier accepts "good-<uuid>"; "keys-down" means the JWKS can't be fetched.
type fakeVerifier struct{}

func (fakeVerifier) Verify(_ context.Context, tok string) (uuid.UUID, error) {
	if tok == "keys-down" {
		return uuid.Nil, auth.ErrKeysUnavailable
	}
	if id, ok := strings.CutPrefix(tok, "good-"); ok {
		return uuid.Parse(id)
	}
	return uuid.Nil, auth.ErrInvalidToken
}

type env struct {
	h    http.Handler
	mr   *miniredis.Miniredis
	logs *bytes.Buffer
}

func newEnv(t *testing.T, mutate func(*Config)) *env {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { rdb.Close() })
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	cfg := Config{
		Upstreams: Upstreams{
			User: upstream(t, "user"), Catalog: upstream(t, "catalog"), Inventory: upstream(t, "inventory"),
			Booking: upstream(t, "booking"), Payment: upstream(t, "payment"),
		},
		Verifier:      fakeVerifier{},
		Limiter:       ratelimit.New(rdb, log),
		PerMinute:     100,
		AuthPerMinute: 10,
		Log:           log,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	return &env{h: NewRouter(cfg), mr: mr, logs: &logs}
}

type resp struct {
	code int
	hdr  http.Header
	seen seen
	err  map[string]any
}

func (e *env) do(t *testing.T, method, path, body string, hdr map[string]string) resp {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.7:5555"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := resp{code: rec.Code, hdr: rec.Header()}
	raw := rec.Body.Bytes()
	_ = json.Unmarshal(raw, &out.seen)
	_ = json.Unmarshal(raw, &out.err)
	return out
}

func TestRouting(t *testing.T) {
	e := newEnv(t, nil)
	user := uuid.New()
	tok := map[string]string{"Authorization": "Bearer good-" + user.String()}
	ev := uuid.NewString()

	cases := []struct {
		method, path string
		hdr          map[string]string
		service      string
	}{
		{"POST", "/api/v1/auth/register", nil, "user"},
		{"POST", "/api/v1/auth/login", nil, "user"},
		{"GET", "/api/v1/me", tok, "user"},
		{"GET", "/api/v1/events", nil, "catalog"},
		{"GET", "/api/v1/events/" + ev, nil, "catalog"},
		{"GET", "/api/v1/events/" + ev + "/seats", nil, "catalog"},
		{"GET", "/api/v1/events/" + ev + "/availability", nil, "inventory"},
		{"POST", "/api/v1/holds", tok, "inventory"},
		{"DELETE", "/api/v1/holds/" + ev, tok, "inventory"},
		{"POST", "/api/v1/bookings", tok, "booking"},
		{"GET", "/api/v1/bookings", tok, "booking"},
		{"POST", "/api/v1/bookings/" + ev + "/cancel", tok, "booking"},
		{"POST", "/api/v1/webhooks/stripe", nil, "payment"},
	}
	for _, c := range cases {
		r := e.do(t, c.method, c.path+"?limit=5", `{"a":1}`, c.hdr)
		if r.code != 200 || r.seen.Service != c.service {
			t.Errorf("%s %s: %d to %q, want 200 from %s (%v)", c.method, c.path, r.code, r.seen.Service, c.service, r.err)
			continue
		}
		if r.seen.Path != c.path || r.seen.Query != "limit=5" || r.seen.Method != c.method || r.seen.Body != `{"a":1}` {
			t.Errorf("%s %s: upstream got %+v", c.method, c.path, r.seen)
		}
	}

	for _, p := range []string{"/api/v1/nope", "/admin", "/dev/bookings/x/pay", "/.well-known/jwks.json"} {
		if r := e.do(t, "POST", p, "", tok); r.code != 404 || r.err["code"] != "NOT_FOUND" {
			t.Errorf("%s: %d %v, want 404 NOT_FOUND", p, r.code, r.err)
		}
	}
}

func TestDevRoutesOnlyWhenEnabled(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.DevRoutes = true })
	tok := map[string]string{"Authorization": "Bearer good-" + uuid.NewString()}
	if r := e.do(t, "POST", "/dev/bookings/x/pay", "", tok); r.code != 200 || r.seen.Service != "booking" {
		t.Fatalf("dev route: %d %+v", r.code, r.seen)
	}
	if r := e.do(t, "POST", "/dev/bookings/x/pay", "", nil); r.code != 401 {
		t.Fatalf("dev route without token: %d, want 401", r.code)
	}
}

func TestIdentity(t *testing.T) {
	e := newEnv(t, nil)
	user := uuid.New()
	spoofed := uuid.NewString()

	// The token's user wins over a client-sent header, and the token itself stays here.
	r := e.do(t, "GET", "/api/v1/bookings", "", map[string]string{"Authorization": "Bearer good-" + user.String(), "X-User-ID": spoofed})
	if r.code != 200 || r.seen.UserID != user.String() || r.seen.Auth != "" {
		t.Fatalf("with token: %d, upstream saw user %q auth %q", r.code, r.seen.UserID, r.seen.Auth)
	}

	// Spoofing without a token: refused on a protected route ...
	r = e.do(t, "POST", "/api/v1/holds", "{}", map[string]string{"X-User-ID": spoofed})
	if r.code != 401 || r.err["code"] != "UNAUTHORIZED" || r.hdr.Get("WWW-Authenticate") == "" {
		t.Fatalf("spoofed X-User-ID on /holds: %d %v", r.code, r.err)
	}
	// ... and stripped on a public one.
	r = e.do(t, "GET", "/api/v1/events", "", map[string]string{"X-User-ID": spoofed})
	if r.code != 200 || r.seen.UserID != "" {
		t.Fatalf("spoofed X-User-ID on /events reached catalog as %q", r.seen.UserID)
	}

	// A bad or expired token: 401 on protected routes, anonymous on public ones (so an
	// old token in the browser doesn't break browsing).
	bad := map[string]string{"Authorization": "Bearer expired"}
	if r := e.do(t, "GET", "/api/v1/me", "", bad); r.code != 401 {
		t.Fatalf("bad token on /me: %d", r.code)
	}
	if r := e.do(t, "GET", "/api/v1/events", "", bad); r.code != 200 || r.seen.UserID != "" {
		t.Fatalf("bad token on /events: %d user %q", r.code, r.seen.UserID)
	}
	if r := e.do(t, "GET", "/api/v1/me", "", map[string]string{"Authorization": "Basic Zm9vOmJhcg=="}); r.code != 401 {
		t.Fatalf("Basic auth on /me: %d", r.code)
	}

	// Keys can't be fetched: our problem, not the client's.
	r = e.do(t, "GET", "/api/v1/me", "", map[string]string{"Authorization": "Bearer keys-down"})
	if r.code != 503 || r.hdr.Get("Retry-After") == "" {
		t.Fatalf("keys down: %d %v", r.code, r.hdr)
	}
}

func TestRequestID(t *testing.T) {
	e := newEnv(t, nil)
	r := e.do(t, "GET", "/api/v1/events", "", map[string]string{"X-Request-ID": "abc-123"})
	if r.seen.RequestID != "abc-123" || r.hdr.Get("X-Request-ID") != "abc-123" {
		t.Fatalf("kept id: upstream %q, response %q", r.seen.RequestID, r.hdr.Get("X-Request-ID"))
	}
	r = e.do(t, "GET", "/api/v1/events", "", nil)
	if _, err := uuid.Parse(r.seen.RequestID); err != nil || r.hdr.Get("X-Request-ID") != r.seen.RequestID {
		t.Fatalf("new id: upstream %q, response %q", r.seen.RequestID, r.hdr.Get("X-Request-ID"))
	}
	if r.seen.Forwarded != "203.0.113.7" {
		t.Fatalf("X-Forwarded-For = %q", r.seen.Forwarded)
	}
}

func TestRateLimits(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.PerMinute = 3 })

	// Login: 10 per IP per minute, then 429 with Retry-After.
	for i := 1; i <= 10; i++ {
		if r := e.do(t, "POST", "/api/v1/auth/login", "{}", nil); r.code != 200 {
			t.Fatalf("login %d: %d", i, r.code)
		}
	}
	r := e.do(t, "POST", "/api/v1/auth/login", "{}", nil)
	if r.code != 429 || r.err["code"] != "RATE_LIMITED" || r.hdr.Get("Retry-After") == "" || r.hdr.Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("11th login: %d %v %v", r.code, r.err, r.hdr)
	}
	// Register shares the bucket.
	if r := e.do(t, "POST", "/api/v1/auth/register", "{}", nil); r.code != 429 {
		t.Fatalf("register after 11 logins: %d, want 429", r.code)
	}

	// The general limit is per user, not per IP: two users behind one IP each get 3.
	a := map[string]string{"Authorization": "Bearer good-" + uuid.NewString()}
	b := map[string]string{"Authorization": "Bearer good-" + uuid.NewString()}
	for range 3 {
		if r := e.do(t, "GET", "/api/v1/bookings", "", a); r.code != 200 {
			t.Fatalf("user a: %d", r.code)
		}
	}
	if r := e.do(t, "GET", "/api/v1/bookings", "", a); r.code != 429 {
		t.Fatalf("user a 4th: %d, want 429", r.code)
	}
	if r := e.do(t, "GET", "/api/v1/bookings", "", b); r.code != 200 {
		t.Fatalf("user b: %d, want 200", r.code)
	}

	// Stripe's webhook is never limited.
	for range 5 {
		if r := e.do(t, "POST", "/api/v1/webhooks/stripe", "{}", nil); r.code != 200 {
			t.Fatalf("webhook: %d", r.code)
		}
	}

	// Redis down: everything passes.
	e.mr.Close()
	if r := e.do(t, "GET", "/api/v1/bookings", "", a); r.code != 200 {
		t.Fatalf("redis down: %d, want 200 (fail open)", r.code)
	}
}

func TestUpstreamDown(t *testing.T) {
	dead, _ := url.Parse("http://127.0.0.1:1") // nothing listens on port 1
	e := newEnv(t, func(c *Config) { c.Upstreams.Catalog = dead })
	r := e.do(t, "GET", "/api/v1/events", "", nil)
	if r.code != 503 || r.err["code"] != "SERVICE_UNAVAILABLE" || r.hdr.Get("Retry-After") == "" {
		t.Fatalf("catalog down: %d %v", r.code, r.err)
	}
	if !strings.Contains(e.logs.String(), `"upstream":"catalog"`) {
		t.Fatalf("the failure was not logged: %s", e.logs.String())
	}
}

func TestBodyLimit(t *testing.T) {
	e := newEnv(t, nil)
	tok := map[string]string{"Authorization": "Bearer good-" + uuid.NewString()}
	big := strings.Repeat("x", MaxBody+1)
	if r := e.do(t, "POST", "/api/v1/bookings", big, tok); r.code != 413 {
		t.Fatalf("big body: %d, want 413", r.code)
	}

	// Without Content-Length (chunked), the limit still holds while streaming.
	req := httptest.NewRequest("POST", "/api/v1/bookings", io.NopCloser(strings.NewReader(big)))
	req.ContentLength = -1
	req.Header.Set("Authorization", tok["Authorization"])
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	if rec.Code != 413 {
		t.Fatalf("big chunked body: %d, want 413", rec.Code)
	}
}

func TestAccessLog(t *testing.T) {
	e := newEnv(t, nil)
	user := uuid.New()
	e.do(t, "GET", "/api/v1/events/"+uuid.NewString()+"/availability", "", map[string]string{"Authorization": "Bearer good-" + user.String()})
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(e.logs.String()), "\n") {
		if strings.Contains(l, `"msg":"request"`) {
			_ = json.Unmarshal([]byte(l), &line)
		}
	}
	if line["route"] != "/api/v1/events/{id}/availability" || line["status"] != float64(200) || line["user_id"] != user.String() {
		t.Fatalf("access log = %v", line)
	}
	if _, ok := line["duration_ms"].(float64); !ok {
		t.Fatalf("duration_ms missing: %v", line)
	}
}
