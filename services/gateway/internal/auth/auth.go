// Package auth verifies the user service's access tokens (docs/adr/auth.md).
//
// The gateway holds only public keys, fetched from the user service's JWKS. It can check
// a token but never make one.
package auth

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Must match services/user/internal/token.
const (
	Issuer   = "ticketrush-user"
	Audience = "ticketrush"
)

var (
	// ErrInvalidToken: the token is missing, malformed, expired, for someone else, or not
	// signed by a key we know. The client should log in again (401).
	ErrInvalidToken = errors.New("invalid token")
	// ErrKeysUnavailable: the token names a key we don't have and the JWKS can't be fetched
	// right now. Not the client's fault (503).
	ErrKeysUnavailable = errors.New("signing keys unavailable")
)

// KeySet caches the JWKS. A token with an unknown kid triggers a fetch, at most once per
// MinRefetch, so a flood of tokens with made-up kids can't flood the user service.
type KeySet struct {
	url        string
	client     *http.Client
	minRefetch time.Duration
	now        func() time.Time

	mu        sync.Mutex // also serializes fetches
	keys      map[string]ed25519.PublicKey
	lastFetch time.Time
}

// NewKeySet returns an empty KeySet for jwksURL. Call Fetch at startup to fill it.
func NewKeySet(jwksURL string) *KeySet {
	return &KeySet{
		url:        jwksURL,
		client:     &http.Client{Timeout: 3 * time.Second},
		minRefetch: 30 * time.Second,
		now:        time.Now,
		keys:       map[string]ed25519.PublicKey{},
	}
}

// Fetch loads the JWKS now, replacing the cached keys.
func (k *KeySet) Fetch(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.fetchLocked(ctx)
}

// Len is the number of cached keys.
func (k *KeySet) Len() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.keys)
}

// Key returns the public key for kid, fetching the JWKS again if kid is new.
func (k *KeySet) Key(ctx context.Context, kid string) (ed25519.PublicKey, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if key, ok := k.keys[kid]; ok {
		return key, nil
	}
	if !k.lastFetch.IsZero() && k.now().Sub(k.lastFetch) < k.minRefetch {
		return nil, fmt.Errorf("%w: unknown kid", ErrInvalidToken)
	}
	if err := k.fetchLocked(ctx); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKeysUnavailable, err)
	}
	if key, ok := k.keys[kid]; ok {
		return key, nil
	}
	return nil, fmt.Errorf("%w: unknown kid", ErrInvalidToken)
}

type jwks struct {
	Keys []struct {
		Kty string `json:"kty"`
		Crv string `json:"crv"`
		X   string `json:"x"`
		Kid string `json:"kid"`
		Use string `json:"use"`
	} `json:"keys"`
}

func (k *KeySet) fetchLocked(ctx context.Context) error {
	// Counted as a fetch even when it fails, so a down user service is asked at most once
	// per minRefetch, not once per request.
	k.lastFetch = k.now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return err
	}
	res, err := k.client.Do(req)
	if err != nil {
		return fmt.Errorf("fetch jwks: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch jwks: status %d", res.StatusCode)
	}
	var doc jwks
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&doc); err != nil {
		return fmt.Errorf("decode jwks: %w", err)
	}
	keys := map[string]ed25519.PublicKey{}
	for _, j := range doc.Keys {
		if j.Kty != "OKP" || j.Crv != "Ed25519" || j.Kid == "" || (j.Use != "" && j.Use != "sig") {
			continue // not a key we can use; skip it rather than fail the whole set
		}
		x, err := base64.RawURLEncoding.DecodeString(j.X)
		if err != nil || len(x) != ed25519.PublicKeySize {
			continue
		}
		keys[j.Kid] = ed25519.PublicKey(x)
	}
	if len(keys) == 0 {
		return errors.New("jwks has no Ed25519 signing keys")
	}
	k.keys = keys
	return nil
}

// Verifier checks access tokens.
type Verifier struct {
	keys *KeySet
	now  func() time.Time
}

// NewVerifier returns a Verifier using keys.
func NewVerifier(keys *KeySet) *Verifier {
	return &Verifier{keys: keys, now: time.Now}
}

// Verify checks the token's signature, alg, iss, aud and exp, and returns its subject.
func (v *Verifier) Verify(ctx context.Context, raw string) (uuid.UUID, error) {
	var claims jwt.RegisteredClaims
	var keyErr error
	_, err := jwt.ParseWithClaims(raw, &claims, func(t *jwt.Token) (any, error) {
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("no kid")
		}
		key, err := v.keys.Key(ctx, kid)
		keyErr = err
		return key, err
	},
		// Only EdDSA: never let the token pick its own algorithm ("none", or HS256 with
		// the public key as the secret).
		jwt.WithValidMethods([]string{"EdDSA"}),
		jwt.WithIssuer(Issuer),
		jwt.WithAudience(Audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(30*time.Second), // clocks on different machines drift a little
		jwt.WithTimeFunc(v.now),
	)
	if errors.Is(keyErr, ErrKeysUnavailable) {
		return uuid.Nil, keyErr
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %w", ErrInvalidToken, err)
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: sub is not a UUID", ErrInvalidToken)
	}
	return id, nil
}
