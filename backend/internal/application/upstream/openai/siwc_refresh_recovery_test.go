package openai

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
)

type siwcReviewRoundTripper func(*http.Request) (*http.Response, error)

func (f siwcReviewRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func siwcReviewIdentityHTTPClient(t *testing.T, key *rsa.PrivateKey) *http.Client {
	t.Helper()
	n := base64.RawURLEncoding.EncodeToString(key.PublicKey.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.PublicKey.E)).Bytes())
	document := fmt.Sprintf(`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"recovery","n":%q,"e":%q}]}`, n, e)
	return &http.Client{Transport: siwcReviewRoundTripper(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://auth.openai.com/.well-known/jwks.json" {
			return nil, fmt.Errorf("unexpected JWKS URL %s", req.URL.String())
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(document)), Request: req}, nil
	})}
}

func siwcReviewIDToken(t *testing.T, key *rsa.PrivateKey, issuedAt time.Time) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": "https://auth.openai.com", "aud": "oaiapp_issued", "sub": "subject-siwc",
		"iat": issuedAt.Add(-time.Minute).Unix(), "exp": issuedAt.Add(30 * time.Second).Unix(),
		"email": "siwc@example.com",
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "recovery"
	raw, err := token.SignedString(key)
	require.NoError(t, err)
	return raw
}

func TestSIWCReceiptRecoveryVerifiesIDTokenAtReceivedAt(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	receivedAt := now.Add(-time.Minute)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	account := recoverySIWCAccount()
	rotatedIDToken := siwcReviewIDToken(t, key, receivedAt)
	receipt := siwcRefreshReceipt{
		AccountID: account.ID, OperationID: "receipt-recovery", Fingerprint: siwcGrantFingerprint(account),
		ReceivedAt: receivedAt, Token: &openai.TokenResponse{
			AccessToken: "rotated-access", RefreshToken: "rotated-refresh", IDToken: rotatedIDToken,
			ExpiresIn: 3600, Scope: openai.SIWCScope, ScopePresent: true,
		},
	}
	secrets := &siwcJournalEncryptor{}
	encodedBytes, err := json.Marshal(receipt)
	require.NoError(t, err)
	ciphertext, err := secrets.Encrypt(string(encodedBytes))
	require.NoError(t, err)
	account.Credentials[siwcRefreshJournalKey] = siwcRefreshJournal{OperationID: receipt.OperationID, Fingerprint: receipt.Fingerprint, State: "receipt", Receipt: ciphertext}
	repo := newSIWCJournalRepo(account)
	service := NewOpenAIOAuthService(nil, &blockingSIWCRefreshClient{})
	service.SetSIWCIdentityVerifier(openai.NewSIWCIdentityVerifierWithHTTPClient(siwcReviewIdentityHTTPClient(t, key)))
	service.SetSIWCRefreshStorage(repo, secrets, nil)
	t.Cleanup(service.Stop)

	result, err := service.RefreshAccountToken(context.Background(), cloneSIWCJournalAccount(account))
	require.NoError(t, err)
	require.Equal(t, "rotated-refresh", result.RefreshToken)
	require.Equal(t, "rotated-refresh", repo.snapshot().GetCredential("refresh_token"))
}
