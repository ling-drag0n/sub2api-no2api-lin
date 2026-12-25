package gateway

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/tidwall/gjson"
)

const siwcSearchCallLimit = 64

type siwcSearchCalls map[string]bool

// 调用方先确认响应 ID 与同一连接的成功终态匹配，再保留小型调用 ID 集合。
// 移植 DeanZFC 9db5762d 的纯函数，不引入另一套连接注册表。
func siwcTerminalSearchCalls(frame []byte) siwcSearchCalls {
	event := jsonview.ParseRaw(frame)
	kind := event.Get("type").Str
	if (kind != "response.completed" && kind != "response.done") || !siwcUnambiguousTerminalEnvelope(frame) {
		return nil
	}
	output := event.Get("response.output")
	if !output.IsArray() {
		return nil
	}
	var calls siwcSearchCalls
	seen := make(map[string]bool)
	output.ForEach(func(_, item gjson.Result) bool {
		if hasDuplicateJSONObjectKeys(item) {
			calls = nil
			return false
		}
		id := item.Get("call_id").Str
		if id == "" {
			return true
		}
		if len(id) > 256 || strings.TrimSpace(id) != id || len(seen) >= siwcSearchCallLimit || seen[id] {
			calls = nil
			return false
		}
		seen[id] = true
		if item.Get("type").Str != "function_call" || item.Get("name").Str != "tool_search" ||
			item.Get("namespace").Exists() {
			return true
		}
		if status := item.Get("status"); status.Exists() && status.Str != "completed" {
			return true
		}
		if calls == nil {
			calls = make(siwcSearchCalls)
		}
		calls[strings.Clone(id)] = true
		return true
	})
	return calls
}

// 对应 Dean siwcContinuationResponseID 的终态身份边界，而非用于文本摘要的
// siwcUniqueFrame。只解释 envelope；长正文及不透明扩展不影响已交付响应的 ID。
func siwcUnambiguousTerminalEnvelope(body []byte) bool {
	if !utf8.Valid(body) || !json.Valid(body) {
		return false
	}
	root := jsonview.ParseRaw(body)
	response := root.Get("response")
	return root.IsObject() && response.IsObject() &&
		!hasDuplicateJSONObjectKeys(root) && !hasDuplicateJSONObjectKeys(response)
}
