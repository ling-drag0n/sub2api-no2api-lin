package gateway

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	siwcHistoryHeader      = "X-Sub2API-Tool-History"
	siwcHistoryThreshold   = 8 << 20
	siwcHistoryOutputLimit = 64 << 10
	siwcHistoryItemLimit   = 16 << 10
	siwcDuplicatePrefix    = "[Duplicate historical tool output"
)

// 沿用 DeanZFC 的历史边界和精确匹配规则。只在显式请求时替换重复输出，
// 在最终出站 input 上生成下标，原件和其余字段逐字节保留。
func reduceSIWCHistoryForRequest(c *gin.Context, body []byte) []byte {
	if len(body) < siwcHistoryThreshold || c == nil || c.Request == nil || c.GetHeader(siwcHistoryHeader) != "dedup" || c.GetBool(siwcAgentHistoryKey) {
		return body
	}
	root := jsonview.ParseRaw(body)
	raw := root.Get("input")
	if !raw.IsArray() || root.Get("previous_response_id").Exists() || root.Get("generate").Type == gjson.False ||
		raw.Get("#").Int() > siwcHistoryItemLimit {
		return body
	}
	var input []any
	if decodeOpenAIJSONUseNumber(body[raw.Index:raw.Index+len(raw.Raw)], &input) != nil {
		return body
	}
	for _, value := range input {
		if item, _ := value.(map[string]any); item["type"] == "agent_message" {
			return body
		}
	}

	outputs := siwcHistoricalOutputs(input)
	first := make(map[string]int, len(outputs))
	var items []gjson.Result
	var edits []jsonview.Edit
	for _, i := range outputs {
		item, ok := input[i].(map[string]any)
		if !ok {
			return body
		}
		text, ok := item["output"].(string)
		if !ok {
			return body
		}
		source, ok := first[text]
		if !ok {
			first[text] = i
			continue
		}
		if items == nil {
			items = raw.Array()
		}
		marker := fmt.Sprintf("%s, identical to input[%d].output (%d UTF-8 bytes)]", siwcDuplicatePrefix, source, len(text))
		edit, ok := jsonview.NewEdit(items[i].Get("output"), strconv.Quote(marker))
		if !ok {
			return body
		}
		edits = append(edits, edit)
	}
	if reduced, ok := jsonview.Apply(body, edits); ok {
		return reduced
	}
	return body
}

func siwcHistoricalOutputs(input []any) []int {
	refs := make(map[string]bool)
	start, latestUser := 0, -1
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		switch item["type"] {
		case nil, "message":
			if item["role"] == "user" {
				latestUser = i
			}
		case "item_reference":
			id, _ := item["id"].(string)
			refs[id] = true
		case "compaction", "compaction_summary":
			// The scope of a native summary is opaque. Never infer coverage
			// or make a duplicate point across a compaction boundary.
			start = i + 1
		case "function_call_output", "custom_tool_call_output":
			if text, _ := item["output"].(string); strings.HasPrefix(text, siwcDuplicatePrefix) {
				return nil // Don't excerpt an earlier pass's retained source.
			}
		}
	}
	var outputs []int
	var pending map[string]map[string]any
	confirmed := 0
	for i := start; i <= latestUser; i++ {
		item, _ := input[i].(map[string]any)
		id, _ := item["call_id"].(string)
		switch item["type"] {
		case nil, "message":
			if item["role"] != "user" {
				continue
			}
			// Only a final reply immediately before the next user closes
			// the turn. Further tool steps may precede a steering message.
			if len(outputs) > confirmed && len(pending) == 0 {
				previous, _ := input[i-1].(map[string]any)
				if siwcHistoryFinalReply(previous) {
					confirmed = len(outputs)
				}
			}
			outputs = outputs[:confirmed]
			pending = make(map[string]map[string]any)
		case "function_call", "custom_tool_call":
			if pending != nil && id != "" {
				pending[id] = item
			}
		case "function_call_output", "custom_tool_call_output":
			call := pending[id]
			delete(pending, id)
			if call != nil && siwcHistoryPlainOutput(call, item, refs) {
				outputs = append(outputs, i)
			}
		}
	}
	return outputs
}

func siwcHistoryFinalReply(item map[string]any) bool {
	if item["role"] != "assistant" || (item["type"] != nil && item["type"] != "message") ||
		(item["status"] != nil && item["status"] != "completed") ||
		(item["phase"] != nil && item["phase"] != "final_answer") ||
		(item["status"] != "completed" && item["phase"] != "final_answer") {
		return false
	}
	switch content := item["content"].(type) {
	case string:
		return strings.TrimSpace(content) != ""
	case []any:
		for _, raw := range content {
			part, _ := raw.(map[string]any)
			text, _ := part["text"].(string)
			if part["type"] == "output_text" && strings.TrimSpace(text) != "" {
				return true
			}
		}
	}
	return false
}

func siwcHistoryPlainOutput(call, item map[string]any, refs map[string]bool) bool {
	text, _ := item["output"].(string)
	if len(text) < siwcHistoryOutputLimit {
		return false
	}
	for _, v := range []map[string]any{call, item} {
		id, _ := v["id"].(string)
		if refs[id] || v["encrypted_content"] != nil || v["encrypted_function_args"] != nil ||
			(v["status"] != nil && v["status"] != "completed") {
			return false
		}
	}
	for key := range item {
		switch key {
		case "type", "call_id", "id", "status", "output":
		default:
			return false
		}
	}
	// Be conservative with JSON, XML, data URLs and opaque payloads.
	s := strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	if s == "" || strings.IndexByte("{[\"<", s[0]) >= 0 ||
		(len(s) >= 5 && strings.EqualFold(s[:5], "data:")) ||
		strings.Trim(s, "0123456789-+.eE") == "" || strings.Contains(s, "gAAAAA") {
		return false
	}
	return utf8.ValidString(text) && strings.IndexByte(text, 0) == -1 && !strings.Contains(text, "\ufffd")
}
