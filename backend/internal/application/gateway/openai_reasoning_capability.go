package gateway

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/modelcatalog"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// 只按最终出站模型查目录，避免 public → A → B 连续映射两次。
func accountModelMetadata(account *domain.Account, model string) modelcatalog.Descriptor {
	if account == nil || (account.Extra["model_metadata_overrides"] == nil && account.Extra[modelcatalog.ExtraKey] == nil) {
		return nil
	}
	lookup := func(id string) modelcatalog.Descriptor {
		override := modelcatalog.LookupModel(account.Extra["model_metadata_overrides"], id)
		snapshot := modelcatalog.SnapshotModel(account.Extra, id)
		if override == nil {
			return snapshot
		}
		if override["supported_reasoning_levels"] != nil {
			delete(snapshot, "supports_reasoning")
		}
		return modelcatalog.Fill(override, snapshot)
	}
	entry := lookup(model)
	if canonical := domain.NormalizeKnownOpenAICodexModel(model); canonical != "" && canonical != model {
		return modelcatalog.Fill(entry, lookup(canonical))
	}
	return entry
}

func accountReasoningLevels(account *domain.Account, model string) ([]string, bool) {
	return modelcatalog.ReasoningLevels(accountModelMetadata(account, model))
}

func openAIWireEffort(raw, model string, account *domain.Account) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value != "none" && value != "minimal" && value != "max" {
		return raw
	}
	levels, declared := accountReasoningLevels(account, model)
	siwc := account != nil && account.IsOpenAISIWC()
	if !declared && siwc && value != "max" {
		// 内置目录来自定价资源，部分模型的 max 未列出，沿用协议兼容规则。
		levels, declared = modelcatalog.ReasoningLevels(modelcatalog.KnownFallback(model))
	}
	if declared {
		if slices.Contains(levels, value) {
			return value
		}
		if value == "max" {
			if slices.Contains(levels, "xhigh") {
				return "xhigh"
			}
			return raw
		}
		// 不从低档自动升至 medium 或更高，也不猜测空目录的能力。
		for _, candidate := range []string{"none", "minimal", "low"} {
			if slices.Contains(levels, candidate) {
				return candidate
			}
		}
		return raw
	}
	if normalized := gatewayprotocol.NormalizeOpenAIReasoningEffortForModel(raw, model); normalized != "" {
		return normalized
	}
	// 原有 OpenAI 模型在没有账号声明时兼容 minimal，未知模型保持原值。
	if !siwc && value == "minimal" && domain.NormalizeKnownOpenAICodexModel(model) != "" {
		return "none"
	}
	return raw
}

// 分组上限可能落在模型档位之间。只在已知档位中向下选，目录缺失时沿用原值。
func supportedEffortAtCeiling(account *domain.Account, model, value string, limit int) (string, error) {
	levels, _ := accountReasoningLevels(account, model)
	best, bestRank := "", 0
	known := false
	for _, level := range levels {
		rank, ok := reasoningEffortRank(level)
		if !ok {
			continue
		}
		known = true
		if rank <= limit && rank > bestRank {
			best, bestRank = level, rank
		}
	}
	if !known {
		return value, nil
	}
	if best == "" {
		return "", fmt.Errorf("%s requires reasoning effort above the group limit %q", model, value)
	}
	return domain.NormalizeMaxReasoningEffort(best), nil
}

// 只在最终模型已知、分组策略已执行后适配档位。WS 从 hooks 读取相同的上限。
func finalOpenAIEffort(ctx context.Context, c *gin.Context, account *domain.Account, body []byte, model string, write effortErrorWriter) ([]byte, error) {
	ceiling, overLimit := resolvedOpenAIEffortCeiling(ctx, c)
	out, err := normalizeOpenAIWireEffort(body, model, account, ceiling, overLimit)
	if err != nil && write != nil {
		ops.MarkClientRequestError(c)
		status, kind := http.StatusBadRequest, "invalid_request_error"
		if IsReasoningEffortPolicyDenied(err) {
			status, kind = http.StatusForbidden, "permission_error"
			ops.MarkOpsClientBusinessLimited(c, domain.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		}
		write(c, status, kind, err.Error())
	}
	return out, err
}

// 原生协议只替换当前轮的字段，保留历史更新。SIWC 预检已展平更新，出站统一嵌套。
func normalizeOpenAIWireEffort(body []byte, model string, account *domain.Account, ceiling, overLimit string) ([]byte, error) {
	if account == nil || !account.IsOpenAI() || (!bytes.Contains(body, []byte("effort")) && !bytes.Contains(body, []byte("\\u00"))) {
		return body, nil
	}
	field, _ := gatewayprotocol.ResponseEffortField(nil, body, model)
	if field.Str == "" {
		return body, nil
	}
	value := openAIWireEffort(field.Str, model, account)
	if limit, ok := reasoningEffortRank(ceiling); ok {
		rank, _ := reasoningEffortRank(value)
		requested, _ := reasoningEffortRank(field.Str)
		if (requested > limit || rank > limit) && NormalizeMaxReasoningEffortOverLimit(overLimit) == ReasoningEffortOverLimitDeny {
			return body, &ReasoningEffortOverLimitError{Requested: field.Str, Max: ceiling}
		}
		if rank > limit {
			// 降档后仍须符合模型能力，例如模型最低只支持 low，分组却限制为 minimal。
			value = openAIWireEffort(domain.NormalizeMaxReasoningEffort(ceiling), model, account)
			rank, _ = reasoningEffortRank(value)
			if rank > limit {
				return body, fmt.Errorf("%s requires reasoning effort %q above the group limit %q", model, value, ceiling)
			}
		}
		// HTTP 入口可能已执行过分组降档，等于上限时也要校对最终模型。
		if rank == limit {
			var err error
			value, err = supportedEffortAtCeiling(account, model, value, limit)
			if err != nil {
				return body, err
			}
		}
	}
	if account.IsOpenAISIWC() && gjson.GetBytes(body, "reasoning_effort").Str != "" {
		out, err := sjson.DeleteBytes(body, "reasoning_effort")
		if err != nil {
			return body, err
		}
		return sjson.SetBytes(out, "reasoning.effort", value)
	}
	if value == field.Str {
		return body, nil
	}
	// 转换结果只来自标准档位常量。
	return replaceOpenAIRawValue(body, field, `"`+value+`"`), nil
}
