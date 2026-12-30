package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const compatPromptCacheKeyPrefix = "compat_cc_"

func ShouldAutoInjectPromptCacheKeyForCompat(model string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(model))
	if strings.Contains(trimmed, "gpt-6") || strings.Contains(trimmed, "gpt6") {
		return domain.IsOpenAIGPT6Model(trimmed)
	}
	// 仅对 Responses 兼容路径支持的 GPT-5 族开启自动注入，避免 normalizeCodexModel
	// 的默认兜底把任意模型（如 gpt-4o、claude-*）误判为 gpt-5.4。
	if !strings.Contains(trimmed, "gpt-5") && !strings.Contains(trimmed, "codex") {
		return false
	}
	normalized := strings.TrimSpace(strings.ToLower(domain.NormalizeCodexModel(trimmed)))
	return strings.HasPrefix(normalized, "gpt-5") || strings.Contains(normalized, "codex")
}

// 只取转换后实际出站的前缀。顶层一次遍历，input 保持原切片的视图，
// 不将完整历史转成字符串或重新解码。
func deriveCompatPromptCacheKeyFromResponsesBody(c *gin.Context, originalBody, responsesBody []byte) string {
	if seed := deriveClaudeCodeMetadataRequestSessionSeed(c, originalBody); seed != "" {
		return claudeCodePromptCacheKey(seed)
	}

	var model, instructions string
	var tools, input gjson.Result
	jsonview.ParseRaw(responsesBody).ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "model":
			model = value.Str
		case "instructions":
			instructions = strings.TrimSpace(value.Str)
		case "tools":
			tools = value
		case "input":
			input = value
		}
		return true
	})

	var prefix []string
	if tools.IsArray() && tools.Get("0").Exists() {
		prefix = append(prefix, tools.Raw)
	}
	leading := true
	input.ForEach(func(_, item gjson.Result) bool {
		role := item.Get("role").Str
		leading = leading && (role == "system" || role == "developer")
		if leading || role == "user" {
			prefix = append(prefix, item.Raw)
		}
		return role != "user"
	})
	if len(prefix) == 0 && instructions == "" {
		return ""
	}
	h := sha256.New()
	header := fmt.Appendf(nil, "model=%q|instructions=%q", domain.NormalizeCodexModel(model), instructions)
	_, _ = h.Write(header)
	for _, raw := range prefix {
		if gatewayprotocol.WriteCanonicalSeedJSON(h, raw) {
			continue
		}
		// 流式写入可能已经产生部分字节。仅在失败时从相同前缀重算。
		h.Reset()
		_, _ = h.Write(header)
		for _, field := range prefix {
			_, _ = h.Write([]byte(gatewayprotocol.NormalizeCompatSeedJSONDecoded([]byte(field))))
		}
		break
	}
	return fmt.Sprintf("%s%x", compatPromptCacheKeyPrefix, h.Sum(nil)[:8])
}

func deriveAnthropicCompatPromptCacheKey(req *apicompat.AnthropicRequest, mappedModel string) string {
	if req == nil {
		return ""
	}
	if anchorKey := deriveAnthropicCacheControlPromptCacheKey(req); anchorKey != "" {
		return anchorKey
	}

	normalizedModel := domain.NormalizeCodexModel(strings.TrimSpace(mappedModel))
	if normalizedModel == "" {
		normalizedModel = domain.NormalizeCodexModel(strings.TrimSpace(req.Model))
	}
	if normalizedModel == "" {
		normalizedModel = strings.TrimSpace(req.Model)
	}

	seedParts := []string{"model=" + normalizedModel}
	if req.OutputConfig != nil && strings.TrimSpace(req.OutputConfig.Effort) != "" {
		seedParts = append(seedParts, "effort="+strings.TrimSpace(req.OutputConfig.Effort))
	}
	if len(req.ToolChoice) > 0 {
		seedParts = append(seedParts, "tool_choice="+gatewayprotocol.NormalizeCompatSeedJSON(req.ToolChoice))
	}
	if len(req.Tools) > 0 {
		if raw, err := json.Marshal(req.Tools); err == nil {
			seedParts = append(seedParts, "tools="+gatewayprotocol.NormalizeCompatSeedJSON(raw))
		}
	}
	if len(req.System) > 0 {
		seedParts = append(seedParts, "system="+gatewayprotocol.NormalizeCompatSeedJSON(req.System))
	}

	firstUserCaptured := false
	for _, msg := range req.Messages {
		if strings.TrimSpace(msg.Role) != "user" || firstUserCaptured {
			continue
		}
		seedParts = append(seedParts, "first_user="+gatewayprotocol.NormalizeCompatSeedJSON(msg.Content))
		firstUserCaptured = true
	}

	return compatPromptCacheKeyPrefix + hashSensitiveValueForLog(strings.Join(seedParts, "|"))
}

func deriveAnthropicCacheControlPromptCacheKey(req *apicompat.AnthropicRequest) string {
	if req == nil {
		return ""
	}

	var parts []string
	var systemBlocks []apicompat.AnthropicContentBlock
	if len(req.System) > 0 && json.Unmarshal(req.System, &systemBlocks) == nil {
		for _, block := range systemBlocks {
			if block.Type == "text" &&
				block.CacheControl != nil &&
				strings.TrimSpace(block.CacheControl.Type) == "ephemeral" &&
				strings.TrimSpace(block.Text) != "" {
				parts = append(parts, "system:"+strings.TrimSpace(block.Text))
			}
		}
	}

	firstUserAnchor := ""
	for _, msg := range req.Messages {
		var blocks []apicompat.AnthropicContentBlock
		if len(msg.Content) == 0 || json.Unmarshal(msg.Content, &blocks) != nil {
			continue
		}
		role := strings.TrimSpace(msg.Role)
		for _, block := range blocks {
			if block.Type != "text" ||
				block.CacheControl == nil ||
				strings.TrimSpace(block.CacheControl.Type) != "ephemeral" ||
				strings.TrimSpace(block.Text) == "" {
				continue
			}
			switch role {
			case "user":
				if firstUserAnchor == "" {
					firstUserAnchor = strings.TrimSpace(block.Text)
				}
			case "assistant":
				parts = append(parts, "assistant:"+strings.TrimSpace(block.Text))
			}
		}
	}
	if firstUserAnchor != "" {
		parts = append(parts, "user_anchor:"+firstUserAnchor)
	}
	if len(parts) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte("anthropic-cache:" + strings.Join(parts, "\n")))
	return fmt.Sprintf("anthropic-cache-%x", sum[:16])
}
