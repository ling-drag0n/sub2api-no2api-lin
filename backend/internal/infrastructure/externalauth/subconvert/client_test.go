package subconvert

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/stretchr/testify/require"
)

func testSettings(endpointURL string, allowPrivate bool) authguard.StoredSettings {
	return authguard.StoredSettings{Settings: authguard.Settings{
		EndpointURL:  endpointURL,
		AllowPrivate: allowPrivate,
	}}
}

func testSIWCLogin() authguard.Login {
	redirect := "http://127.0.0.1:1455/auth/callback"
	query := url.Values{
		"client_id":             {"dynamic_agent_client"},
		"agent_name_hint":       {"Sub2API"},
		"ext_agent_host_id":     {"urn:uuid:423e4567-e89b-42d3-a456-426614174000"},
		"response_type":         {"code"},
		"redirect_uri":          {redirect},
		"resource":              {authguard.SIWCResource},
		"scope":                 {"openid profile email offline_access resource.invoke " + authguard.SIWCRequiredScope},
		"state":                 {"state-token-123456"},
		"nonce":                 {"nonce-token-123456"},
		"code_challenge":        {"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijkno0123456789_-"[:43]},
		"code_challenge_method": {"S256"},
	}
	return authguard.Login{
		Email:        "user@example.com",
		Password:     "password",
		TOTPSecret:   "JBSWY3DPEHPK3PXP",
		OAuthProfile: authguard.OAuthProfileSIWC,
		SIWCSession: &authguard.SIWCSession{
			SessionID:        "session-1",
			AuthorizationURL: authguard.SIWCAuthorizationURL + "?" + query.Encode(),
			RedirectURI:      redirect,
		},
	}
}

func TestClientSIWCUsesBoundSessionAndReturnsCallbackOnly(t *testing.T) {
	login := testSIWCLogin()
	login.InboxURL = "https://mail.example.test/inbox"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "password_2fa", request["auth_mode"])
		require.Equal(t, login.InboxURL, request["inbox_url"])
		require.Equal(t, "oauth", request["authorization_mode"])
		require.Equal(t, "siwc", request["oauth_profile"])
		require.Equal(t, "callback", request["result_mode"])
		session, ok := request["oauth_session"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, login.SIWCSession.SessionID, session["session_id"])
		require.Equal(t, login.SIWCSession.AuthorizationURL, session["authorization_url"])
		require.Equal(t, login.SIWCSession.RedirectURI, session["redirect_uri"])
		require.NotContains(t, request, "verifier")
		require.NotContains(t, request, "token_endpoint")
		_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"callback_ready","oauth_profile":"siwc","result_mode":"callback","session_id":"session-1","callback_url":"http://127.0.0.1:1455/auth/callback?code=code-token&state=state-token-123456&client_id=oaiapp_issued"}}`+"\n")
	}))
	defer server.Close()

	result, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "service-key", login)
	require.NoError(t, err)
	require.Equal(t, authguard.OAuthProfileSIWC, result.OAuthProfile)
	require.Equal(t, "session-1", result.SessionID)
	require.Equal(t, "http://127.0.0.1:1455/auth/callback?code=code-token&state=state-token-123456&client_id=oaiapp_issued", result.CallbackURL)
	require.Nil(t, result.Credentials)
}

func TestClientSIWCRejectsInvalidSessionBeforeNetwork(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()

	tests := []struct {
		name   string
		mutate func(*authguard.Login)
	}{
		{"missing session", func(login *authguard.Login) { login.SIWCSession = nil }},
		{"evil authorization URL", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL = "https://evil.example/api/accounts/authorize"
		}},
		{"missing resource", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL = strings.Replace(login.SIWCSession.AuthorizationURL, "resource=https%3A%2F%2Fapi.openai.com%2Fv1&", "", 1)
		}},
		{"missing scope", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL = strings.Replace(login.SIWCSession.AuthorizationURL, "scope=openid+profile+email+offline_access+resource.invoke+chatgpt.tokens.use.direct", "scope=openid+profile", 1)
		}},
		{"missing state", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL = strings.Replace(login.SIWCSession.AuthorizationURL, "&state=state-token-123456", "", 1)
		}},
		{"missing nonce", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL = strings.Replace(login.SIWCSession.AuthorizationURL, "&nonce=nonce-token-123456", "", 1)
		}},
		{"missing PKCE", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL = strings.Replace(login.SIWCSession.AuthorizationURL, "&code_challenge=ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijkno0123", "", 1)
		}},
		{"duplicate state", func(login *authguard.Login) {
			login.SIWCSession.AuthorizationURL += "&state=other"
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			login := testSIWCLogin()
			test.mutate(&login)
			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", login)
			require.ErrorIs(t, err, errResponseInvalid)
		})
	}
	require.Zero(t, calls.Load())
}

func TestClientSIWCRejectsMismatchedCallbackWithoutFetchingIt(t *testing.T) {
	login := testSIWCLogin()
	var externalCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalCalls.Add(1)
		_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"callback_ready","oauth_profile":"siwc","result_mode":"callback","session_id":"session-other","callback_url":"http://127.0.0.1:1455/auth/callback?code=code-token&state=wrong"}}`+"\n")
	}))
	defer server.Close()

	_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", login)
	require.ErrorIs(t, err, errResponseInvalid)
	require.Equal(t, int32(1), externalCalls.Load())
}

func TestClientSIWCDoesNotAcceptCompletedTokens(t *testing.T) {
	login := testSIWCLogin()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"completed","oauth_profile":"siwc","result_mode":"callback","session_id":"session-1","credential":{"type":"siwc","access_token":"at","refresh_token":"rt","id_token":"id"}}}`+"\n")
	}))
	defer server.Close()
	_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", login)
	require.ErrorIs(t, err, errResponseInvalid)
}

func TestClientSIWCRejectsTokenFieldsInsideCallbackEnvelope(t *testing.T) {
	for _, field := range []string{"access_token", "refresh_token", "id_token", "codex", "web_session"} {
		t.Run(field, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"callback_ready","oauth_profile":"siwc","result_mode":"callback","session_id":"session-1","callback_url":"http://127.0.0.1:1455/auth/callback?code=code-token&state=state-token-123456&client_id=oaiapp_issued","nested":{"`+field+`":"secret"}}}`+"\n")
			}))
			defer server.Close()
			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", testSIWCLogin())
			require.ErrorIs(t, err, errResponseInvalid)
		})
	}
}

func TestClientSIWCRequiresCallbackEnvelopeFields(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload string
	}{
		{"missing callback", `{"type":"result","payload":{"status":"callback_ready","oauth_profile":"siwc","result_mode":"callback","session_id":"session-1"}}`},
		{"missing profile", `{"type":"result","payload":{"status":"callback_ready","result_mode":"callback","session_id":"session-1","callback_url":"http://127.0.0.1:1455/auth/callback?code=code-token&state=state-token"}}`},
		{"missing result mode", `{"type":"result","payload":{"status":"callback_ready","oauth_profile":"siwc","session_id":"session-1","callback_url":"http://127.0.0.1:1455/auth/callback?code=code-token&state=state-token"}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, test.payload+"\n")
			}))
			defer server.Close()
			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", testSIWCLogin())
			require.ErrorIs(t, err, errResponseInvalid)
		})
	}
}

func TestClientSIWCSensitiveJSONCannotInjectSession(t *testing.T) {
	var login authguard.Login
	require.NoError(t, json.Unmarshal([]byte(`{"oauth_profile":"siwc","siwc_session":{"session_id":"forged","authorization_url":"https://evil.example","redirect_uri":"http://127.0.0.1:1/callback"}}`), &login))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("request must be rejected before network")
	}))
	defer server.Close()
	_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", login)
	require.ErrorIs(t, err, errResponseInvalid)
}

func TestClientAuthorizesThroughNativeReloginNDJSON(t *testing.T) {
	var seenKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKey = r.Header.Get("X-Authorization-Service-Key")
		require.Equal(t, sessionClientID, r.Header.Get("X-Session-Studio-Client"))
		require.Equal(t, "/api/v1/relogin", r.URL.Path)
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "application/x-ndjson", r.Header.Get("Accept"))
		require.Empty(t, r.Cookies())

		var request map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "start", request["action"])
		require.Equal(t, "password_2fa", request["auth_mode"])
		require.Equal(t, "oauth", request["authorization_mode"])
		require.Equal(t, "user@example.com", request["email"])
		require.Equal(t, "password", request["password"])
		require.Equal(t, "JBSWY3DPEHPK3PXP", request["mfa_secret"])
		require.Equal(t, "workspace-1", request["account_id"])
		require.NotContains(t, request, "oauth_profile")
		require.NotContains(t, request, "result_mode")
		require.NotContains(t, request, "oauth_session")

		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"progress","stage":"login"}`+"\n")
		_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"completed","authorization_mode":"oauth","credential":{"type":"codex","access_token":"at","refresh_token":"rt","id_token":"id","chatgpt_account_id":"workspace-1"}}}`+"\n")
		_, _ = io.WriteString(w, `{"type":"progress","stage":"should-not-be-read"}`+"\n")
	}))
	defer server.Close()

	result, err := NewClient().Authorize(context.Background(), testSettings(server.URL+"/api/v1/relogin", true), "service-key", authguard.Login{
		Email: "user@example.com", Password: "password", TOTPSecret: "JBSWY3DPEHPK3PXP",
		ExpectedWorkspaceID: "workspace-1",
	})
	require.NoError(t, err)
	require.Equal(t, "at", result.Credentials["access_token"])
	require.Equal(t, "id", result.Credentials["id_token"])
	require.NotContains(t, result.Credentials, "chatgpt_account_id", "identity metadata is derived from the checked OAuth result, not copied as an account patch")
	require.Equal(t, "service-key", seenKey)
}

func TestClientSendsLoginModeAndInboxURL(t *testing.T) {
	tests := []struct {
		name          string
		siwc          bool
		authMode      string
		password      string
		totpSecret    string
		inboxURL      string
		wantMode      string
		wantPassword  bool
		wantMFASecret bool
	}{
		{
			name:          "codex password and totp",
			password:      "password",
			totpSecret:    "JBSWY3DPEHPK3PXP",
			inboxURL:      "https://mail.example.test/inbox",
			wantMode:      "password_2fa",
			wantPassword:  true,
			wantMFASecret: true,
		},
		{
			name:         "codex password",
			password:     "password",
			wantMode:     "password",
			wantPassword: true,
		},
		{
			name:         "codex password with inbox",
			password:     "password",
			inboxURL:     "https://mail.example.test/inbox",
			wantMode:     "password",
			wantPassword: true,
		},
		{
			name:       "codex email otp clears password fields",
			authMode:   "email_otp",
			password:   "password",
			totpSecret: "JBSWY3DPEHPK3PXP",
			inboxURL:   "https://mail.example.test/inbox",
			wantMode:   "email_otp",
		},
		{
			name:          "siwc password and totp",
			siwc:          true,
			password:      "password",
			totpSecret:    "JBSWY3DPEHPK3PXP",
			inboxURL:      "https://mail.example.test/inbox",
			wantMode:      "password_2fa",
			wantPassword:  true,
			wantMFASecret: true,
		},
		{
			name:         "siwc password",
			siwc:         true,
			password:     "password",
			wantMode:     "password",
			wantPassword: true,
		},
		{
			name:         "siwc password with inbox",
			siwc:         true,
			password:     "password",
			inboxURL:     "https://mail.example.test/inbox",
			wantMode:     "password",
			wantPassword: true,
		},
		{
			name:       "siwc email otp clears password fields",
			siwc:       true,
			authMode:   "email_otp",
			password:   "password",
			totpSecret: "JBSWY3DPEHPK3PXP",
			inboxURL:   "https://mail.example.test/inbox",
			wantMode:   "email_otp",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			login := authguard.Login{
				Email:               "user@example.com",
				AuthMode:            test.authMode,
				Password:            test.password,
				TOTPSecret:          test.totpSecret,
				InboxURL:            test.inboxURL,
				ExpectedWorkspaceID: "workspace-1",
			}
			if test.siwc {
				login = testSIWCLogin()
				login.AuthMode = test.authMode
				login.Password = test.password
				login.TOTPSecret = test.totpSecret
				login.InboxURL = test.inboxURL
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request map[string]any
				require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
				require.Equal(t, "start", request["action"])
				require.Equal(t, test.wantMode, request["auth_mode"])
				if test.wantPassword {
					require.Equal(t, "password", request["password"])
				} else {
					require.NotContains(t, request, "password")
				}
				if test.wantMFASecret {
					require.Equal(t, "JBSWY3DPEHPK3PXP", request["mfa_secret"])
				} else {
					require.NotContains(t, request, "mfa_secret")
				}
				if test.inboxURL != "" {
					require.Equal(t, test.inboxURL, request["inbox_url"])
				} else {
					require.NotContains(t, request, "inbox_url")
				}
				require.Equal(t, "oauth", request["authorization_mode"])
				w.Header().Set("Content-Type", "application/x-ndjson")
				if test.siwc {
					require.Equal(t, "siwc", request["oauth_profile"])
					require.Equal(t, "callback", request["result_mode"])
					session, ok := request["oauth_session"].(map[string]any)
					require.True(t, ok)
					require.Equal(t, login.SIWCSession.SessionID, session["session_id"])
					require.Equal(t, login.SIWCSession.AuthorizationURL, session["authorization_url"])
					require.Equal(t, login.SIWCSession.RedirectURI, session["redirect_uri"])
					_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"callback_ready","oauth_profile":"siwc","result_mode":"callback","session_id":"session-1","callback_url":"http://127.0.0.1:1455/auth/callback?code=code-token&state=state-token-123456&client_id=oaiapp_issued"}}`+"\n")
					return
				}
				require.NotContains(t, request, "oauth_profile")
				require.NotContains(t, request, "result_mode")
				require.NotContains(t, request, "oauth_session")
				_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"completed","authorization_mode":"oauth","credential":{"type":"codex","access_token":"at","refresh_token":"rt","id_token":"id"}}}`+"\n")
			}))
			defer server.Close()

			result, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", login)
			require.NoError(t, err)
			if test.siwc {
				require.Equal(t, authguard.OAuthProfileSIWC, result.OAuthProfile)
				require.Equal(t, "session-1", result.SessionID)
				require.Nil(t, result.Credentials)
				return
			}
			require.Equal(t, "at", result.Credentials["access_token"])
		})
	}
}

func TestClientNormalizesEndpointTrailingSlash(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v1/relogin", r.URL.Path)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"completed","authorization_mode":"oauth","credential":{"type":"codex","access_token":"at","refresh_token":"rt","id_token":"id"}}}`+"\n")
	}))
	defer server.Close()

	result, err := NewClient().Authorize(context.Background(), testSettings(server.URL+"/api/v1/relogin/", true), "key", authguard.Login{})
	require.NoError(t, err)
	require.Equal(t, "at", result.Credentials["access_token"])
}

func TestClientMapsChallengeAndRetryableErrors(t *testing.T) {
	tests := []struct {
		name       string
		payload    string
		wantReason string
		retryable  bool
	}{
		{"challenge", `{"type":"result","payload":{"status":"challenge_required"}}`, "additional_verification", false},
		{"security verification", `{"type":"result","payload":{"status":"failed","error":{"code":"security_challenge_required","retryable":true}}}`, "additional_verification", false},
		{"interaction required", `{"type":"result","payload":{"status":"failed","error":{"code":"interaction_required","retryable":true}}}`, "additional_verification", false},
		{"SIWC interaction required", `{"type":"result","payload":{"status":"failed","error":{"code":"SIWC_INTERACTION_REQUIRED","retryable":true}}}`, "additional_verification", false},
		{"busy", `{"type":"result","payload":{"status":"failed","error":{"code":"external_busy","retryable":true}}}`, "external_busy", true},
		{"terminal relogin failure is retryable", `{"type":"result","payload":{"status":"failed","error":{"code":"relogin_failed"}}}`, "authorization_failed", true},
		{"native relogin failure flag", `{"type":"result","payload":{"status":"failed","error":{"code":"relogin_failed","retryable":false}}}`, "authorization_failed", true},
		{"task timeout is retryable", `{"type":"result","payload":{"status":"failed","error":{"code":"task_timeout"}}}`, "upstream_unavailable", true},
		{"explicit retryable failure", `{"type":"result","payload":{"status":"failed","error":{"code":"authorization_failed","retryable":true}}}`, "authorization_failed", true},
		{"explicit terminal failure", `{"type":"result","payload":{"status":"failed","error":{"code":"authorization_failed","retryable":false}}}`, "authorization_failed", false},
		{"failed", `{"type":"result","payload":{"status":"failed","error":{"code":"invalid_credentials","retryable":true}}}`, "invalid_credentials", false},
		{"disabled", `{"type":"result","payload":{"status":"failed","error":{"code":"account_disabled","retryable":true}}}`, "account_disabled", false},
		{"workspace deactivated", `{"type":"result","payload":{"status":"failed","error":{"code":"workspace_deactivated","retryable":true}}}`, "workspace_deactivated", false},
		{"unknown error", `{"type":"result","payload":{"status":"failed","error":{"code":"unknown_secret_canary","retryable":true}}}`, "authorization_failed", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, test.payload+"\n")
			}))
			defer server.Close()
			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{
				Email: "user@example.com", Password: "password", TOTPSecret: "JBSWY3DPEHPK3PXP",
			})
			var classified *authguard.ExternalError
			require.ErrorAs(t, err, &classified)
			require.Equal(t, test.wantReason, classified.Reason)
			require.Equal(t, test.retryable, classified.Retryable)
		})
	}
}

func TestClientMapsInteractionRequiredHTTPError(t *testing.T) {
	for _, code := range []string{"interaction_required", "SIWC_INTERACTION_REQUIRED"} {
		t.Run(code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{"code": code, "retryable": true},
				})
			}))
			defer server.Close()

			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{})
			var classified *authguard.ExternalError
			require.ErrorAs(t, err, &classified)
			require.Equal(t, "additional_verification", classified.Reason)
			require.False(t, classified.Retryable)
		})
	}
}

func TestClientMapsChallengeTypesAndStoresExpiration(t *testing.T) {
	tests := []struct {
		challengeType string
		wantReason    string
	}{
		{"email_otp", "email_otp_required"},
		{"phone_number", "phone_number_required"},
		{"phone_otp", "phone_otp_required"},
		{"unknown_type", "additional_verification"},
	}
	for _, test := range tests {
		t.Run(test.challengeType, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"challenge_required","challenge":{"id":"challenge-opaque","type":"`+test.challengeType+`","expires_in":600}}}`+"\n")
			}))
			defer server.Close()

			started := time.Now().UTC()
			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{})
			var classified *authguard.ExternalError
			require.ErrorAs(t, err, &classified)
			require.Equal(t, test.wantReason, classified.Reason)
			require.NotContains(t, err.Error(), "challenge-opaque")
			require.NotNil(t, classified.Challenge)
			require.Equal(t, "challenge-opaque", classified.Challenge.ID)
			require.WithinDuration(t, started.Add(600*time.Second), classified.Challenge.ExpiresAt, 2*time.Second)
		})
	}
}

func TestClientDoesNotCreateChallengeHandleWithoutUsableIDOrTTL(t *testing.T) {
	tests := []struct {
		name      string
		challenge string
	}{
		{"missing id", `{"type":"result","payload":{"status":"challenge_required","challenge":{"type":"email_otp","expires_in":600}}}`},
		{"empty id", `{"type":"result","payload":{"status":"challenge_required","challenge":{"id":"","type":"email_otp","expires_in":600}}}`},
		{"zero ttl", `{"type":"result","payload":{"status":"challenge_required","challenge":{"id":"challenge-opaque","type":"email_otp","expires_in":0}}}`},
		{"negative ttl", `{"type":"result","payload":{"status":"challenge_required","challenge":{"id":"challenge-opaque","type":"email_otp","expires_in":-1}}}`},
		{"unreasonably long ttl", `{"type":"result","payload":{"status":"challenge_required","challenge":{"id":"challenge-opaque","type":"email_otp","expires_in":86401}}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, test.challenge+"\n")
			}))
			defer server.Close()

			_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{})
			var classified *authguard.ExternalError
			require.ErrorAs(t, err, &classified)
			require.Equal(t, "email_otp_required", classified.Reason)
			require.Nil(t, classified.Challenge)
			require.NotContains(t, err.Error(), "challenge-opaque")
		})
	}
}

func TestClientCancelUsesOnlyChallengeIDAndAcceptsTerminalStates(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/api/v1/relogin", r.URL.Path)
		require.Equal(t, "application/x-ndjson", r.Header.Get("Accept"))
		require.Equal(t, "key", r.Header.Get("X-Authorization-Service-Key"))
		require.Equal(t, sessionClientID, r.Header.Get("X-Session-Studio-Client"))
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		require.Equal(t, map[string]any{"action": "cancel", "challenge_id": "challenge-opaque"}, body)
		require.NotContains(t, body, "password")
		require.NotContains(t, body, "mfa_secret")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "cancelled"})
	}))
	defer server.Close()

	err := NewClient().Cancel(context.Background(), testSettings(server.URL+"/api/v1/relogin", true), "key", "challenge-opaque")
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
}

func TestClientCancelTreatsExpiredAndAlreadyTerminalAsComplete(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"expired", http.StatusGone, `{"status":"failed","error":{"code":"challenge_expired","message":"opaque"}}`},
		{"already completed", http.StatusConflict, `{"status":"failed","error":{"code":"already_completed","message":"opaque"}}`},
		{"already terminal", http.StatusConflict, `{"status":"failed","error":{"code":"already_terminal","message":"opaque"}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			err := NewClient().Cancel(context.Background(), testSettings(server.URL, true), "key", "challenge-opaque")
			require.NoError(t, err)
		})
	}
}

func TestClientCancelAcceptsLegacyTopLevelTerminalCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		_, _ = io.WriteString(w, `{"code":"challenge_expired"}`)
	}))
	defer server.Close()

	err := NewClient().Cancel(context.Background(), testSettings(server.URL, true), "key", "challenge-opaque")
	require.NoError(t, err)
}

func TestClientCancelRejectsUnknownFailureAndFixedTransportFailures(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		body       string
		wantReason string
	}{
		{"unknown status", http.StatusOK, `{"status":"pending"}`, ""},
		{"unknown conflict", http.StatusConflict, `{"code":"not_terminal"}`, ""},
		{"unauthorized", http.StatusUnauthorized, `secret-body`, "service_key_invalid"},
		{"forbidden", http.StatusForbidden, `secret-body`, "service_key_invalid"},
		{"server failure", http.StatusBadGateway, `secret-body`, "service_unavailable"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			defer server.Close()
			err := NewClient().Cancel(context.Background(), testSettings(server.URL, true), "key", "challenge-opaque")
			require.Error(t, err)
			require.NotContains(t, err.Error(), "secret-body")
			if test.wantReason != "" {
				var classified *authguard.ExternalError
				require.ErrorAs(t, err, &classified)
				require.Equal(t, test.wantReason, classified.Reason)
			}
		})
	}
}

func TestClientCancelRequiresChallengeID(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
	}))
	defer server.Close()

	err := NewClient().Cancel(context.Background(), testSettings(server.URL, true), "key", "")
	require.ErrorIs(t, err, errInvalidChallenge)
	require.Zero(t, calls.Load())
}

func TestClientAuthorizeContextCancellationReachesServer(t *testing.T) {
	started := make(chan struct{})
	requestDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_ = r.Body.Close()
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"type":"progress","stage":"waiting"}`+"\n")
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		close(started)
		<-r.Context().Done()
		close(requestDone)
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	result := make(chan error, 1)
	go func() {
		_, err := NewClient().Authorize(ctx, testSettings(server.URL, true), "key", authguard.Login{})
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive authorize request")
	}
	cancel()
	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("server request context was not cancelled")
	}
	select {
	case err := <-result:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("authorize did not return after context cancellation")
	}
}

func TestClientRejectsIncompleteResultAndOversizedLine(t *testing.T) {
	for _, payload := range []string{
		`{"type":"result","payload":{"status":"completed","authorization_mode":"oauth","credential":{"type":"codex","access_token":"at","refresh_token":"rt"}}}`,
		`{"type":"result","payload":{"status":"completed","authorization_mode":"oauth","credential":{"type":"codex","access_token":"at","refresh_token":"rt","id_token":""}}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, payload+"\n")
		}))
		_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{
			Email: "user@example.com", Password: "password", TOTPSecret: "JBSWY3DPEHPK3PXP",
		})
		server.Close()
		require.ErrorIs(t, err, errResultIncomplete)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"type":"progress","payload":"`+strings.Repeat("x", maxNDJSONLineBytes)+`"}`+"\n")
	}))
	defer server.Close()
	_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{
		Email: "user@example.com", Password: "password", TOTPSecret: "JBSWY3DPEHPK3PXP",
	})
	require.ErrorIs(t, err, errResponseTooBig)

	total := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 6 {
			_, _ = io.WriteString(w, `{"type":"progress","payload":"`+strings.Repeat("x", 200<<10)+`"}`+"\n")
		}
	}))
	defer total.Close()
	_, err = NewClient().Authorize(context.Background(), testSettings(total.URL, true), "key", authguard.Login{
		Email: "user@example.com", Password: "password", TOTPSecret: "JBSWY3DPEHPK3PXP",
	})
	require.ErrorIs(t, err, errResponseTooBig)
}

func TestClientDoesNotExposeRemoteBodyOrKeyInErrors(t *testing.T) {
	const key = "service-key-secret"
	const body = "password=secret-password totp=secret-totp"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()

	_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), key, authguard.Login{
		Email: "user@example.com", Password: "password", TOTPSecret: "JBSWY3DPEHPK3PXP",
	})
	require.Error(t, err)
	require.NotContains(t, err.Error(), key)
	require.NotContains(t, err.Error(), body)
}

func TestClientMapsNestedHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "failed",
			"error": map[string]any{
				"code": "external_busy", "retryable": true, "message": "secret-canary",
			},
		})
	}))
	defer server.Close()

	_, err := NewClient().Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{})
	var classified *authguard.ExternalError
	require.ErrorAs(t, err, &classified)
	require.Equal(t, "external_busy", classified.Reason)
	require.True(t, classified.Retryable)
	require.NotContains(t, err.Error(), "secret-canary")
}

func TestClientMapsNativeRouteErrorWithoutReadingErrorText(t *testing.T) {
	err := responseError(http.StatusConflict, []byte(`{"code":"external_busy","error":"secret-canary"}`))
	var classified *authguard.ExternalError
	require.ErrorAs(t, err, &classified)
	require.Equal(t, "external_busy", classified.Reason)
	require.True(t, classified.Retryable)
	require.NotContains(t, err.Error(), "secret-canary")
}

func TestClientRejectsRedirectAndUnsafeEndpoints(t *testing.T) {
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer redirectTarget.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
	}))
	defer redirect.Close()

	_, err := NewClient().Authorize(context.Background(), testSettings(redirect.URL, true), "key", authguard.Login{})
	require.ErrorIs(t, err, errRedirect)

	for _, raw := range []string{
		"http://127.0.0.1:8080",
		"http://8.8.8.8:8080",
		"https://127.0.0.1:8080/path",
		"https://user:password@example.test",
		"https://example.test?key=secret",
		"https://example.test#fragment",
		"https://example.test/a\\b",
	} {
		_, err := NewClient().Authorize(context.Background(), testSettings(raw, false), "key", authguard.Login{})
		require.ErrorIs(t, err, errInvalidEndpoint, raw)
	}
}

func TestClientValidatesEveryResolvedAddressBeforeDial(t *testing.T) {
	var dialed atomic.Int32
	client := NewClient()
	client.resolver = staticResolver{records: []net.IPAddr{
		{IP: net.ParseIP("8.8.8.8")},
		{IP: net.ParseIP("169.254.169.254")},
	}}
	client.dial = func(context.Context, string, string) (net.Conn, error) {
		dialed.Add(1)
		return nil, errors.New("dial should not happen")
	}
	_, err := client.Authorize(context.Background(), testSettings("http://service.example:8080", true), "key", authguard.Login{})
	var classified *authguard.ExternalError
	require.ErrorAs(t, err, &classified)
	require.Equal(t, "service_unavailable", classified.Reason)
	require.Zero(t, dialed.Load())
}

func TestClientUsesVerifiedTLSWithoutSkippingCertificateChecks(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"type":"result","payload":{"status":"completed","authorization_mode":"oauth","credential":{"type":"codex","access_token":"at","refresh_token":"rt","id_token":"id"}}}`+"\n")
	}))
	defer server.Close()
	certificate := server.Certificate()
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	client := NewClient()
	client.tlsConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	result, err := client.Authorize(context.Background(), testSettings(server.URL, true), "key", authguard.Login{})
	require.NoError(t, err)
	require.Equal(t, "at", result.Credentials["access_token"])
}

type staticResolver struct {
	records []net.IPAddr
}

func (r staticResolver) LookupIPAddr(context.Context, string) ([]net.IPAddr, error) {
	return append([]net.IPAddr(nil), r.records...), nil
}
