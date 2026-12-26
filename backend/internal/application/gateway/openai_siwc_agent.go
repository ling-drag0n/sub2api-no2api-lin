package gateway

import (
	"strings"

	"github.com/tidwall/gjson"
)

func siwcHasAgentMessage(body []byte) bool {
	input := gjson.GetBytes(body, "input")
	if input.IsObject() {
		return input.Get("type").Str == "agent_message"
	}
	found := false
	input.ForEach(func(_, item gjson.Result) bool {
		found = item.Get("type").Str == "agent_message"
		return !found
	})
	return found
}

// 对应 DeanZFC siwcAgentMessageText 的纯文本分支。保留整个文本回合，
// 不解释 encrypted_content，也不让路由元数据或原 role 提升消息权限。
func siwcAgentMessageText(item gjson.Result) (string, bool) {
	valid := true
	item.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "type", "content":
		case "id", "author", "recipient", "role":
			valid = value.Type == gjson.String
		default:
			valid = false
		}
		return valid
	})
	if !valid {
		return "", false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return content.Str, strings.TrimSpace(content.Str) != ""
	}
	if !content.IsArray() {
		return "", false
	}
	var text strings.Builder
	content.ForEach(func(_, part gjson.Result) bool {
		if !part.IsObject() || !httpToolFieldsOnly(part, "type", "text") || part.Get("text").Type != gjson.String {
			valid = false
			return false
		}
		switch part.Get("type").Str {
		case "input_text", "output_text", "text":
			_, _ = text.WriteString(part.Get("text").Str)
		default:
			valid = false
		}
		return valid
	})
	value := text.String()
	return value, valid && strings.TrimSpace(value) != ""
}
