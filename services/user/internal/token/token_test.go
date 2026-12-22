package token

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

func newSigner(t *testing.T) *Signer {
	t.Helper()
	path := filepath.Join(t.TempDir(), "keys", "jwt.pem")
	if err := GenerateKey(path); err != nil {
		t.Fatal(err)
	}
	key, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	return NewSigner(key)
}

// pubFromJWKS is what the gateway does: rebuild the key from the JWKS document only.
func pubFromJWKS(t *testing.T, s *Signer, kid string) ed25519.PublicKey {
	t.Helper()
	for _, k := range s.JWKS().Keys {
		if k.Kid == kid && k.Kty == "OKP" && k.Crv == "Ed25519" {
			b, err := base64.RawURLEncoding.DecodeString(k.X)
			if err != nil {
				t.Fatal(err)
			}
			return ed25519.PublicKey(b)
		}
	}
	t.Fatalf("kid %q not in JWKS", kid)
	return nil
}

func TestIssueVerifiesWithJWKS(t *testing.T) {
	s := newSigner(t)
	fixed := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }
	user := uuid.New()

	signed, expiresIn, err := s.Issue(user)
	if err != nil {
		t.Fatal(err)
	}
	if expiresIn != 3600 {
		t.Fatalf("expires_in = %d, want 3600", expiresIn)
	}

	var claims jwt.RegisteredClaims
	tok, err := jwt.ParseWithClaims(signed, &claims, func(tok *jwt.Token) (any, error) {
		kid, _ := tok.Header["kid"].(string)
		return pubFromJWKS(t, s, kid), nil
	},
		jwt.WithValidMethods([]string{"EdDSA"}),
		jwt.WithIssuer(Issuer),
		jwt.WithAudience(Audience),
		jwt.WithTimeFunc(func() time.Time { return fixed.Add(59 * time.Minute) }),
	)
	if err != nil || !tok.Valid {
		t.Fatalf("parse: %v", err)
	}
	if claims.Subject != user.String() {
		t.Fatalf("sub = %q, want %s", claims.Subject, user)
	}
	if !claims.ExpiresAt.Equal(fixed.Add(time.Hour)) || !claims.IssuedAt.Equal(fixed) {
		t.Fatalf("iat/exp = %v/%v", claims.IssuedAt, claims.ExpiresAt)
	}
	if tok.Header["kid"] != s.KeyID() {
		t.Fatalf("kid = %v, want %s", tok.Header["kid"], s.KeyID())
	}
}

func TestOtherKeyFails(t *testing.T) {
	a, b := newSigner(t), newSigner(t)
	if a.KeyID() == b.KeyID() {
		t.Fatal("two keys got the same kid")
	}
	signed, _, err := a.Issue(uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	_, err = jwt.Parse(signed, func(*jwt.Token) (any, error) {
		return pubFromJWKS(t, b, b.KeyID()), nil
	}, jwt.WithValidMethods([]string{"EdDSA"}))
	if !errors.Is(err, jwt.ErrTokenSignatureInvalid) {
		t.Fatalf("err = %v, want ErrTokenSignatureInvalid", err)
	}
}

func TestGenerateKeyNeverOverwrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "jwt.pem")
	if err := GenerateKey(path); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if err := GenerateKey(path); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second GenerateKey = %v, want ErrKeyExists", err)
	}
	after, _ := os.ReadFile(path)
	if string(before) != string(after) {
		t.Fatal("key file changed")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestLoadKeyRejectsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(path, []byte("not a key"), 0o600)
	if _, err := LoadKey(path); err == nil {
		t.Fatal("LoadKey accepted garbage")
	}
}

// RFC 8037 appendix A.3: the thumbprint of the example Ed25519 key.
func TestKeyIDMatchesRFC8037(t *testing.T) {
	x, _ := base64.RawURLEncoding.DecodeString("11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo")
	if got, want := KeyID(ed25519.PublicKey(x)), "kPrK_qmxVWaYVA9wwBF6Iuo3vVzz7TxHCTwXBygrS4k"; got != want {
		t.Fatalf("kid = %s, want %s", got, want)
	}
}
