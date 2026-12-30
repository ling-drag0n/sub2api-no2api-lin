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

// 只使用转换后实际生效的工具和消息，避免 Chat 的默认值和扩展字段分散缓存。
func deriveCompatPromptCacheKeyFromResponsesRequest(c *gin.Context, body []byte, req *apicompat.ResponsesRequest) string {
	if seed := deriveClaudeCodeMetadataRequestSessionSeed(c, body); seed != "" {
		return claudeCodePromptCacheKey(seed)
	}

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "model=%q|instructions=%q", domain.NormalizeCodexModel(req.Model), strings.TrimSpace(req.Instructions))
	if len(req.Tools) > 0 {
		tools, err := json.Marshal(req.Tools)
		if err != nil {
			return ""
		}
		_, _ = h.Write([]byte(gatewayprotocol.NormalizeCompatSeedJSON(tools)))
	}

	// Input 是转换器刚序列化的消息数组。只规范化稳定前缀，首条 user 后停止，
	// 避免为长会话再解码、复制整段历史或大图片。
	anchored := len(req.Tools) > 0 || strings.TrimSpace(req.Instructions) != ""
	leading := true
	jsonview.ParseRaw(req.Input).ForEach(func(_, item gjson.Result) bool {
		role := item.Get("role").Str
		if role != "system" && role != "developer" {
			leading = false
		}
		if leading || role == "user" {
			canonical := gatewayprotocol.NormalizeCompatSeedJSON([]byte(item.Raw))
			_, _ = h.Write([]byte(canonical))
			anchored = true
		}
		return role != "user"
	})
	if !anchored {
		return ""
	}
	return fmt.Sprintf("%s%x", compatPromptCacheKeyPrefix, h.Sum(nil)[:8])
}

// deriveCompatPromptCacheKeyFromResponsesBody derives the key from the body
// that will actually be sent upstream. Chat compatibility requests must call
// this after all protocol transforms and local policies have run; otherwise a
// transform that changes model, instructions, tools, or input can make the
// key describe a different request than the one upstream receives.
func deriveCompatPromptCacheKeyFromResponsesBody(c *gin.Context, originalBody, responsesBody []byte) string {
	if seed := deriveClaudeCodeMetadataRequestSessionSeed(c, originalBody); seed != "" {
		return claudeCodePromptCacheKey(seed)
	}

	model := strings.TrimSpace(gjson.GetBytes(responsesBody, "model").String())
	instructions := gjson.GetBytes(responsesBody, "instructions")
	tools := gjson.GetBytes(responsesBody, "tools")

	h := sha256.New()
	_, _ = fmt.Fprintf(h, "model=%q|instructions=%q", domain.NormalizeCodexModel(model), strings.TrimSpace(instructions.String()))
	// Keep the byte order identical to the typed helper so deploying this
	// implementation does not rotate cache identities for unchanged requests.
	appendCanonical := func(value gjson.Result) {
		if !value.Exists() || value.Type == gjson.Null {
			return
		}
		canonical := gatewayprotocol.NormalizeCompatSeedJSON([]byte(value.Raw))
		if canonical == "" || canonical == "null" || canonical == "{}" || canonical == "[]" {
			return
		}
		_, _ = h.Write([]byte(canonical))
	}
	appendCanonical(tools)

	anchored := strings.TrimSpace(instructions.String()) != "" || (tools.Exists() && tools.IsArray() && len(tools.Array()) > 0)
	input := gjson.GetBytes(responsesBody, "input")
	if input.Exists() && input.IsArray() {
		leading := true
		inputAnchored := false
		jsonview.ParseRaw([]byte(input.Raw)).ForEach(func(_, item gjson.Result) bool {
			role := strings.TrimSpace(item.Get("role").String())
			if role != "system" && role != "developer" {
				leading = false
			}
			if leading || role == "user" {
				canonical := gatewayprotocol.NormalizeCompatSeedJSON([]byte(item.Raw))
				if canonical != "" {
					_, _ = h.Write([]byte(canonical))
					inputAnchored = true
				}
			}
			return role != "user"
		})
		anchored = anchored || inputAnchored
	}
	if !anchored {
		return ""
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
