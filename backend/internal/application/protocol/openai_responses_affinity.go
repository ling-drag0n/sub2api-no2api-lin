package protocol

import (
	"strconv"
	"strings"

	"github.com/cespare/xxhash/v2"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// DeriveResponsesAffinitySeeds 一次扫描，分别返回包含首问的选号摘要和不含首问的模板摘要。
// 模板仅用于上游缓存亲和，不授予续接权限。
func DeriveResponsesAffinitySeeds(c *gin.Context, body []byte) (conversation, template string) {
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
	hasPrefix := false
	if instructions := index.Lookup("instructions"); instructions.Str != "" {
		write("instructions", instructions)
		hasPrefix = strings.TrimSpace(instructions.Str) != ""
	}
	var first gjson.Result
	if input.Type == gjson.String {
		first = input
	} else if input.IsArray() {
		prefix := true
		input.ForEach(func(_, item gjson.Result) bool {
			role := item.Get("role").Str
			if role == "user" {
				first = responsesAffinityContent(item.Get("content"))
				return false
			}
			kind := item.Get("type").Str
			switch {
			case kind == "additional_tools":
				// 显式声明可省略 role 或使用 developer，不打断后续指令前缀。
				if tools := item.Get("tools"); tools.IsArray() && tools.Get("0").Exists() {
					write("additional_tools", tools)
				}
			case role == "system" || role == "developer":
				if prefix {
					content := responsesAffinityContent(item.Get("content"))
					write(role, content)
					hasPrefix = hasPrefix || hasMeaningfulOpenAIContent(content)
				}
			case role == "" && kind == "input_text":
				first = item.Get("text")
				return false
			default:
				prefix = false
			}
			return true
		})
	}
	if !hasMeaningfulOpenAIContent(first) {
		return "", ""
	}
	if hasPrefix {
		template = ContentSessionSeedPrefix + "template:" + strconv.FormatUint(h.Sum64(), 16)
	}
	write("user", first)
	return ContentSessionSeedPrefix + "responses:" + strconv.FormatUint(h.Sum64(), 16), template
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
