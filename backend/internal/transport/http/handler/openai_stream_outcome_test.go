package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIForwardedStreamOutcome(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name, kind string
		status     int
		terminal   bool
		requestErr bool
		canceled   bool
		settled    bool
		wantStatus int
	}{
		{name: "chat_error_written", kind: "http_error", status: 502, terminal: true, wantStatus: 502},
		{name: "responses_failure_after_output", kind: "stream_failed_after_output", status: 502, terminal: true, wantStatus: 502},
		{name: "responses_policy_after_output", kind: "stream_failed_after_output", status: 400, terminal: true, wantStatus: 400},
		{name: "policy_with_usage_settled", kind: "stream_failed_after_output", status: 400, settled: true, wantStatus: 400},
		{name: "switched_success", kind: "failover", status: 502, wantStatus: 200},
		{name: "siwc_quota_then_success", kind: "http_error", status: 429, wantStatus: 200},
		{name: "siwc_quota_terminal", kind: "http_error", status: 429, terminal: true, wantStatus: 429},
		{name: "provider_attempt_then_client_error", kind: "failover", status: 502, terminal: true, requestErr: true, wantStatus: 400},
		{name: "previous_account_http_error_then_client_error", kind: "http_error", status: 502, terminal: true, requestErr: true, wantStatus: 400},
		{name: "client_disconnect", kind: "http_error", status: 502, terminal: true, canceled: true, wantStatus: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupOpsErrorLogTestQueue(t, 4)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)))
			router.POST("/", func(c *gin.Context) {
				c.Set(opsStreamKey, true)
				setOpsSelectedAccount(c, 42, domain.PlatformOpenAI)
				ops.AppendOpsUpstreamError(c, domain.OpsUpstreamErrorEvent{
					Platform: domain.PlatformOpenAI, AccountID: 42, Kind: tc.kind,
					UpstreamStatusCode: tc.status, Message: "provider message",
				})
				c.Data(http.StatusOK, "text/event-stream", []byte("data: {}\n\n"))
				if tc.settled {
					gatewayprotocol.MarkOpsOpenAISafety(c, gatewayprotocol.OpenAISafetyMark{Message: "policy rejection"})
				}
				if tc.canceled {
					ctx, cancel := context.WithCancel(c.Request.Context())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				}
				if tc.requestErr {
					setOpsSelectedAccount(c, 43, domain.PlatformOpenAI)
					ops.MarkOpsStreamErrorValue(c, ops.OpsStreamError{
						ErrType: "invalid_request_error", Message: "file unavailable", IntendedStatus: 400, RequestScoped: true,
					})
				}
				if tc.terminal {
					markOpenAIForwardedStreamFailure(c)
				}
			})
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "data: {}\n\n", rec.Body.String())
			require.NotEmpty(t, opsErrorLogQueue)
			entry := (<-opsErrorLogQueue).entry
			require.Equal(t, tc.wantStatus, entry.StatusCode)
			require.Equal(t, tc.wantStatus == 400, entry.IsBusinessLimited)
			if tc.terminal || tc.settled {
				require.NotContains(t, entry.ErrorMessage, "Recovered")
			} else {
				require.Contains(t, entry.ErrorMessage, "Recovered")
			}
			if tc.requestErr {
				require.Equal(t, "file unavailable", entry.ErrorMessage)
				require.Nil(t, entry.UpstreamStatusCode)
				require.NotEmpty(t, opsErrorLogQueue)
				history := (<-opsErrorLogQueue).entry
				require.Equal(t, 200, history.StatusCode)
				require.Equal(t, 502, *history.UpstreamStatusCode)
				require.NotContains(t, history.ErrorMessage, "Recovered")
			}
			require.Empty(t, opsErrorLogQueue)
		})
	}
}
