package protocol

import (
	"strings"

	"github.com/tidwall/gjson"
)

// OpenAIToolsContainWebSearch 同时用于 HTTP 转换和 WS 首帧判定。
// 只检查内置工具类型，不把名为 web_search 的普通函数算作搜索。
func OpenAIToolsContainWebSearch(tools any) bool {
	isSearch := func(kind string) bool {
		return strings.HasPrefix(strings.TrimSpace(kind), "web_search")
	}
	switch list := tools.(type) {
	case []any:
		for _, raw := range list {
			tool, _ := raw.(map[string]any)
			if isSearch(FirstNonEmptyString(tool["type"])) {
				return true
			}
		}
	case gjson.Result:
		if list.IsArray() {
			found := false
			list.ForEach(func(_, tool gjson.Result) bool {
				found = isSearch(tool.Get("type").Str)
				return !found
			})
			return found
		}
	}
	return false
}
