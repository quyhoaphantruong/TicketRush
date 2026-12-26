// Package gateway is the public entry point: it routes /api/v1/* to the service that owns
// it, checks access tokens, sets X-User-ID, and rate limits (docs/adr/auth.md).
//
// Services behind it trust X-User-ID, so the gateway always deletes the one a client sent
// and sets it only from a verified token.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/auth"
	"github.com/quyhoaphantruong/TicketRush/services/gateway/internal/ratelimit"
)

// MaxBody caps a request body. The biggest real one (POST /bookings) is far smaller.
const MaxBody = 1 << 20

// Upstreams are the base URLs of the services, e.g. http://booking:8080.
type Upstreams struct {
	User, Catalog, Inventory, Booking, Payment *url.URL
}

// Verifier checks a token. *auth.Verifier implements it.
type Verifier interface {
	Verify(ctx context.Context, token string) (uuid.UUID, error)
}

// Limiter counts requests. *ratelimit.Limiter implements it.
type Limiter interface {
	Allow(ctx context.Context, bucket, who string, limit int) ratelimit.Result
}

// Config is everything the router needs.
type Config struct {
	Upstreams Upstreams
	Verifier  Verifier
	// Limiter may be nil: no rate limiting.
	Limiter Limiter
	// PerMinute is the general limit per user (or per IP before login).
	PerMinute int
	// AuthPerMinute is the per-IP limit on POST /auth/login and /auth/register.
	AuthPerMinute int
	// TrustedProxies may set X-Forwarded-For. Empty: the header is ignored.
	TrustedProxies []netip.Prefix
	// DevRoutes exposes booking's /dev/* (fake payments), behind auth.
	DevRoutes bool
	// Transport talks to the services. nil: a default with timeouts.
	Transport http.RoundTripper
	Log       *slog.Logger
}

type ctxKey struct{}

// userFrom returns the verified user, if the request had a valid token.
func userFrom(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(ctxKey{}).(uuid.UUID)
	return id, ok
}

// NewRouter builds the gateway's handler.
func NewRouter(cfg Config) http.Handler {
	if cfg.Transport == nil {
		cfg.Transport = defaultTransport()
	}
	g := &gw{cfg: cfg}

	r := chi.NewRouter()
	r.Use(requestID)
	r.Use(g.accessLog)
	r.Use(middleware.Recoverer)
	r.Use(limitBody)
	r.Use(g.identify)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })

	user := g.proxy("user", cfg.Upstreams.User)
	catalog := g.proxy("catalog", cfg.Upstreams.Catalog)
	inventory := g.proxy("inventory", cfg.Upstreams.Inventory)
	booking := g.proxy("booking", cfg.Upstreams.Booking)
	payment := g.proxy("payment", cfg.Upstreams.Payment)

	r.Route("/api/v1", func(r chi.Router) {
		// Stripe's webhook: no token (Stripe signs it instead) and no rate limit, so a
		// busy sale can't make us drop payment results.
		r.Post("/webhooks/stripe", payment)

		r.Group(func(r chi.Router) {
			r.Use(g.limitAuth)
			r.Post("/auth/login", user)
			r.Post("/auth/register", user)
		})

		// Public reads.
		r.Group(func(r chi.Router) {
			r.Use(g.limit)
			// chi prefers this route to /events/* below: a named segment beats a wildcard.
			r.Get("/events/{id}/availability", inventory)
			r.Get("/events", catalog)
			r.Get("/events/*", catalog)
		})

		// Signed in.
		r.Group(func(r chi.Router) {
			r.Use(g.requireUser)
			r.Use(g.limit)
			r.Get("/me", user)
			r.Handle("/holds", inventory)
			r.Handle("/holds/*", inventory)
			r.Handle("/bookings", booking)
			r.Handle("/bookings/*", booking)
		})
	})

	if cfg.DevRoutes {
		r.Group(func(r chi.Router) {
			r.Use(g.requireUser)
			r.Use(g.limit)
			r.Handle("/dev/*", booking)
		})
	}

	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "No such route", nil)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Method not allowed on this route", nil)
	})
	return r
}

type gw struct {
	cfg Config
}

// identify deletes any client-sent X-User-ID and, when the request has a valid Bearer
// token, sets X-User-ID from it. An invalid token on a public route is ignored (the
// request goes on as anonymous); requireUser refuses it on the others.
func (g *gw) identify(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-User-ID")
		raw, ok := bearer(r)
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		// The services never need the token itself.
		r.Header.Del("Authorization")
		id, err := g.cfg.Verifier.Verify(r.Context(), raw)
		if err != nil {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), tokenErrKey{}, err)))
			return
		}
		r.Header.Set("X-User-ID", id.String())
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
	})
}

type tokenErrKey struct{}

func (g *gw) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := userFrom(r.Context()); ok {
			next.ServeHTTP(w, r)
			return
		}
		if err, _ := r.Context().Value(tokenErrKey{}).(error); errors.Is(err, auth.ErrKeysUnavailable) {
			g.cfg.Log.WarnContext(r.Context(), "cannot verify token: signing keys unavailable", "err", err)
			w.Header().Set("Retry-After", "5")
			writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "Try again shortly", nil)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="ticketrush"`)
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Log in first: missing, invalid or expired token", nil)
	})
}

// limit applies the general limit: per user when signed in, else per client IP.
func (g *gw) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := "ip:" + g.clientIP(r)
		if id, ok := userFrom(r.Context()); ok {
			who = "user:" + id.String()
		}
		if g.allow(w, r, "api", who, g.cfg.PerMinute) {
			next.ServeHTTP(w, r)
		}
	})
}

// limitAuth applies the strict per-IP limit on login and sign-up, to slow password guessing.
func (g *gw) limitAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.allow(w, r, "auth", "ip:"+g.clientIP(r), g.cfg.AuthPerMinute) {
			next.ServeHTTP(w, r)
		}
	})
}

func (g *gw) allow(w http.ResponseWriter, r *http.Request, bucket, who string, limit int) bool {
	if g.cfg.Limiter == nil || limit <= 0 {
		return true
	}
	res := g.cfg.Limiter.Allow(r.Context(), bucket, who, limit)
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(res.Limit))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(res.Remaining))
	if res.Allowed {
		return true
	}
	secs := int((res.RetryAfter + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeError(w, http.StatusTooManyRequests, "RATE_LIMITED", "Too many requests, slow down", map[string]any{"retry_after_seconds": secs})
	return false
}

// proxy returns a reverse proxy to target. The path is passed on unchanged.
func (g *gw) proxy(name string, target *url.URL) http.HandlerFunc {
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.SetXForwarded()
			// SetURL joins paths; the services serve /api/v1/... at their root.
			pr.Out.URL.Path = pr.In.URL.Path
			pr.Out.URL.RawPath = pr.In.URL.RawPath
		},
		Transport: g.cfg.Transport,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			var tooBig *http.MaxBytesError
			switch {
			case errors.As(err, &tooBig):
				writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Request body is too large", nil)
			case errors.Is(err, context.Canceled):
				// The client went away; nobody reads this answer.
				w.WriteHeader(499)
			default:
				g.cfg.Log.WarnContext(r.Context(), "upstream unavailable", "upstream", name, "err", err, "request_id", r.Header.Get("X-Request-ID"))
				w.Header().Set("Retry-After", "2")
				writeError(w, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "The "+name+" service did not answer; try again shortly", nil)
			}
		},
	}
	return rp.ServeHTTP
}

func defaultTransport() http.RoundTripper {
	return &http.Transport{
		Proxy:               nil, // never send service traffic through an HTTP proxy from env
		DialContext:         (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 50,
		IdleConnTimeout:     90 * time.Second,
		// POST /bookings waits on inventory and payment (each with retries), so allow more
		// than a quick read needs.
		ResponseHeaderTimeout: 30 * time.Second,
	}
}

// requestID passes on the client's X-Request-ID, or makes one, and echoes it back.
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" || len(id) > 128 || strings.ContainsFunc(id, func(c rune) bool { return c < 0x21 || c > 0x7e }) {
			id = uuid.NewString()
		}
		r.Header.Set("X-Request-ID", id)
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r)
	})
}

// limitBody refuses a body that says it is too big, and cuts off one that turns out to be.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxBody {
			writeError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "Request body is too large", nil)
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
		}
		next.ServeHTTP(w, r)
	})
}

// accessLog writes one JSON line per request.
func (g *gw) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)

		route := ""
		if rc := chi.RouteContext(r.Context()); rc != nil {
			route = rc.RoutePattern()
		}
		attrs := []any{
			"method", r.Method,
			"path", r.URL.Path,
			"route", route,
			"status", ww.Status(),
			"duration_ms", float64(time.Since(start).Microseconds()) / 1000,
			"bytes", ww.BytesWritten(),
			"request_id", r.Header.Get("X-Request-ID"),
			"client_ip", g.clientIP(r),
		}
		// X-User-ID is set by identify only from a verified token.
		if uid := r.Header.Get("X-User-ID"); uid != "" {
			attrs = append(attrs, "user_id", uid)
		}
		level := slog.LevelInfo
		if ww.Status() >= 500 {
			level = slog.LevelWarn
		}
		if r.URL.Path == "/healthz" {
			level = slog.LevelDebug // probes every few seconds would drown the log
		}
		g.cfg.Log.Log(r.Context(), level, "request", attrs...)
	})
}

func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return "", false
	}
	t := strings.TrimSpace(h[7:])
	return t, t != ""
}

// clientIP is the TCP peer, unless that peer is a trusted proxy (the Ingress). Then it is
// the last X-Forwarded-For address that isn't a trusted proxy itself. Reading from the right
// matters: proxies append, so anything further left may have been written by the client.
func (g *gw) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	if !g.trusted(host) {
		return host
	}
	client := host
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break // empty or garbage: keep the last address a trusted proxy vouched for
		}
		client = addr.Unmap().String()
		if !g.trusted(client) {
			break
		}
	}
	return client
}

func (g *gw) trusted(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	for _, p := range g.cfg.TrustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func writeError(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	if details == nil {
		details = map[string]any{}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorBody{Code: code, Message: message, Details: details})
}
