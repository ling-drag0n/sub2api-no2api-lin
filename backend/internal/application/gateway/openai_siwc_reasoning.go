package gateway

import (
	"slices"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/modelcatalog"
)

// model 已是出站模型。再次套用账号映射会误命中另一条规则。
func siwcReasoningLevels(account *domain.Account, model string) ([]string, bool) {
	if account != nil {
		if levels, ok := modelcatalog.ReasoningLevels(modelcatalog.LookupModel(account.Extra["model_metadata_overrides"], model)); ok {
			return levels, true
		}
		if levels, ok := modelcatalog.ReasoningLevels(modelcatalog.SnapshotModel(account.Extra, model)); ok {
			return levels, true
		}
	}
	// 使用 API 的能力目录，Codex 客户端展示模板可能只列出部分选项。
	return modelcatalog.ReasoningLevels(modelcatalog.KnownFallback(model))
}

func normalizeSIWCReasoningEffortValue(raw, model string, account *domain.Account) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "none" || value == "minimal" {
		if levels, ok := siwcReasoningLevels(account, model); ok {
			// 仅在明确支持时选择邻近档位，不擅自提高到 medium 或更高。
			for _, candidate := range []string{value, "none", "minimal", "low"} {
				if slices.Contains(levels, candidate) {
					return candidate
				}
			}
			return raw
		}
	}
	if normalized := gatewayprotocol.NormalizeOpenAIReasoningEffortForModel(raw, model); normalized != "" {
		return normalized
	}
	return raw
}
