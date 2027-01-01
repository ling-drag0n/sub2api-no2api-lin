package openaiws

import (
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/tidwall/gjson"
)

const OpenAIWSHTTPRecoveryAccountKey = "openai_ws_http_recovery_account"

// Choosing HTTP before a WS send cannot duplicate hosted tools or stored
// responses. Only continuation state can prevent this initial transport choice.
func OpenAIWSHTTPFullInputBody(body []byte) bool {
	if !gjson.ValidBytes(body) {
		return false
	}
	root := gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(body))
	if !openAIWSHTTPUnambiguousFields(root, "store", "background", "conversation", "previous_response_id", "input", "tools") {
		return false
	}
	classification := gatewayprotocol.ClassifyCodexContinuationBody(body)
	return classification.ParseErr == nil && classification.Kind == gatewayprotocol.CodexContinuationFull
}

func OpenAIWSHTTPReplaySafeBody(body []byte) bool {
	_, replaySafe := ClassifyOpenAIWSHTTPBody(body)
	return replaySafe
}

// 完整历史允许在提交前独立建连；已提交后的重放还要排除托管工具等副作用。
func ClassifyOpenAIWSHTTPBody(body []byte) (fullInput, replaySafe bool) {
	fullInput = OpenAIWSHTTPFullInputBody(body)
	return fullInput, fullInput && openAIWSHTTPReplaySafeOptions(body)
}

func openAIWSHTTPReplaySafeOptions(body []byte) bool {
	// 仅在本次检查内读取，避免为 input 和 tools 复制整段历史。
	raw := gatewayprotocol.RequestJSONReadOnlyString(body)
	for _, key := range []string{"store", "background"} {
		if flag := gjson.Get(raw, key); flag.Exists() && flag.Type != gjson.False {
			return false
		}
	}
	if gjson.Get(raw, "conversation").Exists() || !openAIWSHTTPReplaySafeTools(gjson.Get(raw, "tools")) {
		return false
	}
	// Responses Lite can carry hosted tools inside input.additional_tools.
	if input := gjson.Get(raw, "input"); input.IsArray() {
		for _, item := range input.Array() {
			if !openAIWSHTTPUnambiguousFields(item, "type", "tools") {
				return false
			}
			if item.Get("type").String() == "additional_tools" && !openAIWSHTTPReplaySafeTools(item.Get("tools")) {
				return false
			}
		}
	}
	return true
}

func openAIWSHTTPReplaySafeTools(tools gjson.Result) bool {
	return openAIWSHTTPReplaySafeToolsAtDepth(tools, 0)
}

func openAIWSHTTPReplaySafeToolsAtDepth(tools gjson.Result, depth int) bool {
	if !tools.Exists() {
		return true
	}
	if !tools.IsArray() || depth > 16 {
		return false
	}
	for _, tool := range tools.Array() {
		if !openAIWSHTTPUnambiguousFields(tool, "type", "tools") {
			return false
		}
		switch tool.Get("type").String() {
		case "function", "custom":
			// Client-executed tool declarations cannot run before their call
			// has been delivered. Paired historical calls/results stay intact.
		case "namespace":
			if !openAIWSHTTPReplaySafeToolsAtDepth(tool.Get("tools"), depth+1) {
				return false
			}
		default:
			// Hosted tools may already have run despite no downstream output.
			return false
		}
	}
	return true
}

func openAIWSHTTPUnambiguousFields(object gjson.Result, fields ...string) bool {
	if !object.IsObject() {
		return false
	}
	seen := make(map[string]bool, len(fields))
	ok := true
	object.ForEach(func(key, _ gjson.Result) bool {
		name := strings.ToLower(key.String())
		for _, field := range fields {
			if name == field {
				if seen[name] || name != key.String() {
					ok = false
					return false
				}
				seen[name] = true
			}
		}
		return true
	})
	return ok
}
