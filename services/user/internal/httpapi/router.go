// Package httpapi is the user service's public HTTP layer (docs/03-api-design.md, User).
//
// Clients reach it through the gateway. /api/v1/me trusts X-User-ID, which the gateway
// sets from a verified token (docs/adr/auth.md). The JWKS is for the gateway only.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/account"
	"github.com/quyhoaphantruong/TicketRush/services/user/internal/token"
)

// maxBodyBytes caps a request body. Register is the biggest: three short strings.
const maxBodyBytes = 16 << 10

// Accounts is what the handlers need. *account.Service implements it.
type Accounts interface {
	Register(ctx context.Context, username, email, password string) (uuid.UUID, error)
	Login(ctx context.Context, email, password string) (string, int, error)
	Get(ctx context.Context, id uuid.UUID) (account.User, error)
}

// NewRouter wires the routes.
func NewRouter(accounts Accounts, jwks token.JWKS, db Pinger, log *slog.Logger) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	r.Get("/readyz", readyz(db, log))

	// The public key changes only when the key file does, so let the gateway cache it.
	jwksBody, _ := json.Marshal(jwks)
	r.Get("/.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, max-age=300")
		_, _ = w.Write(jwksBody)
	})

	h := &handler{accounts: accounts, log: log}
	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/auth/register", h.register)
		r.Post("/auth/login", h.login)
		r.Get("/me", h.me)
	})
	return r
}

type handler struct {
	accounts Accounts
	log      *slog.Logger
}

type registerRequest struct {
	Username string `json:"username"`
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (h *handler) register(w http.ResponseWriter, r *http.Request) {
	var req registerRequest
	if !decode(w, r, &req) {
		return
	}
	id, err := h.accounts.Register(r.Context(), req.Username, req.Email, req.Password)
	switch {
	case errors.Is(err, account.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, "INVALID_INPUT", inputMessage(err))
	case errors.Is(err, account.ErrEmailTaken):
		writeError(w, http.StatusConflict, "EMAIL_TAKEN", "This email is already registered")
	case errors.Is(err, account.ErrUsernameTaken):
		writeError(w, http.StatusConflict, "USERNAME_TAKEN", "This username is already taken")
	case err != nil:
		h.internal(w, r, "register", err)
	default:
		writeJSON(w, http.StatusCreated, map[string]string{"user_id": id.String()})
	}
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	var req loginRequest
	if !decode(w, r, &req) {
		return
	}
	tok, expiresIn, err := h.accounts.Login(r.Context(), req.Email, req.Password)
	switch {
	case errors.Is(err, account.ErrInvalidCredentials):
		writeError(w, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Wrong email or password")
	case err != nil:
		h.internal(w, r, "login", err)
	default:
		w.Header().Set("Cache-Control", "no-store") // never cache a token
		writeJSON(w, http.StatusOK, map[string]any{"access_token": tok, "token_type": "Bearer", "expires_in": expiresIn})
	}
}

func (h *handler) me(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.Header.Get("X-User-ID"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Missing or invalid user")
		return
	}
	u, err := h.accounts.Get(r.Context(), id)
	switch {
	case errors.Is(err, account.ErrNotFound):
		// A valid token for a deleted user (there is no delete yet, but tokens outlive it).
		writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "Missing or invalid user")
	case err != nil:
		h.internal(w, r, "me", err)
	default:
		writeJSON(w, http.StatusOK, map[string]string{"user_id": u.ID.String(), "username": u.Username, "email": u.Email})
	}
}

func (h *handler) internal(w http.ResponseWriter, r *http.Request, op string, err error) {
	h.log.ErrorContext(r.Context(), "request failed", "op", op, "err", err, "request_id", middleware.GetReqID(r.Context()))
	writeError(w, http.StatusInternalServerError, "INTERNAL", "Something went wrong")
}

// decode reads a JSON body. On failure it has already written 400.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "BAD_REQUEST", "Body must be a JSON object with the documented fields")
		return false
	}
	return true
}

// inputMessage turns "invalid input: password must be ..." into "Password must be ...".
func inputMessage(err error) string {
	msg := strings.TrimPrefix(err.Error(), account.ErrInvalidInput.Error()+": ")
	if msg == "" {
		return "Invalid input"
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}

type errorBody struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Code: code, Message: message, Details: map[string]any{}})
}
