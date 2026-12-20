package admin

import (
	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/response"
	"github.com/gin-gonic/gin"
)

type AccountEmailHandler struct {
	service *appadmin.AccountEmailService
}

func NewAccountEmailHandler(service *appadmin.AccountEmailService) *AccountEmailHandler {
	return &AccountEmailHandler{service: service}
}

// GetBatchEmails 只投影已选账号的 ID 和邮箱，避免为跨页复制导出整份账号配置。
func (h *AccountEmailHandler) GetBatchEmails(c *gin.Context) {
	var req struct {
		AccountIDs []int64 `json:"account_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "invalid account_ids")
		return
	}
	items, err := h.service.Batch(c.Request.Context(), req.AccountIDs)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.Success(c, gin.H{"items": items})
}
