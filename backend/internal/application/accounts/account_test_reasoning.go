package accounts

import (
	"context"
	"encoding/json"
	"math"
	"strings"

	gatewaycore "github.com/DR-lin-eng/sub2api-no2api/internal/application/gateway"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

type qualityProbeContextKey struct{}

// 探针身份与是否指定强度是两件事。跟随模型默认值时仍需采集用量并检查流完整性。
func withQualityProbe(ctx context.Context, effort string) context.Context {
	effort = strings.ToLower(strings.TrimSpace(effort))
	if effort == "default" {
		effort = ""
	}
	return context.WithValue(ctx, qualityProbeContextKey{}, effort)
}

func isQualityProbeRequest(ctx context.Context) bool {
	return ctx != nil && ctx.Value(qualityProbeContextKey{}) != nil
}

func accountTestEffort(ctx context.Context) string {
	effort, _ := ctx.Value(qualityProbeContextKey{}).(string)
	return effort
}

// 仅在确定最终出站模型后适配强度，避免把账号别名当成模型能力。
func qualityOpenAIEffort(platform, model, effort string, chat bool) string {
	if effort == "" || !qualitySupportsEffort(platform) {
		return ""
	}
	name := strings.ToLower(domain.LastOpenAIModelSegment(model))
	switch {
	case strings.HasPrefix(name, "gpt-4"), strings.HasPrefix(name, "gpt-3.5"):
		return ""
	case platform == domain.PlatformDeepseek || strings.HasPrefix(name, "deepseek-"):
		switch effort {
		case "xhigh", "max":
			return "max"
		case "medium", "high":
			return "high"
		case "low":
			return "low"
		default:
			return ""
		}
	case strings.HasPrefix(name, "glm-"):
		// 其余档位由网关已有的 GLM 规则按模型归一化。
		if effort == "minimal" {
			return ""
		}
		return effort
	case platform == domain.PlatformZhipu || gatewayprotocol.ResolveThinkingProtocol(name) == gatewayprotocol.ThinkingProtocolPassbackRequired:
		return ""
	}
	if normalized := gatewayprotocol.NormalizeOpenAIReasoningEffortForModel(effort, name); normalized != "" || effort != "minimal" {
		return normalized
	}
	// 对齐网关：普通 Responses 将 minimal 转为 none；Chat 保留原值。
	// 纯推理模型已在上方按最终模型名转换为 low。
	if chat {
		return effort
	}
	return "none"
}

func marshalOpenAITestPayload(ctx context.Context, platform, model string, payload map[string]any, chat bool) []byte {
	if chat && isQualityProbeRequest(ctx) {
		payload["stream_options"] = map[string]any{"include_usage": true}
	}
	effort := qualityOpenAIEffort(platform, model, accountTestEffort(ctx), chat)
	if effort != "" {
		if chat {
			payload["reasoning_effort"] = effort
		} else {
			payload["reasoning"] = map[string]any{"effort": effort}
		}
	}
	body, _ := json.Marshal(payload)
	if effort != "" {
		body, _ = gatewaycore.NormalizeGLMOpenAIReasoningEffort(body, domain.LastOpenAIModelSegment(model))
	}
	return body
}

// reasoningTokensFromPayload accepts only explicit provider usage counters.
// Output text length and total output tokens are never used as substitutes.
func reasoningTokensFromPayload(payload map[string]any) *int64 {
	paths := [][]string{
		{"response", "usage", "output_tokens_details", "reasoning_tokens"},
		{"response", "usage", "completion_tokens_details", "reasoning_tokens"},
		{"response", "usage", "reasoning_tokens"},
		{"usage", "output_tokens_details", "reasoning_tokens"},
		{"usage", "completion_tokens_details", "reasoning_tokens"},
		{"usage", "reasoning_tokens"},
		{"usageMetadata", "thoughtsTokenCount"},
		{"response", "usageMetadata", "thoughtsTokenCount"},
	}
	for _, path := range paths {
		var value any = payload
		for _, key := range path {
			object, ok := value.(map[string]any)
			if !ok {
				value = nil
				break
			}
			value = object[key]
		}
		if tokens := validReasoningTokenCount(value); tokens != nil {
			return tokens
		}
	}
	return nil
}

func validReasoningTokenCount(value any) *int64 {
	const maxExactInteger = 1<<53 - 1
	var count int64
	switch value := value.(type) {
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > maxExactInteger || math.Trunc(value) != value {
			return nil
		}
		count = int64(value)
	case int:
		count = int64(value)
	case int64:
		count = value
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return nil
		}
		count = parsed
	default:
		return nil
	}
	if count < 0 || count > maxExactInteger {
		return nil
	}
	return &count
}

func parseTestSSEOutputWithReasoning(body string) (string, string, *int64) {
	text, message := parseTestSSEOutput(body)
	var reasoning *int64
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var event domain.TestEvent
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &event); err != nil {
			continue
		}
		if event.Type == "test_complete" && event.ReasoningTokens != nil {
			value := *event.ReasoningTokens
			reasoning = &value
		}
	}
	return text, message, reasoning
}
