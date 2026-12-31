package openaiws

import (
	"encoding/json"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/tidwall/gjson"
)

// WSJSONUnambiguous 校验已解析的 JSON，避免提取字段和重建历史时对重复键取值不同。
func WSJSONUnambiguous(value gjson.Result) bool {
	return replayValueSafe(value, 0, false)
}

// 只有跨账号重放输入才需要拒绝属于原账号的文件、资源及加密上下文。
func replayValueSafe(value gjson.Result, depth int, portable bool) bool {
	if depth > 128 {
		return false
	}
	if !value.IsObject() && !value.IsArray() {
		return true
	}
	var keys map[string]struct{}
	if value.IsObject() {
		keys = make(map[string]struct{})
	}
	ok := true
	value.ForEach(func(key, child gjson.Result) bool {
		if keys != nil {
			if _, exists := keys[key.Str]; exists {
				ok = false
				return false
			}
			keys[key.Str] = struct{}{}
			if portable {
				switch key.Str {
				case "file_id", "file_data", "image_url", "vector_store_ids", "container", "encrypted_content":
					ok = false
				case "type":
					ok = strings.TrimSpace(child.Str) != "item_reference" && child.Str != "input_image" && child.Str != "input_file"
				}
			}
		}
		ok = ok && replayValueSafe(child, depth+1, portable)
		return ok
	})
	return ok
}

func ReplayItemsPortable(items []json.RawMessage) bool {
	var pairs gatewayprotocol.ReplayToolPairs
	for _, item := range items {
		raw := gatewayprotocol.RequestJSONReadOnlyString(item)
		value := gjson.Parse(raw)
		if !gjson.Valid(raw) || !replayValueSafe(value, 0, true) {
			return false
		}
		kind := value.Get("type").Str
		isOutput := gatewayprotocol.IsCodexToolCallOutputItemType(kind)
		if !isOutput && !gatewayprotocol.IsCodexToolCallContextItemType(kind) {
			continue
		}
		id := value.Get("call_id").Str
		if gatewayprotocol.IsStandaloneNamedFunctionCallOutput(kind, id, value.Get("name").Str) ||
			((kind == "tool_search_call" || kind == "tool_search_output") && value.Get("execution").Str == "server") {
			continue
		}
		if isOutput && !value.Get("output").Exists() && (kind != "tool_search_output" || !value.Get("tools").IsArray()) {
			return false
		}
		if !pairs.Add(kind, id) {
			return false
		}
	}
	return pairs.Complete()
}

// ReplayToolsPortable 仅允许自包含的函数声明，不能把托管工具资源迁移到另一账号。
func ReplayToolsPortable(tools gjson.Result) bool {
	if !tools.Exists() || tools.Type == gjson.Null {
		return true
	}
	if !tools.IsArray() {
		return false
	}
	for _, tool := range tools.Array() {
		if !tool.IsObject() || tool.Get("type").String() != "function" || strings.TrimSpace(tool.Get("name").String()) == "" {
			return false
		}
		known := true
		tool.ForEach(func(key, value gjson.Result) bool {
			switch key.Str {
			case "type", "name", "description", "strict", "defer_loading":
			case "parameters":
				known = value.IsObject()
			default:
				known = false
			}
			return known
		})
		if !known {
			return false
		}
	}
	return true
}
