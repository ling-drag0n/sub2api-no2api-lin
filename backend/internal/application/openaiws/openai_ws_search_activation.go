package openaiws

import (
	"encoding/json"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/tidwall/gjson"
)

// WebSearchDeclared 同时识别标准 Responses 和 Lite 的 additional_tools。
func WebSearchDeclared(payload []byte) bool {
	view := gatewayprotocol.RequestJSONReadOnlyString(payload)
	if gatewayprotocol.OpenAIToolsContainWebSearch(gjson.Get(view, "tools")) {
		return true
	}
	input := gjson.Get(view, "input")
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		found = item.Get("type").Str == "additional_tools" && gatewayprotocol.OpenAIToolsContainWebSearch(item.Get("tools"))
		return !found
	})
	return found
}

// 仅在首次成功写出 response.create 后记录，预热和复用租约共用物理连接状态。
// 调用方持有 writeMu。
func (c *openAIWSConn) recordInitialWebSearch(value any) {
	var raw []byte
	switch payload := value.(type) {
	case json.RawMessage:
		raw = payload
	case []byte:
		raw = payload
	case map[string]any:
		if payload["type"] != "response.create" {
			return
		}
		c.responseCreateSent = true
		c.initialWebSearch = gatewayprotocol.OpenAIToolsContainWebSearch(payload["tools"])
		input, _ := payload["input"].([]any)
		for _, rawItem := range input {
			item, _ := rawItem.(map[string]any)
			if item["type"] == "additional_tools" && gatewayprotocol.OpenAIToolsContainWebSearch(item["tools"]) {
				c.initialWebSearch = true
				break
			}
		}
		return
	default:
		return
	}
	if OpenAIWSPayloadStringFromRaw(raw, "type") == "response.create" {
		c.responseCreateSent = true
		c.initialWebSearch = WebSearchDeclared(raw)
	}
}

func (l *OpenAIWSConnLease) InitializedWithoutWebSearch() bool {
	conn, err := l.activeConn()
	if err != nil {
		return false
	}
	conn.writeMu.Lock()
	defer conn.writeMu.Unlock()
	return conn.responseCreateSent && !conn.initialWebSearch
}
