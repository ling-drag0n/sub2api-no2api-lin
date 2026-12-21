package admin

import (
	"io"
	"net/http"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/response"

	"github.com/gin-gonic/gin"
)

// GetHTTPToolCompatSettings returns the compatibility rollout policy without
// exposing any credentials or internal persistence metadata.
func (h *SettingHandler) GetHTTPToolCompatSettings(c *gin.Context) {
	settings, _, err := h.settingService.GetHTTPToolCompatSettings(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

func (h *SettingHandler) UpdateHTTPToolCompatSettings(c *gin.Context) {
	// PUT 必须明确提交整份策略。重复字段、缺字段和拼写错误都不应改变生效范围。
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10))
	if err != nil {
		response.BadRequest(c, "Invalid HTTP tool compatibility settings body")
		return
	}
	settings, valid := appsettings.DecodeHTTPToolCompatSettings(body)
	if !valid {
		response.BadRequest(c, "Expected exactly one mode, scope and api_key_ids")
		return
	}
	updated, err := h.settingService.SetHTTPToolCompatSettings(c.Request.Context(), settings)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, updated)
}
