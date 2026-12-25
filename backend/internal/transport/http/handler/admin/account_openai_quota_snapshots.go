package admin

import (
	"net/http"
	"time"

	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/response"
	"github.com/gin-gonic/gin"
)

const maxOpenAIQuotaSnapshotBatchSize = 200

type openAIQuotaSnapshotBatchRequest struct {
	AccountIDs []int64 `json:"account_ids" binding:"required,min=1"`
}

type openAIQuotaSnapshotBatchItem struct {
	ID         int64                 `json:"id"`
	Extra      map[string]any        `json:"extra"`
	QuotaPause *AccountQuotaPause    `json:"quota_pause,omitempty"`
	FiveHour   *domain.UsageProgress `json:"five_hour"`
	SevenDay   *domain.UsageProgress `json:"seven_day"`
}

// GetOpenAIQuotaSnapshotsBatch returns persisted OpenAI OAuth quota snapshots.
// It never performs an upstream request; the background quota owner is the
// only component responsible for refreshing upstream data.
func (h *AccountHandler) GetOpenAIQuotaSnapshotsBatch(c *gin.Context) {
	var req openAIQuotaSnapshotBatchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	ids := make([]int64, 0, len(req.AccountIDs))
	seen := make(map[int64]struct{}, len(req.AccountIDs))
	for _, id := range req.AccountIDs {
		if id <= 0 {
			response.BadRequest(c, "account_ids must contain positive IDs")
			return
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if len(ids) > maxOpenAIQuotaSnapshotBatchSize {
		response.Error(c, http.StatusRequestEntityTooLarge, "too many account IDs")
		return
	}

	accounts, err := h.adminService.GetAccountsByIDs(c.Request.Context(), ids)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	settings := h.rateLimitService.GetOpenAIQuotaAutoPauseSettings(c.Request.Context())
	usageByID := h.accountUsageService.GetPassiveUsageBatch(c.Request.Context(), accounts)

	items := make([]openAIQuotaSnapshotBatchItem, 0, len(accounts))
	now := time.Now()
	for _, account := range accounts {
		if account == nil || !account.IsOpenAIOAuth() {
			continue
		}
		usage := usageByID[account.ID]
		item := openAIQuotaSnapshotBatchItem{
			ID:         account.ID,
			Extra:      openAIQuotaObservationExtra(account.Extra),
			QuotaPause: buildAccountQuotaPause(account, settings, now),
		}
		if usage != nil {
			item.FiveHour = usage.FiveHour
			item.SevenDay = usage.SevenDay
		}
		items = append(items, item)
	}
	response.Success(c, items)
}

func openAIQuotaObservationExtra(extra map[string]any) map[string]any {
	keys := openaiupstream.CodexUsageExtraKeys()
	result := make(map[string]any, len(keys))
	for _, key := range keys {
		// 返回完整受管字段，换绑后已清空的值也能同步到浏览器。
		result[key] = extra[key]
	}
	return result
}
