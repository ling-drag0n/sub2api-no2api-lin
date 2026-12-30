package protocol

import (
	"strconv"

	"github.com/cespare/xxhash/v2"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// DeriveResponsesAffinitySeed 为软选号和 SIWC HTTP 缓存计算首轮摘要。
// 追加历史、调用结果和单独的模型名不构成会话，也不参与硬续接。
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
	} else if input.IsArray() {
		prefix := true
		input.ForEach(func(_, item gjson.Result) bool {
			switch role := item.Get("role").Str; role {
			case "system", "developer":
				if prefix {
					write(role, responsesAffinityContent(item.Get("content")))
				}
				return true
			case "user":
				first = responsesAffinityContent(item.Get("content"))
				return false
			case "":
				if item.Get("type").Str == "input_text" {
					first = item.Get("text")
					return false
				}
			}
			prefix = false
			return true
		})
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
