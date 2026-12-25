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
	if (kind != "response.completed" && kind != "response.done") || !siwcUniqueSearchFrame(frame) {
		return nil
	}
	output := event.Get("response.output")
	if !output.IsArray() {
		return nil
	}
	var calls siwcSearchCalls
	seen := make(map[string]bool)
	output.ForEach(func(_, item gjson.Result) bool {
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

// 与 Dean 的 siwcUniqueFrame 相同的边界，仅用于留存续接证明的终态。
func siwcUniqueSearchFrame(body []byte) bool {
	if len(body) > 1<<20 || !utf8.Valid(body) || !json.Valid(body) {
		return false
	}
	nodes := siwcNodeLimit
	var unique func(gjson.Result, int) bool
	unique = func(value gjson.Result, depth int) bool {
		nodes--
		if nodes < 0 || depth > siwcDepthLimit {
			return false
		}
		if !value.IsObject() && !value.IsArray() {
			return true
		}
		seen := make(map[string]bool)
		ok := true
		value.ForEach(func(key, child gjson.Result) bool {
			if key.Type == gjson.String {
				if seen[key.Str] {
					ok = false
					return false
				}
				seen[key.Str] = true
			}
			ok = unique(child, depth+1)
			return ok
		})
		return ok
	}
	root := jsonview.ParseRaw(body)
	return root.IsObject() && unique(root, 0)
}
