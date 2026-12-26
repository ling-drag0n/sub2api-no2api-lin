package openai

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	siwcIdentityIssuer       = "https://auth.openai.com"
	siwcIdentityJWKSURL      = "https://auth.openai.com/.well-known/jwks.json"
	siwcIdentityJWKSCacheTTL = 10 * time.Minute
	siwcIdentityHTTPTimeout  = 5 * time.Second
	siwcIdentityMaxJWKSBytes = 1 << 20
	siwcIdentityClockSkew    = 2 * time.Minute
	siwcIdentityJWKSRetry    = 10 * time.Second
	siwcIdentityKIDCooldown  = 30 * time.Second
)

// ErrSIWCIdentityUnavailable marks an identity verification attempt that can
// be retried without asking the user to authorize again. It is returned when
// the JWKS endpoint cannot be reached or does not provide a usable document.
var ErrSIWCIdentityUnavailable = errors.New("siwc identity verification temporarily unavailable")

// ErrSIWCIdentityInvalid marks a deterministic token or claims failure. The
// caller should discard the grant and start a new authorization flow.
var ErrSIWCIdentityInvalid = errors.New("siwc identity verification failed")

// SIWCVerifiedIdentity contains only the identity fields needed by callers.
// The raw ID token and arbitrary claims are intentionally not retained.
type SIWCVerifiedIdentity struct {
	Issuer  string
	Subject string
	Email   string
}

// SIWCIdentityVerifier verifies an OpenAI Sign in with ChatGPT ID token.
type SIWCIdentityVerifier interface {
	Verify(
		ctx context.Context,
		rawToken string,
		clientID string,
		nonce string,
		expectedSubject string,
	) (*SIWCVerifiedIdentity, error)
}

// SIWCIdentityVerifierAt validates a receipt ID token at its issued time.
type SIWCIdentityVerifierAt interface {
	VerifyAt(context.Context, string, string, string, string, time.Time) (*SIWCVerifiedIdentity, error)
}

type siwcIdentityVerifier struct {
	issuer  string
	jwksURL string
	client  *http.Client
	now     func() time.Time

	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	keysFetched time.Time
	fetching    chan struct{}
	retryAfter  time.Time
	lastKIDMiss time.Time
}

// NewSIWCIdentityVerifier creates the production verifier. The issuer and
// JWKS URL are fixed to OpenAI's SIWC OIDC issuer by design.
func NewSIWCIdentityVerifier() SIWCIdentityVerifier {
	return NewSIWCIdentityVerifierWithHTTPClient(nil)
}

// NewSIWCIdentityVerifierWithHTTPClient allows trusted bootstrap code to select
// a transport (for example an outbound proxy). The issuer and JWKS URL remain
// fixed, redirects remain disabled, and every request has a bounded context.
func NewSIWCIdentityVerifierWithHTTPClient(client *http.Client) SIWCIdentityVerifier {
	if client == nil {
		client = &http.Client{Timeout: siwcIdentityHTTPTimeout}
	}
	owned := *client
	owned.CheckRedirect = func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }
	return &siwcIdentityVerifier{
		issuer:  siwcIdentityIssuer,
		jwksURL: siwcIdentityJWKSURL,
		client:  &owned,
		now:     time.Now,
	}
}

// newSIWCIdentityVerifierForTest injects the HTTP endpoint and clock for
// package tests. It is deliberately unexported so business code cannot point
// identity verification at an arbitrary upstream.
func newSIWCIdentityVerifierForTest(client *http.Client, issuer, jwksURL string, now func() time.Time) *siwcIdentityVerifier {
	if client == nil {
		client = &http.Client{Timeout: siwcIdentityHTTPTimeout}
	}
	if now == nil {
		now = time.Now
	}
	if issuer == "" {
		issuer = siwcIdentityIssuer
	}
	if jwksURL == "" {
		jwksURL = siwcIdentityJWKSURL
	}
	return &siwcIdentityVerifier{issuer: issuer, jwksURL: jwksURL, client: client, now: now}
}

type siwcIdentityClaims struct {
	jwt.RegisteredClaims
	Email           string `json:"email"`
	Nonce           string `json:"nonce"`
	AuthorizedParty string `json:"azp"`
}

type siwcJWKSet struct {
	Keys []siwcJWK `json:"keys"`
}

type siwcJWK struct {
	KTY    string   `json:"kty"`
	Use    string   `json:"use"`
	Alg    string   `json:"alg"`
	Kid    string   `json:"kid"`
	N      string   `json:"n"`
	E      string   `json:"e"`
	KeyOps []string `json:"key_ops"`
}

var (
	errSIWCJWKSUnavailable = errors.New("siwc jwks unavailable")
	errSIWCKeyNotFound     = errors.New("siwc signing key not found")
)

func (v *siwcIdentityVerifier) Verify(ctx context.Context, rawToken, clientID, nonce, expectedSubject string) (*SIWCVerifiedIdentity, error) {
	return v.verifyAt(ctx, rawToken, clientID, nonce, expectedSubject, v.now())
}

func (v *siwcIdentityVerifier) VerifyAt(ctx context.Context, rawToken, clientID, nonce, expectedSubject string, at time.Time) (*SIWCVerifiedIdentity, error) {
	return v.verifyAt(ctx, rawToken, clientID, nonce, expectedSubject, at)
}

func (v *siwcIdentityVerifier) verifyAt(ctx context.Context, rawToken, clientID, nonce, expectedSubject string, at time.Time) (*SIWCVerifiedIdentity, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(rawToken) == "" || len(rawToken) > 32*1024 || strings.TrimSpace(clientID) == "" || clientID == SIWCDynamicClientID {
		return nil, siwcIdentityInvalid("missing token or client id")
	}

	claims := new(siwcIdentityClaims)
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer(v.issuer),
		jwt.WithAudience(clientID),
		jwt.WithExpirationRequired(),
		jwt.WithTimeFunc(func() time.Time { return at }),
	)
	_, err := parser.ParseWithClaims(strings.TrimSpace(rawToken), claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodRS256 {
			return nil, ErrSIWCIdentityInvalid
		}
		kid, ok := token.Header["kid"].(string)
		if !ok || strings.TrimSpace(kid) == "" {
			return nil, ErrSIWCIdentityInvalid
		}
		key, keyErr := v.signingKey(ctx, kid)
		if keyErr != nil {
			return nil, keyErr
		}
		return key, nil
	})
	if err != nil {
		if errors.Is(err, ErrSIWCIdentityUnavailable) || errors.Is(err, errSIWCJWKSUnavailable) || errors.Is(err, errSIWCKeyNotFound) {
			return nil, siwcIdentityUnavailable("jwks lookup failed")
		}
		return nil, siwcIdentityInvalid("token or claims validation failed")
	}

	if claims.ExpiresAt == nil || claims.IssuedAt == nil {
		return nil, siwcIdentityInvalid("required time claims are missing")
	}
	if claims.Subject == "" || strings.TrimSpace(claims.Subject) == "" {
		return nil, siwcIdentityInvalid("subject claim is missing")
	}
	if nonce != "" && claims.Nonce != nonce {
		return nil, siwcIdentityInvalid("nonce claim does not match")
	}
	if expectedSubject != "" && claims.Subject != expectedSubject {
		return nil, siwcIdentityInvalid("subject claim does not match")
	}
	if claims.AuthorizedParty != "" && claims.AuthorizedParty != clientID || len(claims.Audience) > 1 && claims.AuthorizedParty != clientID {
		return nil, siwcIdentityInvalid("authorized party does not match")
	}

	now := at
	if claims.IssuedAt.Time.After(now.Add(siwcIdentityClockSkew)) {
		return nil, siwcIdentityInvalid("issued-at claim is in the future")
	}

	return &SIWCVerifiedIdentity{
		Issuer:  claims.Issuer,
		Subject: claims.Subject,
		Email:   claims.Email,
	}, nil
}

func (v *siwcIdentityVerifier) signingKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	for {
		if ctx.Err() != nil {
			return nil, errSIWCJWKSUnavailable
		}
		now := v.now()
		v.mu.Lock()
		fresh := v.keys != nil && now.Sub(v.keysFetched) < siwcIdentityJWKSCacheTTL
		if fresh && v.keys[kid] != nil {
			key := v.keys[kid]
			v.mu.Unlock()
			return key, nil
		}
		if now.Before(v.retryAfter) {
			v.mu.Unlock()
			return nil, errSIWCJWKSUnavailable
		}
		// A missing kid may be a real rotation. Refresh once, then briefly
		// suppress further misses so arbitrary token headers cannot flood JWKS.
		if fresh && !v.lastKIDMiss.IsZero() && now.Sub(v.lastKIDMiss) < siwcIdentityKIDCooldown {
			v.mu.Unlock()
			return nil, errSIWCKeyNotFound
		}
		if pending := v.fetching; pending != nil {
			v.mu.Unlock()
			select {
			case <-pending:
				continue
			case <-ctx.Done():
				return nil, errSIWCJWKSUnavailable
			}
		}
		pending := make(chan struct{})
		v.fetching = pending
		v.mu.Unlock()

		keys, err := v.fetchJWKS(ctx)
		v.mu.Lock()
		if err == nil {
			v.keys, v.keysFetched = keys, v.now()
			v.retryAfter = time.Time{}
			if fresh || keys[kid] == nil {
				v.lastKIDMiss = v.keysFetched
			}
		} else {
			v.retryAfter = v.now().Add(siwcIdentityJWKSRetry)
		}
		v.fetching = nil
		close(pending)
		v.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if keys[kid] == nil {
			return nil, errSIWCKeyNotFound
		}
		return keys[kid], nil
	}
}

func (v *siwcIdentityVerifier) fetchJWKS(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	requestCtx, cancel := context.WithTimeout(ctx, siwcIdentityHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, v.jwksURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: request construction failed", errSIWCJWKSUnavailable)
	}

	// Clone injected clients so even a test transport with the default redirect
	// policy cannot make this verifier follow an untrusted redirect.
	client := *v.client
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: request failed", errSIWCJWKSUnavailable)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%w: unexpected response status", errSIWCJWKSUnavailable)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, siwcIdentityMaxJWKSBytes+1))
	if err != nil || len(body) > siwcIdentityMaxJWKSBytes {
		return nil, fmt.Errorf("%w: response body unavailable", errSIWCJWKSUnavailable)
	}

	var set siwcJWKSet
	if err := json.Unmarshal(body, &set); err != nil {
		return nil, fmt.Errorf("%w: response document invalid", errSIWCJWKSUnavailable)
	}
	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, jwk := range set.Keys {
		key, ok := parseSIWCRSAPublicKey(jwk)
		if ok {
			if _, duplicate := keys[jwk.Kid]; duplicate {
				return nil, fmt.Errorf("%w: ambiguous signing keys", errSIWCJWKSUnavailable)
			}
			keys[jwk.Kid] = key
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: response has no usable signing keys", errSIWCJWKSUnavailable)
	}
	return keys, nil
}

func parseSIWCRSAPublicKey(jwk siwcJWK) (*rsa.PublicKey, bool) {
	if jwk.KTY != "RSA" || strings.TrimSpace(jwk.Kid) == "" || (jwk.Use != "" && jwk.Use != "sig") || (jwk.Alg != "" && jwk.Alg != "RS256") {
		return nil, false
	}
	if jwk.KeyOps != nil {
		verify := false
		for _, operation := range jwk.KeyOps {
			verify = verify || operation == "verify"
		}
		if !verify {
			return nil, false
		}
	}
	modulus, ok := decodeSIWCBase64URL(jwk.N)
	if !ok || len(modulus) == 0 {
		return nil, false
	}
	exponentBytes, ok := decodeSIWCBase64URL(jwk.E)
	if !ok || len(exponentBytes) == 0 || len(exponentBytes) > 4 {
		return nil, false
	}
	exponent := 0
	for _, value := range exponentBytes {
		exponent = exponent<<8 | int(value)
	}
	if exponent < 3 || exponent > 1<<31-1 || exponent%2 == 0 {
		return nil, false
	}
	modulusInt := new(big.Int).SetBytes(modulus)
	if modulusInt.BitLen() < 2048 || modulusInt.BitLen() > 8192 || modulusInt.Bit(0) == 0 {
		return nil, false
	}
	return &rsa.PublicKey{N: modulusInt, E: exponent}, true
}

func decodeSIWCBase64URL(value string) ([]byte, bool) {
	if value == "" {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(value)
	}
	return decoded, err == nil
}

func siwcIdentityUnavailable(reason string) error {
	return fmt.Errorf("%w: %s", ErrSIWCIdentityUnavailable, reason)
}

func siwcIdentityInvalid(reason string) error {
	return fmt.Errorf("%w: %s", ErrSIWCIdentityInvalid, reason)
}
