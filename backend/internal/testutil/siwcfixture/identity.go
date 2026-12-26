// Package siwcfixture provides signed, entirely local SIWC identities for tests.
package siwcfixture

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/golang-jwt/jwt/v5"
)

type Fixture struct {
	Verifier sharedopenai.SIWCIdentityVerifier
	key      *rsa.PrivateKey
	t        testing.TB
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// New injects only the last JWKS network boundary; the production verifier runs.
func New(t testing.TB) *Fixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	n := base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes())
	document := fmt.Sprintf(`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"fixture","n":%q,"e":%q}]}`, n, e)
	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://auth.openai.com/.well-known/jwks.json" {
			return nil, fmt.Errorf("unexpected identity fixture request")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(document)), Request: req}, nil
	})}
	return &Fixture{Verifier: sharedopenai.NewSIWCIdentityVerifierWithHTTPClient(client), key: key, t: t}
}

func (f *Fixture) IDToken(nonce string) string {
	f.t.Helper()
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": "https://auth.openai.com", "aud": "oaiapp_issued", "sub": "subject-siwc",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
		"nonce": nonce, "email": "siwc@example.com",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "fixture"
	raw, err := token.SignedString(f.key)
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}
