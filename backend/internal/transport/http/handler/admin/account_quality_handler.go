package admin

import (
	"strconv"
	"strings"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/response"
	"github.com/gin-gonic/gin"
)

// AccountQualityHandler exposes quality monitoring independently from the
// account health inspection policy.
type AccountQualityHandler struct {
	qualityService *appaccounts.AccountQualityMonitoringService
}

func NewAccountQualityHandler(qualityService *appaccounts.AccountQualityMonitoringService) *AccountQualityHandler {
	return &AccountQualityHandler{qualityService: qualityService}
}

func (h *AccountQualityHandler) Overview(c *gin.Context) {
	if h == nil || h.qualityService == nil {
		response.ErrorFrom(c, appaccounts.ErrAccountInspectionUnavailable)
		return
	}
	overview, err := h.qualityService.GetOverview(c.Request.Context(), qualityResultsFilter(c))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, overview)
}

func (h *AccountQualityHandler) UpdateSettings(c *gin.Context) {
	if h == nil || h.qualityService == nil {
		response.ErrorFrom(c, appaccounts.ErrAccountInspectionUnavailable)
		return
	}
	var req appaccounts.AccountQualitySettings
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}
	settings, err := h.qualityService.UpdateSettings(c.Request.Context(), &req)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, settings)
}

func (h *AccountQualityHandler) Run(c *gin.Context) {
	if h == nil || h.qualityService == nil {
		response.ErrorFrom(c, appaccounts.ErrAccountInspectionUnavailable)
		return
	}
	if _, err := h.qualityService.StartNow(c.Request.Context(), "manual"); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.Overview(c)
}

// DegradedAccounts returns OAuth accounts currently marked degraded and OAuth
// accounts with a recorded HTTP 401 quality/upstream error.
func (h *AccountQualityHandler) DegradedAccounts(c *gin.Context) {
	if h == nil || h.qualityService == nil {
		response.ErrorFrom(c, appaccounts.ErrAccountInspectionUnavailable)
		return
	}
	result, err := h.qualityService.ListDegradedQualityAccounts(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func qualityResultsFilter(c *gin.Context) appaccounts.AccountInspectionListFilter {
	page, pageSize := parseQualityPagination(c)
	return appaccounts.AccountInspectionListFilter{
		Page:      page,
		PageSize:  pageSize,
		Status:    strings.TrimSpace(c.Query("status")),
		Type:      strings.TrimSpace(c.Query("type")),
		Search:    strings.TrimSpace(c.Query("search")),
		SortBy:    strings.TrimSpace(c.Query("sort_by")),
		SortOrder: strings.TrimSpace(c.Query("sort_order")),
		Answer:    strings.TrimSpace(c.Query("answer")),
		Action:    strings.TrimSpace(c.Query("action")),
	}
}

func parseQualityPagination(c *gin.Context) (int, int) {
	page, pageSize := 1, 50
	if raw := c.Query("page"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			page = parsed
		}
	}
	if raw := c.Query("page_size"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			pageSize = parsed
		}
	}
	if pageSize > 200 {
		pageSize = 200
	}
	return page, pageSize
}
