package protocol

import (
	"strconv"

	"github.com/cespare/xxhash/v2"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// DeriveResponsesAffinitySeed 按请求前缀和首问计算会话摘要，追加历史不参与计算。
func DeriveResponsesAffinitySeed(c *gin.Context, body []byte) string {
	index := OpenAIRequestBodyIndexFor(c, body)
	input := index.Lookup("input")
	h := xxhash.New()
	write := func(name string, value gjson.Result) {
		_, _ = h.WriteString(name)
		// 深层工具 schema 可能超出流式扫描预算。撤销该字段的部分写入，
		// 按相同的 JSON 规范化规则解码，不丢掉整个会话。
		before := *h
		if !WriteCanonicalSeedJSON(h, value.Raw) {
			*h = before
			_, _ = h.WriteString(NormalizeCompatSeedJSONDecoded([]byte(value.Raw)))
		}
	}
	write("model", index.Lookup("model"))
	if tools := index.Lookup("tools"); tools.IsArray() && tools.Get("0").Exists() {
		write("tools", tools)
	}
	if instructions := index.Lookup("instructions"); instructions.Str != "" {
		write("instructions", instructions)
	}
	var first gjson.Result
	if input.Type == gjson.String {
		first = input
	} else {
		prefix := true
		visit := func(_, item gjson.Result) bool {
			role := item.Get("role").Str
			if role == "user" {
				first = responsesAffinityContent(item.Get("content"))
				return false
			}
			kind := item.Get("type").Str
			switch {
			case kind == "configuration_update":
				// 配置项不属于对话历史，不截断后续 system/developer 指令。
				return true
			case kind == "additional_tools":
				// 显式声明可省略 role 或使用 developer，不打断后续指令前缀。
				if tools := item.Get("tools"); tools.IsArray() && tools.Get("0").Exists() {
					write("additional_tools", tools)
				}
			case role == "system" || role == "developer":
				if prefix {
					write(role, responsesAffinityContent(item.Get("content")))
				}
			case role == "" && kind == "input_text":
				first = item.Get("text")
				return false
			default:
				prefix = false
			}
			return true
		}
		// 与出站适配一致，单个输入项和只含该项的数组使用同一首问。
		if input.IsObject() {
			visit(gjson.Result{}, input)
		} else if input.IsArray() {
			input.ForEach(visit)
		}
	}
	if !hasMeaningfulOpenAIContent(first) {
		return ""
	}
	write("user", first)
	return ContentSessionSeedPrefix + "responses:" + strconv.FormatUint(h.Sum64(), 16)
}

// 仅折叠单一纯文本块，保留混合内容、块顺序和额外字段。
func responsesAffinityContent(content gjson.Result) gjson.Result {
	if !content.IsArray() {
		return content
	}
	part := content.Get("0")
	if part.Get("type").Str != "input_text" || content.Get("1").Exists() {
		return content
	}
	fields := 0
	part.ForEach(func(_, _ gjson.Result) bool {
		fields++
		return fields <= 2
	})
	if text := part.Get("text"); fields == 2 && text.Type == gjson.String {
		return text
	}
	return content
}
