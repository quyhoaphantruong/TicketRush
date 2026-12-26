package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// Pinger checks the database. *pgxpool.Pool implements it.
type Pinger interface {
	Ping(ctx context.Context) error
}

// readyz answers 200 while the database is reachable, else 503. Kubernetes then stops
// sending traffic here until it recovers. /healthz stays database-free on purpose: failing
// that one restarts the pod, which fixes nothing when the database is what is down.
func readyz(db Pinger, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			log.WarnContext(r.Context(), "not ready: database unreachable", "err", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}
