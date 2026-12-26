//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSIWCApplyRequiresSessionVersionAndRejectsLateGrant(t *testing.T) {
	for _, test := range []struct {
		name    string
		version *int64
		status  int
	}{
		{name: "missing session version", status: http.StatusBadRequest},
		{name: "older authorization", version: func() *int64 { value := int64(10); return &value }(), status: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			credentials := map[string]any{
				"auth_mode": "siwc", "access_token": "current-at", "refresh_token": "current-rt", "id_token": "id",
				"client_id": "oaiapp_issued", "siwc_subject": "subject", "siwc_host_id": "host", "_token_version": int64(11),
				"scope": sharedopenai.SIWCScope, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			}
			admin := newStubAdminService()
			admin.getAccountResult = &service.Account{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Credentials: credentials}
			oauth := openaiupstream.NewOpenAIOAuthService(nil, nil)
			t.Cleanup(oauth.Stop)
			handler := &AccountHandler{adminService: admin, openaiOAuthService: oauth}
			router := gin.New()
			router.POST("/accounts/:id/apply-oauth-credentials", handler.ApplyOAuthCredentials)
			incoming := make(map[string]any, len(credentials))
			for key, value := range credentials {
				incoming[key] = value
			}
			incoming["access_token"], incoming["refresh_token"] = "late-at", "late-rt"
			body, err := json.Marshal(ApplyOAuthCredentialsRequest{Type: "oauth", Credentials: incoming, ExpectedTokenVersion: test.version})
			require.NoError(t, err)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/accounts/1/apply-oauth-credentials", strings.NewReader(string(body)))
			request.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(recorder, request)
			require.Equal(t, test.status, recorder.Code, recorder.Body.String())
			require.Zero(t, admin.updateAccountCalls, "SIWC must not fall back to an unconditional account update")
		})
	}
}
