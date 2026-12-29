package gateway

import (
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
)

func ApplyOpenAICompatModelNormalization(req *apicompat.AnthropicRequest) {
	if req == nil {
		return
	}

	if base := domain.ResponsesToolModelBase(req.Model); base != "" {
		canonical := domain.CanonicalizeOpenAIModelAliasSpelling(req.Model)
		req.Model = domain.NormalizeOpenAICompatRequestedModel(req.Model)
		if effort, ok := strings.CutPrefix(canonical, base+"-"); ok {
			switch effort {
			case "none", "minimal", "low", "medium", "high", "xhigh", "max":
				if req.OutputConfig == nil || strings.TrimSpace(req.OutputConfig.Effort) == "" {
					req.OutputConfig = &apicompat.AnthropicOutputConfig{Effort: effort}
				}
			}
		}
		return
	}
	originalModel := strings.TrimSpace(req.Model)
	if originalModel == "" {
		return
	}

	normalizedModel, derivedEffort, hasReasoningSuffix := domain.SplitOpenAICompatReasoningModel(originalModel)
	if hasReasoningSuffix && normalizedModel != "" {
		req.Model = normalizedModel
	}

	if req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != "" {
		return
	}

	claudeEffort := openAIReasoningEffortToClaudeOutputEffort(derivedEffort)
	if claudeEffort == "" {
		return
	}

	if req.OutputConfig == nil {
		req.OutputConfig = &apicompat.AnthropicOutputConfig{}
	}
	req.OutputConfig.Effort = claudeEffort
}

func openAIReasoningEffortToClaudeOutputEffort(effort string) string {
	switch strings.TrimSpace(effort) {
	case "low", "medium", "high":
		return effort
	case "xhigh":
		return "max"
	default:
		return ""
	}
}

// OpenAI 的 max 先交给分组策略，协议转换产生的 xhigh 留到选定账号后再决定。
func messagesReasoningEffort(account *domain.Account, req *apicompat.AnthropicRequest, model, converted string) string {
	if account.IsOpenAI() && converted != "none" && req.OutputConfig != nil && strings.EqualFold(strings.TrimSpace(req.OutputConfig.Effort), "max") {
		return "max"
	}
	return OpenAICompatAnthropicReasoningEffort(req, model, converted)
}

// OpenAICompatAnthropicReasoningEffort resolves the effort emitted by the
// Anthropic bridge after the final upstream model is known. Anthropic's max is
// normally translated to OpenAI xhigh, but GPT-5.6 accepts the original max
// value on Responses and Chat Completions. DeepSeek thinking uses low/high/max
// without medium, so default adaptive thinking promotes medium to high unless
// the caller explicitly requested an effort level.
func OpenAICompatAnthropicReasoningEffort(req *apicompat.AnthropicRequest, upstreamModel, convertedEffort string) string {
	if convertedEffort == "none" {
		return convertedEffort
	}
	if req == nil || req.OutputConfig == nil || strings.TrimSpace(req.OutputConfig.Effort) == "" {
		if convertedEffort == "medium" && isDeepSeekModelName(upstreamModel) {
			return "high"
		}
		return convertedEffort
	}
	if !strings.EqualFold(strings.TrimSpace(req.OutputConfig.Effort), "max") {
		return convertedEffort
	}
	if normalized := gatewayprotocol.NormalizeOpenAIReasoningEffortForModel(req.OutputConfig.Effort, upstreamModel); normalized != "" {
		return normalized
	}
	return convertedEffort
}
