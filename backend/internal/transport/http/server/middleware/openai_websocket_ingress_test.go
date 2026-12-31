//go:build unit

package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWebSocketIngressModes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, mode := range []string{"auto", "enabled", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			settings := appsettings.NewSettingService(&bmSettingRepo{values: map[string]string{
				appsettings.SettingKeyOpenAIWebSocketIngressMode: mode,
			}}, nil)
			router := gin.New()
			router.Use(OpenAIWebSocketIngress(settings))
			serve := func(c *gin.Context) {
				if appsettings.OpenAIWSAdaptiveIngressFromContext(c.Request.Context()) {
					c.Header("Adaptive", "true")
				}
				c.Status(http.StatusNoContent)
			}
			request := func(method, path string, upgrade bool) *httptest.ResponseRecorder {
				req := httptest.NewRequest(method, path, nil)
				if upgrade {
					req.Header.Set("Connection", "Upgrade")
					req.Header.Set("Upgrade", "websocket")
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				return rec
			}
			for _, path := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses"} {
				router.GET(path, serve)
				router.POST(path, serve)
				require.Equal(t, http.StatusNoContent, request(http.MethodGet, path, false).Code)
				require.Equal(t, http.StatusNoContent, request(http.MethodPost, path, true).Code)
				rec := request(http.MethodGet, path, true)
				if mode == "disabled" {
					require.Equal(t, http.StatusUpgradeRequired, rec.Code)
					require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
					require.Contains(t, rec.Body.String(), "openai_websocket_ingress_disabled")
				} else {
					require.Equal(t, http.StatusNoContent, rec.Code)
					require.Equal(t, mode == "auto", rec.Header().Get("Adaptive") == "true")
				}
			}
			router.GET("/v1/live/:call_id", serve)
			other := request(http.MethodGet, "/v1/live/test", true)
			require.Equal(t, http.StatusNoContent, other.Code)
			require.Empty(t, other.Header().Get("Adaptive"))
		})
	}
}
