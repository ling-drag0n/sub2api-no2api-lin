package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	httpWSSessionOutputMaxItems = 2048
	httpWSSessionOutputMaxBytes = 8 << 20
)

// 正文只在当前 turn 内有界留存；CompleteHTTPWSSessionTurn 将其转为摘要后，
// socket checkpoint 不保留模型文本、工具参数或推理密文。
type httpWSSessionOutputCollector struct {
	items     []httpWSSessionOutputItem
	bytes     int
	completed bool
	invalid   bool
}

type httpWSSessionOutputItem struct {
	raw       json.RawMessage
	digest    string
	id        [sha256.Size]byte
	callID    [sha256.Size]byte
	hasID     bool
	hasCallID bool
	done      bool
}

func (c *httpWSSessionOutputCollector) Observe(message []byte, eventType string) {
	if c.invalid {
		return
	}
	switch eventType {
	case "response.failed", "response.incomplete", "error":
		c.invalidate()
		return
	case "response.output_item.added", "response.output_item.done", "response.completed", "response.done":
	default:
		return
	}
	if c.completed || len(message) > httpWSSessionOutputMaxBytes || !gjson.ValidBytes(message) {
		c.invalidate()
		return
	}
	root := gjson.ParseBytes(message)
	if hasDuplicateJSONObjectKeys(root) {
		c.invalidate()
		return
	}
	if eventType == "response.completed" || eventType == "response.done" {
		response := root.Get("response")
		status := response.Get("status")
		if !response.IsObject() || hasDuplicateJSONObjectKeys(response) || (status.Exists() && status.Str != "completed" && !(eventType == "response.done" && status.Str == "done")) ||
			(response.Get("error").Exists() && response.Get("error").Type != gjson.Null) ||
			(response.Get("incomplete_details").Exists() && response.Get("incomplete_details").Type != gjson.Null) ||
			(root.Get("error").Exists() && root.Get("error").Type != gjson.Null) {
			c.invalidate()
			return
		}
		if !c.mergeTerminal(response.Get("output")) {
			c.invalidate()
			return
		}
		c.completed = true
		return
	}
	index := root.Get("output_index")
	if index.Type != gjson.Number || index.Float() != float64(index.Int()) || index.Int() < 0 || index.Int() >= httpWSSessionOutputMaxItems {
		c.invalidate()
		return
	}
	i := int(index.Int())
	for len(c.items) <= i {
		c.items = append(c.items, httpWSSessionOutputItem{})
	}
	item := root.Get("item")
	if !item.IsObject() {
		c.invalidate()
		return
	}
	id, hasID := httpWSSessionOutputID(item.Get("id"))
	previous := c.items[i]
	if previous.done || (previous.hasID && (!hasID || previous.id != id)) {
		c.invalidate()
		return
	}
	if eventType == "response.output_item.added" {
		if hasDuplicateJSONObjectKeys(item) {
			c.invalidate()
			return
		}
		c.items[i].id, c.items[i].hasID = id, hasID
		return
	}
	completed, ok := httpWSSessionOutputFingerprint(item)
	if !ok || c.bytes+len(item.Raw) > httpWSSessionOutputMaxBytes {
		c.invalidate()
		return
	}
	completed.raw = bytes.Clone([]byte(item.Raw))
	c.items[i] = completed
	c.bytes += len(completed.raw)
}

// output=[] 是合法的稀疏终态，已结束的项目仍按 output_index 复原。
// 非空终态与已观察项目逐项交叉校验，身份和顺序有歧义时只关闭续链优化。
func (c *httpWSSessionOutputCollector) mergeTerminal(output gjson.Result) bool {
	if !output.IsArray() && (output.Exists() || len(c.items) == 0) {
		return false
	}
	terminal := output.Array()
	if len(terminal) > httpWSSessionOutputMaxItems {
		return false
	}
	positions := make(map[[sha256.Size]byte]int, len(c.items))
	for i, item := range c.items {
		if item.hasID {
			if _, duplicate := positions[item.id]; duplicate {
				return false
			}
			positions[item.id] = i
		}
	}
	lastIndex := -1
	for i, raw := range terminal {
		item, ok := httpWSSessionOutputFingerprint(raw)
		if !ok {
			return false
		}
		index, found := positions[item.id]
		if !item.hasID || !found {
			index = i
			if len(terminal) < len(c.items) && (i >= len(c.items) || !c.items[i].done || c.items[i].digest != item.digest) {
				return false
			}
		}
		if index <= lastIndex {
			return false
		}
		lastIndex = index
		for len(c.items) <= index {
			c.items = append(c.items, httpWSSessionOutputItem{})
		}
		previous := c.items[index]
		if (previous.done && previous.digest != item.digest) || (previous.hasID && (!item.hasID || previous.id != item.id)) {
			return false
		}
		if !previous.done {
			if c.bytes+len(raw.Raw) > httpWSSessionOutputMaxBytes {
				return false
			}
			item.raw = bytes.Clone([]byte(raw.Raw))
			c.items[index] = item
			c.bytes += len(item.raw)
		}
		if item.hasID {
			positions[item.id] = index
		}
	}
	ids := make(map[[sha256.Size]byte]bool, len(c.items))
	calls := make(map[[sha256.Size]byte]bool)
	for _, item := range c.items {
		if !item.done || (item.hasID && ids[item.id]) || (item.hasCallID && calls[item.callID]) {
			return false
		}
		if item.hasID {
			ids[item.id] = true
		}
		if item.hasCallID {
			calls[item.callID] = true
		}
	}
	return true
}

func httpWSSessionOutputFingerprint(item gjson.Result) (httpWSSessionOutputItem, bool) {
	if !item.IsObject() || hasDuplicateJSONObjectKeys(item) {
		return httpWSSessionOutputItem{}, false
	}
	if status := item.Get("status"); status.Exists() && status.Type != gjson.Null && status.Str != "completed" && !httpWSSessionNativeOutputType(item.Get("type").Str) {
		return httpWSSessionOutputItem{}, false
	}
	digest, selfContained, err := httpWSSessionItemDigest(json.RawMessage(item.Raw))
	if err != nil || !selfContained {
		return httpWSSessionOutputItem{}, false
	}
	result := httpWSSessionOutputItem{digest: digest, done: true}
	result.id, result.hasID = httpWSSessionOutputID(item.Get("id"))
	if item.Get("id").Exists() && !result.hasID {
		return result, false
	}
	switch item.Get("type").Str {
	case "function_call_output", "custom_tool_call_output":
		return result, false // 工具结果属于客户端 input，不能由模型 output 建立来源。
	case "function_call", "custom_tool_call", "local_shell_call", "tool_search_call":
		if item.Get("type").Str == "tool_search_call" && item.Get("execution").Str == "server" {
			break
		}
		result.callID, result.hasCallID = httpWSSessionOutputID(item.Get("call_id"))
		if !result.hasCallID {
			return result, false
		}
	case "tool_search_output":
		if item.Get("execution").Str != "server" {
			return result, false
		}
	}
	return result, true
}

func httpWSSessionNativeOutputType(kind string) bool {
	switch kind {
	case "agent_message", "local_shell_call", "tool_search_call", "tool_search_output", "web_search_call", "image_generation_call", "context_compaction", "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

func httpWSSessionOutputID(value gjson.Result) ([sha256.Size]byte, bool) {
	if value.Type != gjson.String || strings.TrimSpace(value.Str) == "" {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256([]byte(value.Str)), true
}

func (c *httpWSSessionOutputCollector) Output() (json.RawMessage, bool) {
	if !c.completed || c.invalid {
		return nil, false
	}
	items := make([]json.RawMessage, len(c.items))
	for i, item := range c.items {
		items[i] = item.raw
	}
	output, err := json.Marshal(items)
	return output, err == nil
}

func (c *httpWSSessionOutputCollector) invalidate() {
	c.invalid = true
	c.items = nil
	c.bytes = 0
}
