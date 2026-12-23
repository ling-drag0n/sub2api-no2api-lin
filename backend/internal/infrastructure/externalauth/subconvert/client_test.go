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
