package admin

import (
	"context"
	"strings"
	"time"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/idempotency"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/response"
	"github.com/gin-gonic/gin"
)

const proxyBalanceApplyTimeout = 2 * time.Minute

type AccountProxyBalanceHandler struct {
	service *appadmin.AccountProxyBalanceService
}

func NewAccountProxyBalanceHandler(service *appadmin.AccountProxyBalanceService) *AccountProxyBalanceHandler {
	return &AccountProxyBalanceHandler{service: service}
}

func (h *AccountProxyBalanceHandler) Preview(c *gin.Context) {
	var input appadmin.ProxyBalanceInput
	if err := c.ShouldBindJSON(&input); err != nil {
		response.BadRequest(c, "invalid proxy balance request")
		return
	}
	preview, err := h.service.Preview(c.Request.Context(), input)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, preview)
}

func (h *AccountProxyBalanceHandler) Apply(c *gin.Context) {
	var req struct {
		appadmin.ProxyBalanceInput
		PlanToken string `json:"plan_token" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(c.GetHeader("Idempotency-Key")) == "" {
		response.BadRequest(c, "proxy balance requires a preview token and Idempotency-Key")
		return
	}
	// 大批量分配可能超过浏览器等待时间。即使请求断开，仍给事务和幂等结果留出有界的写入时间。
	executeAdminIdempotentJSONWithTimeout(c, "admin.accounts.proxy_balance", req, idempotency.DefaultWriteIdempotencyTTL(), proxyBalanceApplyTimeout, func(ctx context.Context) (any, error) {
		changed, err := h.service.Apply(ctx, req.ProxyBalanceInput, req.PlanToken)
		if err != nil {
			return nil, err
		}
		return gin.H{"changed": changed}, nil
	})
}
