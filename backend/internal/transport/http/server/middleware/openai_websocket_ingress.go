package middleware

import (
	"net/http"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/gin-gonic/gin"
)

func OpenAIWebSocketIngress(settings *appsettings.SettingService) gin.HandlerFunc {
	return func(c *gin.Context) {
		if settings == nil || !isResponsesWebSocketRoute(c) || !isWebSocketUpgradeRequest(c) {
			c.Next()
			return
		}
		mode := settings.ResolveOpenAIWebSocketIngressMode(c.Request.Context())
		if mode == appsettings.OpenAIWebSocketIngressModeDisabled {
			ops.MarkOpsClientBusinessLimited(c, ops.OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.Header("Cache-Control", "no-store")
			c.AbortWithStatusJSON(http.StatusUpgradeRequired, gin.H{"error": gin.H{"type": "invalid_request_error", "code": "openai_websocket_ingress_disabled", "message": "Responses WebSocket is disabled. Use HTTP POST /v1/responses instead."}})
			return
		}
		if mode == appsettings.OpenAIWebSocketIngressModeEnabled {
			c.Next()
			return
		}
		ctx := appsettings.WithOpenAIWSAdaptiveIngress(c.Request.Context())
		c.Request = c.Request.WithContext(ctx)
		c.Next()
	}
}
