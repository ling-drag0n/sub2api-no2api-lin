package openai

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

type siwcIdentityTestJWKS struct {
	private *rsa.PrivateKey
	kid     string
}

type siwcIdentityInvalidCase struct {
	name   string
	mutate func(jwt.MapClaims)
	nonce  string
	sub    string
}

func TestSIWCIdentityVerifierValidatesOIDCClaimsAndSignature(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	server := newSIWCIdentityTestServer(t, key)
	defer server.Close()

	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	token := signSIWCIdentityToken(t, key, jwt.MapClaims{
		"iss":   siwcIdentityIssuer,
		"aud":   "issued-client",
		"sub":   "user-123",
		"email": "user@example.com",
		"nonce": "nonce-1",
		"iat":   now.Add(-time.Minute).Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})

	identity, err := verifier.Verify(context.Background(), token, "issued-client", "nonce-1", "user-123")
	require.NoError(t, err)
	require.Equal(t, &SIWCVerifiedIdentity{Issuer: siwcIdentityIssuer, Subject: "user-123", Email: "user@example.com"}, identity)

	// OIDC permits aud to be either a string or an array.
	arrayToken := signSIWCIdentityToken(t, key, jwt.MapClaims{
		"iss": siwcIdentityIssuer, "aud": []string{"other", "issued-client"}, "sub": "user-123",
		"azp": "issued-client",
		"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	_, err = verifier.Verify(context.Background(), arrayToken, "issued-client", "", "")
	require.NoError(t, err)
}

func TestSIWCIdentityVerifierRejectsInvalidClaims(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	server := newSIWCIdentityTestServer(t, key)
	defer server.Close()
	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })

	tests := []siwcIdentityInvalidCase{
		{name: "issuer", mutate: func(c jwt.MapClaims) { c["iss"] = "https://example.invalid" }},
		{name: "audience", mutate: func(c jwt.MapClaims) { c["aud"] = "another-client" }},
		{name: "authorized party", mutate: func(c jwt.MapClaims) { c["azp"] = "another-client" }},
		{name: "multiple audiences without authorized party", mutate: func(c jwt.MapClaims) { c["aud"] = []string{"issued-client", "another-client"} }},
		{name: "nonce", nonce: "wrong"},
		{name: "subject", sub: "another-user"},
		{name: "expired", mutate: func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Second).Unix() }},
		{name: "future iat", mutate: func(c jwt.MapClaims) { c["iat"] = now.Add(siwcIdentityClockSkew + time.Second).Unix() }},
		{name: "missing exp", mutate: func(c jwt.MapClaims) { delete(c, "exp") }},
		{name: "missing iat", mutate: func(c jwt.MapClaims) { delete(c, "iat") }},
		{name: "missing subject", mutate: func(c jwt.MapClaims) { delete(c, "sub") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			claims := jwt.MapClaims{
				"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123", "nonce": "nonce-1",
				"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(time.Hour).Unix(),
			}
			if test.mutate != nil {
				test.mutate(claims)
			}
			token := signSIWCIdentityToken(t, key, claims)
			nonce := test.nonce
			if nonce == "" {
				nonce = "nonce-1"
			}
			subject := test.sub
			if subject == "" {
				subject = "user-123"
			}
			_, err := verifier.Verify(context.Background(), token, "issued-client", nonce, subject)
			require.ErrorIs(t, err, ErrSIWCIdentityInvalid)
		})
	}
}

func TestSIWCIdentityVerifierRejectsBadSignatureAndAlgorithm(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	server := newSIWCIdentityTestServer(t, key)
	defer server.Close()
	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	claims := jwt.MapClaims{"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}

	badSignature := signSIWCIdentityToken(t, key, claims)
	badSignature = strings.Join(strings.Split(badSignature, ".")[:2], ".") + ".invalid-signature"
	_, err := verifier.Verify(context.Background(), badSignature, "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityInvalid)

	hmac := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	hmac.Header["kid"] = key.kid
	hmacToken, err := hmac.SignedString([]byte("not-rsa"))
	require.NoError(t, err)
	_, err = verifier.Verify(context.Background(), hmacToken, "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityInvalid)
}

func TestSIWCIdentityVerifierClassifiesJWKSFailuresAndDoesNotLeakData(t *testing.T) {
	const remoteBody = "private upstream diagnostic"
	key := newSIWCIdentityTestJWKS(t, "secret-kid")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(remoteBody))
	}))
	defer server.Close()
	verifier := newSIWCIdentityVerifierForTest(&http.Client{Timeout: time.Second}, siwcIdentityIssuer, server.URL, time.Now)
	secretToken := signSIWCIdentityToken(t, key, jwt.MapClaims{
		"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "secret-subject",
		"iat": time.Now().Add(-time.Minute).Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})

	_, err := verifier.Verify(context.Background(), secretToken, "issued-client", "secret-nonce", "secret-subject")
	require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	require.NotContains(t, err.Error(), secretToken)
	require.NotContains(t, err.Error(), remoteBody)
	require.NotContains(t, err.Error(), "secret-claims")
}

func TestSIWCIdentityVerifierRefreshesOnKIDRotation(t *testing.T) {
	first := newSIWCIdentityTestJWKS(t, "key-1")
	second := newSIWCIdentityTestJWKS(t, "key-2")
	var current atomic.Pointer[siwcIdentityTestJWKS]
	current.Store(&first)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeSIWCIdentityJWKS(w, current.Load())
	}))
	defer server.Close()
	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	baseClaims := func() jwt.MapClaims {
		return jwt.MapClaims{"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()}
	}

	_, err := verifier.Verify(context.Background(), signSIWCIdentityToken(t, first, baseClaims()), "issued-client", "", "")
	require.NoError(t, err)
	current.Store(&second)
	identity, err := verifier.Verify(context.Background(), signSIWCIdentityToken(t, second, baseClaims()), "issued-client", "", "")
	require.NoError(t, err)
	require.Equal(t, "user-123", identity.Subject)
	require.GreaterOrEqual(t, requests.Load(), int32(2))
}

func TestSIWCIdentityVerifierRejectsRedirectedJWKS(t *testing.T) {
	var followed atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed.Store(true)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"keys":[]}`))
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target.URL)
		w.WriteHeader(http.StatusFound)
	}))
	defer redirect.Close()
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, redirect.URL, time.Now)
	key := newSIWCIdentityTestJWKS(t, "key-1")
	token := signSIWCIdentityToken(t, key, jwt.MapClaims{"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()})

	_, err := verifier.Verify(context.Background(), token, "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	require.False(t, followed.Load())
}

func TestSIWCIdentityVerifierAllowsBoundedIssuedAtSkewButNotExpiredTokens(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	server := newSIWCIdentityTestServer(t, key)
	defer server.Close()
	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	claims := jwt.MapClaims{
		"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123",
		"iat": now.Add(siwcIdentityClockSkew).Unix(), "exp": now.Add(time.Hour).Unix(),
	}
	_, err := verifier.Verify(context.Background(), signSIWCIdentityToken(t, key, claims), "issued-client", "", "")
	require.NoError(t, err, "issued-at skew must not be rejected by a stricter parser option")
	claims["iat"] = now.Add(-time.Hour).Unix()
	claims["exp"] = now.Add(-time.Second).Unix()
	_, err = verifier.Verify(context.Background(), signSIWCIdentityToken(t, key, claims), "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityInvalid, "issued-at tolerance must not extend expiry")
}

func TestSIWCIdentityVerifierVerifyAtUsesReceiptTimeAndKeepsClaimsBound(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	server := newSIWCIdentityTestServer(t, key)
	defer server.Close()
	receivedAt := time.Unix(1_700_000_000, 0)
	now := receivedAt.Add(time.Minute)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	claims := jwt.MapClaims{
		"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123",
		"iat": receivedAt.Add(-time.Minute).Unix(), "exp": receivedAt.Add(10 * time.Second).Unix(),
	}
	token := signSIWCIdentityToken(t, key, claims)
	_, err := verifier.VerifyAt(context.Background(), token, "issued-client", "", "user-123", receivedAt)
	require.NoError(t, err)
	_, err = verifier.Verify(context.Background(), token, "issued-client", "", "user-123")
	require.ErrorIs(t, err, ErrSIWCIdentityInvalid)

	for _, mutate := range []func(jwt.MapClaims){
		func(c jwt.MapClaims) { c["aud"] = "other-client" },
		func(c jwt.MapClaims) { c["sub"] = "other-user" },
		func(c jwt.MapClaims) { c["iss"] = "https://example.invalid" },
	} {
		invalid := signSIWCIdentityToken(t, key, func() jwt.MapClaims {
			copy := jwt.MapClaims{}
			for key, value := range claims {
				copy[key] = value
			}
			mutate(copy)
			return copy
		}())
		_, err = verifier.VerifyAt(context.Background(), invalid, "issued-client", "", "user-123", receivedAt)
		require.ErrorIs(t, err, ErrSIWCIdentityInvalid)
	}
}

func TestSIWCIdentityVerifierCoalescesConcurrentJWKSAndBoundsUnknownKIDRefresh(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeSIWCIdentityJWKS(w, &key)
	}))
	defer server.Close()
	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	claims := jwt.MapClaims{
		"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	}
	valid := signSIWCIdentityToken(t, key, claims)
	unknown := signSIWCIdentityToken(t, siwcIdentityTestJWKS{private: key.private, kid: "rotating-key"}, claims)
	runConcurrent := func(rawToken string) []error {
		start := make(chan struct{})
		results := make(chan error, 24)
		var workers sync.WaitGroup
		for i := 0; i < cap(results); i++ {
			workers.Add(1)
			go func() {
				defer workers.Done()
				<-start
				_, err := verifier.Verify(context.Background(), rawToken, "issued-client", "", "")
				results <- err
			}()
		}
		close(start)
		workers.Wait()
		close(results)
		errors := make([]error, 0, cap(results))
		for err := range results {
			errors = append(errors, err)
		}
		return errors
	}
	for _, err := range runConcurrent(valid) {
		require.NoError(t, err)
	}
	require.Equal(t, int32(1), requests.Load(), "cold JWKS lookup must be single-flight")
	for _, err := range runConcurrent(unknown) {
		require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	}
	require.Equal(t, int32(2), requests.Load(), "a missing kid may trigger only one bounded refresh")
	_, err := verifier.Verify(context.Background(), valid, "issued-client", "", "")
	require.NoError(t, err, "a negative kid cache must not block existing trusted keys")
	_, err = verifier.Verify(context.Background(), unknown, "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	require.Equal(t, int32(2), requests.Load())
	now = now.Add(siwcIdentityKIDCooldown)
	_, err = verifier.Verify(context.Background(), unknown, "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	require.Equal(t, int32(3), requests.Load(), "kid refresh becomes available after cooldown")
}

func TestSIWCIdentityVerifierBoundsJWKSFailureRetries(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	now := time.Unix(1_700_000_000, 0)
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, func() time.Time { return now })
	token := signSIWCIdentityToken(t, key, jwt.MapClaims{
		"iss": siwcIdentityIssuer, "aud": "issued-client", "sub": "user-123",
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	for i := 0; i < 5; i++ {
		_, err := verifier.Verify(context.Background(), token, "issued-client", "", "")
		require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	}
	require.Equal(t, int32(1), requests.Load())
	now = now.Add(siwcIdentityJWKSRetry)
	_, err := verifier.Verify(context.Background(), token, "issued-client", "", "")
	require.ErrorIs(t, err, ErrSIWCIdentityUnavailable)
	require.Equal(t, int32(2), requests.Load())
}

func TestSIWCIdentityVerifierRejectsAmbiguousJWKS(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	jwk := siwcJWK{
		KTY: "RSA", Use: "sig", Alg: "RS256", Kid: key.kid,
		N: base64.RawURLEncoding.EncodeToString(key.private.N.Bytes()),
		E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.private.E)).Bytes()),
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(siwcJWKSet{Keys: []siwcJWK{jwk, jwk}})
	}))
	defer server.Close()
	verifier := newSIWCIdentityVerifierForTest(nil, siwcIdentityIssuer, server.URL, time.Now)
	_, err := verifier.fetchJWKS(context.Background())
	require.ErrorIs(t, err, errSIWCJWKSUnavailable)
}

func TestSIWCIdentityVerifierRejectsUnusableRSAJWK(t *testing.T) {
	key := newSIWCIdentityTestJWKS(t, "key-1")
	valid := siwcJWK{
		KTY: "RSA", Use: "sig", Alg: "RS256", Kid: key.kid,
		N: base64.RawURLEncoding.EncodeToString(key.private.N.Bytes()),
		E: base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.private.E)).Bytes()),
	}
	_, ok := parseSIWCRSAPublicKey(valid)
	require.True(t, ok)
	for _, test := range []struct {
		name   string
		mutate func(*siwcJWK)
	}{
		{"small modulus", func(jwk *siwcJWK) { jwk.N = base64.RawURLEncoding.EncodeToString(big.NewInt(65537).Bytes()) }},
		{"oversized modulus", func(jwk *siwcJWK) {
			jwk.N = base64.RawURLEncoding.EncodeToString(new(big.Int).Lsh(big.NewInt(1), 8192).Bytes())
		}},
		{"even exponent", func(jwk *siwcJWK) { jwk.E = base64.RawURLEncoding.EncodeToString([]byte{4}) }},
		{"oversized exponent", func(jwk *siwcJWK) { jwk.E = base64.RawURLEncoding.EncodeToString([]byte{255, 255, 255, 255}) }},
		{"wrong operations", func(jwk *siwcJWK) { jwk.KeyOps = []string{"sign"} }},
		{"empty operations", func(jwk *siwcJWK) { jwk.KeyOps = []string{} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			jwk := valid
			test.mutate(&jwk)
			_, ok := parseSIWCRSAPublicKey(jwk)
			require.False(t, ok)
		})
	}
}

func newSIWCIdentityTestJWKS(t *testing.T, kid string) siwcIdentityTestJWKS {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return siwcIdentityTestJWKS{private: private, kid: kid}
}

func newSIWCIdentityTestServer(t *testing.T, key siwcIdentityTestJWKS) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeSIWCIdentityJWKS(w, &key)
	}))
}

func writeSIWCIdentityJWKS(w http.ResponseWriter, key *siwcIdentityTestJWKS) {
	modulus := base64.RawURLEncoding.EncodeToString(key.private.PublicKey.N.Bytes())
	exponent := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.private.PublicKey.E)).Bytes())
	_, _ = w.Write([]byte(`{"keys":[{"kty":"RSA","use":"sig","alg":"RS256","kid":"` + key.kid + `","n":"` + modulus + `","e":"` + exponent + `"}]}`))
}

func signSIWCIdentityToken(t *testing.T, key siwcIdentityTestJWKS, claims jwt.MapClaims) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = key.kid
	signed, err := token.SignedString(key.private)
	require.NoError(t, err)
	return signed
}
