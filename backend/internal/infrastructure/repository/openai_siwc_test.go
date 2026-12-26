package repository

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
)

func TestSIWCTokenHTTPExchangeAndRefresh(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	jwtToken := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://auth.openai.com", "aud": "oaiapp_issued", "sub": "subject",
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})
	jwtToken.Header["kid"] = "test-kid"
	token, err := jwtToken.SignedString(key)
	require.NoError(t, err)
	jwks := map[string]any{"keys": []map[string]any{{
		"kid": "test-kid", "kty": "RSA", "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
	}}}
	jwksJSON, err := json.Marshal(jwks)
	require.NoError(t, err)
	var forms []url.Values
	server := newLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jwks" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(jwksJSON)
			return
		}
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/api/accounts/oauth/token", r.URL.Path)
		require.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))
		require.Equal(t, "application/json", r.Header.Get("Accept"))
		require.NoError(t, r.ParseForm())
		forms = append(forms, r.PostForm)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"at","refresh_token":"rt","id_token":%q,"scope":%q,"expires_in":3600}`, token, openai.SIWCScope)
	}))
	defer server.Close()
	client := &openaiOAuthService{tokenURL: server.URL + "/legacy-must-not-be-used", siwcTokenURL: server.URL + "/api/accounts/oauth/token", siwcJWKSURL: server.URL + "/jwks"}
	_, err = client.ExchangeSIWCCode(context.Background(), "code", "verifier", openai.SIWCRedirectURI, "", "oaiapp_issued")
	require.NoError(t, err)
	_, err = client.RefreshSIWCToken(context.Background(), "rt", "", "oaiapp_issued")
	require.NoError(t, err)
	require.Len(t, forms, 2)
	require.Equal(t, "authorization_code", forms[0].Get("grant_type"))
	require.Equal(t, "code", forms[0].Get("code"))
	require.Equal(t, "verifier", forms[0].Get("code_verifier"))
	require.Equal(t, openai.SIWCRedirectURI, forms[0].Get("redirect_uri"))
	require.Equal(t, "refresh_token", forms[1].Get("grant_type"))
	for _, form := range forms {
		require.Equal(t, "oaiapp_issued", form.Get("client_id"))
		require.Equal(t, openai.SIWCResource, form.Get("resource"))
		require.Empty(t, form.Get("scope"))
	}
}

func TestSIWCRefreshPreservesPermanentErrorCodeWithoutTokenBody(t *testing.T) {
	server := newLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":"invalid_grant","message":"sensitive-token-body"}}`)
	}))
	defer server.Close()
	client := &openaiOAuthService{siwcTokenURL: server.URL}
	_, err := client.RefreshSIWCToken(context.Background(), "rt", "", "oaiapp_issued")
	require.Error(t, err)
	require.Contains(t, err.Error(), "invalid_grant")
	require.NotContains(t, err.Error(), "sensitive-token-body")
}

func TestSIWCRefreshAllowsOmittedScopeAtHTTPBoundary(t *testing.T) {
	server := newLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		require.Equal(t, "refresh_token", r.PostForm.Get("grant_type"))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"access_token":"at","refresh_token":"rt","expires_in":3600}`)
	}))
	defer server.Close()
	client := &openaiOAuthService{siwcTokenURL: server.URL}
	_, err := client.RefreshSIWCToken(context.Background(), "rt", "", "oaiapp_issued")
	require.NoError(t, err)
}

func TestSIWCRequestContextFailureIsMarkedNotSent(t *testing.T) {
	client := &openaiOAuthService{siwcTokenURL: "http://127.0.0.1:1/never"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.RefreshSIWCToken(ctx, "rt", "", "oaiapp_issued")
	var notSent *openai.SIWCRequestNotSentError
	require.ErrorAs(t, err, &notSent)
	require.True(t, errors.Is(err, context.Canceled))
}
