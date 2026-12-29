package handler

import (
	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	middleware2 "github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	"github.com/gin-gonic/gin"
)

// 每个组独立解析渠道映射，避免用首组的映射判断其他组的生图权限。
func (h *GatewayHandler) geminiImageGenerationRejected(c *gin.Context, apiKey *domain.APIKey, body []byte, model string, mapping *appbilling.ChannelMappingResult, urlModel string) bool {
	if apiKey == nil || apiKey.Group == nil {
		return false
	}
	switch apiKey.Group.Platform {
	case domain.PlatformGemini, domain.PlatformAntigravity, domain.PlatformComposite:
	default:
		return false
	}
	primary := apiKey.Group.ID
	firstAllowed := false
	pool := compositePoolAttemptPolicyApplies(c, apiKey)
	allowed := middleware2.FilterAPIKeyRoutingGroups(c, apiKey, func(group *domain.Group) bool {
		current := *mapping
		if group != nil && group.ID != primary && !pool {
			current, _ = h.gatewayService.ResolveChannelMappingAndRestrict(c.Request.Context(), &group.ID, model)
		}
		if gatewayprotocol.GeminiImageGenerationDenied(group, body, urlModel, model, current.MappedModel) &&
			!gatewayprotocol.GroupAllowsMediaStudioGeneration(cloneAPIKeyWithGroup(apiKey, group), "image") {
			return false
		}
		if !firstAllowed {
			*mapping, firstAllowed = current, true
		}
		return true
	})
	if allowed {
		return false
	}
	ops.MarkOpsClientBusinessLimited(c, ops.OpsClientBusinessLimitedReasonLocalFeatureGate)
	return true
}
