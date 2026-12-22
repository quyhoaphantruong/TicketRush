package auth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// issuer stands in for the user service: a key, its JWKS endpoint and a way to sign.
type issuer struct {
	priv    ed25519.PrivateKey
	kid     string
	srv     *httptest.Server
	fetches atomic.Int32
	down    atomic.Bool
}

func newIssuer(t *testing.T, kid string) *issuer {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	is := &issuer{priv: priv, kid: kid}
	is.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		is.fetches.Add(1)
		if is.down.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		pub := is.priv.Public().(ed25519.PublicKey)
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "RSA", "kid": "ignored"}, // a key we can't use is skipped, not fatal
			{"kty": "OKP", "crv": "Ed25519", "x": base64.RawURLEncoding.EncodeToString(pub), "kid": is.kid, "use": "sig", "alg": "EdDSA"},
		}})
	}))
	t.Cleanup(is.srv.Close)
	return is
}

func (is *issuer) sign(t *testing.T, mutate func(*jwt.RegisteredClaims, map[string]any)) string {
	t.Helper()
	now := time.Now()
	c := jwt.RegisteredClaims{
		Subject:   uuid.NewString(),
		Issuer:    Issuer,
		Audience:  jwt.ClaimStrings{Audience},
		IssuedAt:  jwt.NewNumericDate(now),
		ExpiresAt: jwt.NewNumericDate(now.Add(time.Hour)),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, &c)
	tok.Header["kid"] = is.kid
	if mutate != nil {
		mutate(&c, tok.Header)
	}
	s, err := tok.SignedString(is.priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVerify(t *testing.T) {
	is := newIssuer(t, "k1")
	ks := NewKeySet(is.srv.URL)
	if err := ks.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ks.Len() != 1 {
		t.Fatalf("keys = %d, want 1 (the RSA entry is skipped)", ks.Len())
	}
	v := NewVerifier(ks)
	ctx := context.Background()

	user := uuid.New()
	id, err := v.Verify(ctx, is.sign(t, func(c *jwt.RegisteredClaims, _ map[string]any) { c.Subject = user.String() }))
	if err != nil || id != user {
		t.Fatalf("valid token: %v, %v", id, err)
	}

	other := newIssuer(t, "k1") // same kid, different key: a forged token
	hs := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.RegisteredClaims{Subject: user.String(), Issuer: Issuer, Audience: jwt.ClaimStrings{Audience}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))})
	hs.Header["kid"] = "k1"
	hsToken, _ := hs.SignedString([]byte("guess"))

	bad := map[string]string{
		"expired": is.sign(t, func(c *jwt.RegisteredClaims, _ map[string]any) {
			c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Minute))
		}),
		"no exp":       is.sign(t, func(c *jwt.RegisteredClaims, _ map[string]any) { c.ExpiresAt = nil }),
		"wrong aud":    is.sign(t, func(c *jwt.RegisteredClaims, _ map[string]any) { c.Audience = jwt.ClaimStrings{"someone-else"} }),
		"wrong iss":    is.sign(t, func(c *jwt.RegisteredClaims, _ map[string]any) { c.Issuer = "evil" }),
		"sub not uuid": is.sign(t, func(c *jwt.RegisteredClaims, _ map[string]any) { c.Subject = "admin" }),
		"no kid":       is.sign(t, func(_ *jwt.RegisteredClaims, h map[string]any) { delete(h, "kid") }),
		"wrong key":    other.sign(t, nil),
		"HS256":        hsToken,
		"garbage":      "not.a.token",
		"empty":        "",
	}
	for label, tok := range bad {
		if _, err := v.Verify(ctx, tok); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%s: %v, want ErrInvalidToken", label, err)
		}
	}
}

func TestUnknownKidRefetchesAtMostEvery30s(t *testing.T) {
	is := newIssuer(t, "k1")
	ks := NewKeySet(is.srv.URL)
	now := time.Now()
	ks.now = func() time.Time { return now }
	if err := ks.Fetch(context.Background()); err != nil {
		t.Fatal(err)
	}
	v := NewVerifier(ks)
	ctx := context.Background()

	// The user service rotates to a new key.
	_, is.priv, _ = ed25519.GenerateKey(rand.Reader)
	is.kid = "k2"
	tok := is.sign(t, nil)

	// Within 30s of the last fetch: no new fetch, the token is refused.
	now = now.Add(10 * time.Second)
	if _, err := v.Verify(ctx, tok); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("within 30s: %v, want ErrInvalidToken", err)
	}
	if n := is.fetches.Load(); n != 1 {
		t.Fatalf("fetches = %d, want 1", n)
	}

	// After 30s: one refetch finds k2.
	now = now.Add(30 * time.Second)
	if _, err := v.Verify(ctx, tok); err != nil {
		t.Fatalf("after refetch: %v", err)
	}
	if _, err := v.Verify(ctx, tok); err != nil {
		t.Fatal(err)
	}
	if n := is.fetches.Load(); n != 2 {
		t.Fatalf("fetches = %d, want 2", n)
	}
}

func TestJWKSDownIsNotTheClientsFault(t *testing.T) {
	is := newIssuer(t, "k1")
	is.down.Store(true)
	ks := NewKeySet(is.srv.URL)
	if err := ks.Fetch(context.Background()); err == nil {
		t.Fatal("Fetch succeeded against a down JWKS")
	}
	// Startup fetch failed, but the 30s guard applies to it too: move past it.
	ks.now = func() time.Time { return time.Now().Add(time.Minute) }
	_, err := NewVerifier(ks).Verify(context.Background(), is.sign(t, nil))
	if !errors.Is(err, ErrKeysUnavailable) {
		t.Fatalf("err = %v, want ErrKeysUnavailable", err)
	}

	is.down.Store(false)
	ks.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, err := NewVerifier(ks).Verify(context.Background(), is.sign(t, nil)); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}
