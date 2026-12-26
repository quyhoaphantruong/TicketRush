package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/quyhoaphantruong/TicketRush/services/user/internal/account"
	"github.com/quyhoaphantruong/TicketRush/services/user/internal/token"
)

type fakeAccounts struct {
	registerErr error
	loginErr    error
	user        account.User
	getErr      error
	gotID       uuid.UUID
}

func (f *fakeAccounts) Register(_ context.Context, _, _, _ string) (uuid.UUID, error) {
	if f.registerErr != nil {
		return uuid.Nil, f.registerErr
	}
	return f.user.ID, nil
}

func (f *fakeAccounts) Login(_ context.Context, _, _ string) (string, int, error) {
	if f.loginErr != nil {
		return "", 0, f.loginErr
	}
	return "tok", 3600, nil
}

func (f *fakeAccounts) Get(_ context.Context, id uuid.UUID) (account.User, error) {
	f.gotID = id
	return f.user, f.getErr
}

func serve(t *testing.T, f *fakeAccounts, method, path, body string, header map[string]string) (int, map[string]any, http.Header) {
	t.Helper()
	jwks := token.JWKS{Keys: []token.JWK{{Kty: "OKP", Crv: "Ed25519", X: "x", Kid: "k1", Alg: "EdDSA", Use: "sig"}}}
	h := NewRouter(f, jwks, fakeDB{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}

func TestRegister(t *testing.T) {
	id := uuid.New()
	cases := []struct {
		name     string
		err      error
		body     string
		wantCode int
		wantErr  string
	}{
		{"ok", nil, `{"username":"hoa","email":"h@x.io","password":"password1"}`, 201, ""},
		{"email taken", account.ErrEmailTaken, `{"username":"hoa","email":"h@x.io","password":"p"}`, 409, "EMAIL_TAKEN"},
		{"username taken", account.ErrUsernameTaken, `{"username":"hoa","email":"h@x.io","password":"p"}`, 409, "USERNAME_TAKEN"},
		{"invalid", fmt.Errorf("%w: password must be 8-72 bytes", account.ErrInvalidInput), `{"username":"hoa","email":"h@x.io","password":"p"}`, 400, "INVALID_INPUT"},
		{"unknown field", nil, `{"username":"hoa","is_admin":true}`, 400, "BAD_REQUEST"},
		{"not json", nil, `nope`, 400, "BAD_REQUEST"},
		{"db down", errors.New("boom"), `{"username":"hoa","email":"h@x.io","password":"p"}`, 500, "INTERNAL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out, _ := serve(t, &fakeAccounts{registerErr: c.err, user: account.User{ID: id}}, "POST", "/api/v1/auth/register", c.body, nil)
			if code != c.wantCode {
				t.Fatalf("status = %d, want %d (%v)", code, c.wantCode, out)
			}
			if c.wantErr != "" && out["code"] != c.wantErr {
				t.Fatalf("code = %v, want %s", out["code"], c.wantErr)
			}
			if c.wantErr == "" && out["user_id"] != id.String() {
				t.Fatalf("user_id = %v", out["user_id"])
			}
			if c.name == "invalid" && out["message"] != "Password must be 8-72 bytes" {
				t.Fatalf("message = %v", out["message"])
			}
			if c.name == "db down" && strings.Contains(fmt.Sprint(out), "boom") {
				t.Fatal("internal error leaked to the client")
			}
		})
	}
}

func TestLogin(t *testing.T) {
	code, out, hdr := serve(t, &fakeAccounts{}, "POST", "/api/v1/auth/login", `{"email":"h@x.io","password":"p"}`, nil)
	if code != 200 || out["access_token"] != "tok" || out["expires_in"] != float64(3600) || out["token_type"] != "Bearer" {
		t.Fatalf("login = %d %v", code, out)
	}
	if hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", hdr.Get("Cache-Control"))
	}

	code, out, _ = serve(t, &fakeAccounts{loginErr: account.ErrInvalidCredentials}, "POST", "/api/v1/auth/login", `{"email":"h@x.io","password":"p"}`, nil)
	if code != 401 || out["code"] != "INVALID_CREDENTIALS" {
		t.Fatalf("bad login = %d %v", code, out)
	}
}

func TestMe(t *testing.T) {
	id := uuid.New()
	f := &fakeAccounts{user: account.User{ID: id, Username: "hoa", Email: "h@x.io"}}
	code, out, _ := serve(t, f, "GET", "/api/v1/me", "", map[string]string{"X-User-ID": id.String()})
	if code != 200 || out["username"] != "hoa" || out["email"] != "h@x.io" || out["user_id"] != id.String() || f.gotID != id {
		t.Fatalf("me = %d %v", code, out)
	}

	code, out, _ = serve(t, f, "GET", "/api/v1/me", "", nil)
	if code != 401 || out["code"] != "UNAUTHORIZED" {
		t.Fatalf("me without X-User-ID = %d %v", code, out)
	}

	code, _, _ = serve(t, &fakeAccounts{getErr: account.ErrNotFound}, "GET", "/api/v1/me", "", map[string]string{"X-User-ID": id.String()})
	if code != 401 {
		t.Fatalf("me for unknown user = %d, want 401", code)
	}
}

func TestJWKS(t *testing.T) {
	code, out, hdr := serve(t, &fakeAccounts{}, "GET", "/.well-known/jwks.json", "", nil)
	keys, _ := out["keys"].([]any)
	if code != 200 || len(keys) != 1 || keys[0].(map[string]any)["kid"] != "k1" {
		t.Fatalf("jwks = %d %v", code, out)
	}
	if !strings.Contains(hdr.Get("Cache-Control"), "max-age") {
		t.Fatalf("Cache-Control = %q", hdr.Get("Cache-Control"))
	}
}
