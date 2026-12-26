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

// 对应 DeanZFC siwcAgentMessageText 的纯文本分支。保留可见文本回合，
// 忽略子代理携带的 opaque/媒体片段和路由元数据；不解释 encrypted_content，
// 也不让原 role 提升消息权限。只有完全没有可见文本时才拒绝该 item。
func siwcAgentMessageText(item gjson.Result) (string, bool) {
	if !item.IsObject() {
		return "", false
	}
	// These fields affect routing/lineage only. Keep rejecting malformed values
	// while ignoring additional metadata emitted by delegated Codex turns.
	for _, key := range []string{"id", "author", "recipient", "role"} {
		value := item.Get(key)
		if value.Exists() && value.Type != gjson.String {
			return "", false
		}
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
		if !part.IsObject() {
			return true
		}
		switch part.Get("type").Str {
		case "input_text", "output_text", "text":
			if part.Get("text").Type == gjson.String {
				_, _ = text.WriteString(part.Get("text").Str)
			}
		}
		// encrypted_content, images, files and unknown delegated fragments are
		// intentionally opaque; visible text collected above remains usable.
		return true
	})
	value := text.String()
	return value, strings.TrimSpace(value) != ""
}
