//go:build unit

package admin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type oauthQualityStub struct {
	*stubAdminService
	cleared, invalidated *service.Account
	clearErr, cacheErr   error
}

func (s *oauthQualityStub) ClearAccountError(_ context.Context, id int64) (*service.Account, error) {
	if s.clearErr != nil {
		return nil, s.clearErr
	}
	s.cleared = &service.Account{ID: id, Type: service.AccountTypeOAuth, Platform: service.PlatformOpenAI, Status: service.StatusActive}
	return s.cleared, nil
}

func (s *oauthQualityStub) InvalidateToken(_ context.Context, account *service.Account) error {
	s.invalidated = account
	return s.cacheErr
}

func TestApplyOAuthCredentialsSchedulesQualityProbe(t *testing.T) {
	const valid = `{"type":"oauth","credentials":{"access_token":"new-token"}}`
	for _, tc := range []struct {
		name, body                  string
		saveErr, clearErr, cacheErr error
		replay                      bool
		status                      int
		wantProbe                   bool
	}{
		{name: "uses cleared account once", body: valid, status: http.StatusOK, wantProbe: true},
		{name: "same grant submitted twice", body: valid, replay: true, status: http.StatusOK},
		{name: "empty credentials", body: `{"type":"oauth","credentials":{}}`, status: http.StatusBadRequest},
		{name: "save failed", body: valid, saveErr: errors.New("save failed"), status: http.StatusInternalServerError},
		{name: "clear failed", body: valid, clearErr: errors.New("clear failed"), status: http.StatusOK},
		{name: "invalidation failed", body: valid, cacheErr: errors.New("cache failed"), status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &oauthQualityStub{stubAdminService: newStubAdminService(), clearErr: tc.clearErr, cacheErr: tc.cacheErr}
			svc.getAccountResult = &service.Account{ID: 1, Type: service.AccountTypeOAuth, Platform: service.PlatformOpenAI}
			if tc.replay {
				svc.getAccountResult.Credentials = map[string]any{"access_token": "new-token", "_token_version": int64(42)}
			}
			svc.updateAccountErr = tc.saveErr
			handler := &AccountHandler{adminService: svc, tokenCacheInvalidator: svc}
			router := gin.New()
			router.POST("/accounts/:id/apply-oauth-credentials", handler.ApplyOAuthCredentials)
			recorder := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/accounts/1/apply-oauth-credentials", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(recorder, req)

			require.Equal(t, tc.status, recorder.Code)
			if tc.status == http.StatusBadRequest {
				require.Zero(t, svc.updateAccountCalls)
			}
			if tc.wantProbe || tc.cacheErr != nil {
				require.NotNil(t, svc.cleared)
				require.Same(t, svc.cleared, svc.invalidated)
			}
			if tc.wantProbe {
				require.NotZero(t, svc.lastUpdateAccountInput.Credentials["_token_version"])
				require.NotZero(t, svc.lastUpdateAccountInput.Credentials["_oauth_granted_at"])
				require.Len(t, svc.scheduledQualityProbes, 1)
				require.Same(t, svc.cleared, svc.scheduledQualityProbes[0])
			} else {
				require.Empty(t, svc.scheduledQualityProbes)
			}
			if tc.replay {
				require.Equal(t, int64(42), svc.lastUpdateAccountInput.Credentials["_token_version"])
				require.NotContains(t, svc.lastUpdateAccountInput.Credentials, "_oauth_granted_at")
			}
		})
	}
}
