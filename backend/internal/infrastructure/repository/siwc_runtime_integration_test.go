//go:build integration

package repository

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

type integrationSIWCHostIdentity struct{ id string }

func (h integrationSIWCHostIdentity) HostID(context.Context) (string, error) { return h.id, nil }

type integrationRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f integrationRoundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSIWCRuntimePostgresRedisRegistrationExchangeAndRotation(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	accountRepo := newAccountRepositoryWithSQL(tx.Client(), tx, nil)
	settings := NewSettingRepository(tx.Client())
	rdb := testRedis(t)
	tokenCache := NewGeminiTokenCache(rdb)
	secrets, err := NewAESEncryptor(&config.Config{Totp: config.TotpConfig{EncryptionKey: strings.Repeat("42", 32)}})
	require.NoError(t, err)
	hostID := "urn:uuid:123e4567-e89b-42d3-a456-426614174000"
	host := integrationSIWCHostIdentity{id: hostID}

	signingKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	var exchangePosts, refreshPosts atomic.Int32
	refreshStarted := make(chan struct{})
	allowRefresh := make(chan struct{})
	var refreshStartedOnce atomic.Bool
	var issuedIDToken string
	tokenServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		grantType := r.Form.Get("grant_type")
		w.Header().Set("Content-Type", "application/json")
		switch grantType {
		case "authorization_code":
			exchangePosts.Add(1)
			if r.Form.Get("client_id") != "oaiapp_fixture" {
				http.Error(w, "unexpected client_id", http.StatusBadRequest)
				return
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"first-access","refresh_token":"first-refresh","expires_in":3600,"scope":%q,"id_token":%q}`,
				sharedopenai.SIWCScope, issuedIDToken)
		case "refresh_token":
			refreshPosts.Add(1)
			if refreshStartedOnce.CompareAndSwap(false, true) {
				close(refreshStarted)
			}
			select {
			case <-allowRefresh:
			case <-r.Context().Done():
				return
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"rotated-access","refresh_token":"rotated-refresh","expires_in":3600,"scope":%q}`,
				sharedopenai.SIWCScope)
		default:
			http.Error(w, "unexpected grant_type", http.StatusBadRequest)
		}
	}))
	t.Cleanup(tokenServer.Close)

	// The production verifier keeps the OpenAI issuer fixed. The transport only
	// redirects its JWKS request to this local fixture; every other request uses
	// the original transport unchanged.
	previousTransport := http.DefaultTransport
	localJWKS, err := url.Parse(tokenServer.URL + "/jwks")
	require.NoError(t, err)
	http.DefaultTransport = integrationRoundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "auth.openai.com" && r.URL.Path == "/.well-known/jwks.json" {
			clone := r.Clone(r.Context())
			clone.URL = localJWKS
			return previousTransport.RoundTrip(clone)
		}
		return previousTransport.RoundTrip(r)
	})
	t.Cleanup(func() { http.DefaultTransport = previousTransport })

	serveJWKS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "fixture-kid",
			"n": base64.RawURLEncoding.EncodeToString(signingKey.PublicKey.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(signingKey.PublicKey.E)).Bytes()),
		}}})
	}))
	t.Cleanup(serveJWKS.Close)
	localJWKS, err = url.Parse(serveJWKS.URL)
	require.NoError(t, err)

	newService := func() *openaiupstream.OpenAIOAuthService {
		svc, provideErr := openaiupstream.ProvideOpenAIOAuthService(
			nil,
			&openaiOAuthService{siwcTokenURL: tokenServer.URL},
			nil,
			sharedopenai.NewRedisSessionStore(rdb),
			nil,
			accountRepo,
			secrets,
			tokenCache,
			settings,
			host,
		)
		require.NoError(t, provideErr)
		t.Cleanup(svc.Stop)
		return svc
	}
	svc1, svc2 := newService(), newService()

	first, err := svc1.GenerateSIWCAuthURLWithRegistration(ctx, nil, "", nil, "")
	require.NoError(t, err)
	authURL, err := url.Parse(first.AuthURL)
	require.NoError(t, err)
	nonce := authURL.Query().Get("nonce")
	state := authURL.Query().Get("state")
	require.NotEmpty(t, nonce)
	require.NotEmpty(t, state)
	require.Equal(t, sharedopenai.SIWCDynamicClientID, authURL.Query().Get("client_id"))

	issuedIDToken = signSIWCFixtureIDToken(t, signingKey, "subject-fixture", "oaiapp_fixture", nonce)
	callback := sharedopenai.SIWCRedirectURI + "?" + url.Values{
		"code": {"fixture-code"}, "state": {state}, "client_id": {"oaiapp_fixture"},
	}.Encode()
	info, err := svc2.ExchangeCode(ctx, &openaiupstream.OpenAIExchangeCodeInput{SessionID: first.SessionID, Code: callback})
	require.NoError(t, err)
	require.Equal(t, "subject-fixture", info.SIWCSubject)
	require.Equal(t, first.RegistrationID, info.SIWCRegistrationID)
	require.Equal(t, int32(1), exchangePosts.Load())

	runtime, err := openaiupstream.NewSIWCRegistrationRuntime(settings, secrets, host)
	require.NoError(t, err)
	record, err := runtime.Load(ctx, first.RegistrationID)
	require.NoError(t, err)
	require.Equal(t, hostID, record.HostID)
	require.Equal(t, "oaiapp_fixture", record.IssuedClientID)
	require.Nil(t, record.AccountID)
	storedValue, err := settings.GetValue(ctx, registrationStorageKey(first.RegistrationID))
	require.NoError(t, err)
	require.NotEmpty(t, storedValue)
	require.False(t, strings.Contains(storedValue, "subject-fixture"), "registration payload must remain encrypted")

	account := &domain.Account{
		Name:        "siwc-runtime-fixture",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Priority:    50,
		Credentials: svc2.BuildAccountCredentials(info),
	}
	require.NoError(t, accountRepo.Create(ctx, account))
	require.Positive(t, account.ID)
	bound, err := accountRepo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "first-refresh", bound.GetCredential("refresh_token"))

	// Bind a second real service instance to the account and force two workers
	// through the Redis lock. The first worker is held at the mock POST so the
	// second worker must observe LockHeld and consume the cached rotated token.
	provider1 := openaiupstream.ProvideOpenAITokenProvider(accountRepo, tokenCache, svc1, refresh.NewOAuthRefreshAPI(accountRepo, tokenCache))
	provider2 := openaiupstream.ProvideOpenAITokenProvider(accountRepo, tokenCache, svc2, refresh.NewOAuthRefreshAPI(accountRepo, tokenCache))
	account1, err := accountRepo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	account2, err := accountRepo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	firstRefreshErr := make(chan error, 1)
	go func() { firstRefreshErr <- provider1.RefreshAfterUnauthorized(ctx, account1) }()
	select {
	case <-refreshStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh POST did not start")
	}
	secondRefreshErr := make(chan error, 1)
	go func() { secondRefreshErr <- provider2.RefreshAfterUnauthorized(ctx, account2) }()
	cacheKey := domain.OpenAITokenCacheKey(account2)
	require.Eventually(t, func() bool { return provider2.SnapshotRuntimeMetrics().LockContention > 0 },
		5*time.Second, 10*time.Millisecond, "second worker must actually observe the shared lock")
	close(allowRefresh)
	require.NoError(t, <-firstRefreshErr)
	require.NoError(t, <-secondRefreshErr)
	require.Equal(t, int32(1), refreshPosts.Load(), "rotating refresh token must be posted once")

	rotated, err := accountRepo.GetByID(ctx, account.ID)
	require.NoError(t, err)
	require.Equal(t, "rotated-access", rotated.GetCredential("access_token"))
	require.Equal(t, "rotated-refresh", rotated.GetCredential("refresh_token"))
	require.NotEmpty(t, rotated.GetCredential("_token_version"))
	require.NotContains(t, rotated.Credentials, "_siwc_refresh")
	gotToken, err := tokenCache.GetAccessToken(ctx, cacheKey)
	require.NoError(t, err)
	require.Equal(t, "rotated-access", gotToken)
}

func registrationStorageKey(registrationID string) string {
	sum := sha256.Sum256([]byte(registrationID))
	return "siwc.registration." + hex.EncodeToString(sum[:])
}

func signSIWCFixtureIDToken(t *testing.T, key *rsa.PrivateKey, subject, clientID, nonce string) string {
	t.Helper()
	now := time.Now()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://auth.openai.com", "sub": subject, "aud": clientID,
		"azp": clientID, "nonce": nonce, "email": "fixture@example.com",
		"iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(),
	})
	token.Header["kid"] = "fixture-kid"
	signed, err := token.SignedString(key)
	require.NoError(t, err)
	return signed
}
