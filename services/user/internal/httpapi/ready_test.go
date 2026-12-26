package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/token"
)

type fakeDB struct{ err error }

func (f fakeDB) Ping(context.Context) error { return f.err }

func TestReadyz(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name  string
		db    fakeDB
		ready int
	}{
		{"database up", fakeDB{}, http.StatusOK},
		{"database down", fakeDB{errors.New("connection refused")}, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := NewRouter(nil, token.JWKS{}, tc.db, log)
			// Liveness must not depend on the database, or an outage restarts every pod.
			for path, want := range map[string]int{"/readyz": tc.ready, "/healthz": http.StatusOK} {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
				if w.Code != want {
					t.Errorf("GET %s = %d, want %d", path, w.Code, want)
				}
			}
		})
	}
}
