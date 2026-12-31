package gateway

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	coderws "github.com/coder/websocket"
	"github.com/tidwall/gjson"
)

const (
	openAIWSBridgeHistoryLimit        = 64 << 20
	openAIWSBridgeProcessHistoryLimit = 512 << 20
	// 单份序列包含切片元素和去重开销；持有本地续接、跨账号重放两份时按两倍预留。
	bridgeReplayItemOverhead          = 64
	openAIWSBridgeHistoryItemOverhead = 2 * bridgeReplayItemOverhead
)

var openAIWSBridgeProcessHistoryBytes atomic.Int64

// Reservations belong to one connection. The bridge serializes callbacks
// and the duplex relay holds its history lock. Both use the same process cap.
type openAIWSBridgeHistoryBudget struct {
	bytes int64
}

func (b *openAIWSBridgeHistoryBudget) reserve(size int64) bool {
	if size > openAIWSBridgeHistoryLimit-b.bytes {
		return false
	}
	for {
		current := openAIWSBridgeProcessHistoryBytes.Load()
		if size > openAIWSBridgeProcessHistoryLimit-current {
			return false
		}
		if openAIWSBridgeProcessHistoryBytes.CompareAndSwap(current, current+size) {
			b.bytes += size
			return true
		}
	}
}

func (b *openAIWSBridgeHistoryBudget) reset() {
	b.release(b.bytes)
}

func (b *openAIWSBridgeHistoryBudget) release(size int64) {
	if size != 0 {
		openAIWSBridgeProcessHistoryBytes.Add(-size)
		b.bytes -= size
	}
}

func (b *openAIWSBridgeHistoryBudget) reserveInput(payload []byte) bool {
	input := gjson.Get(gatewayprotocol.RequestJSONReadOnlyString(payload), "input")
	if !input.Exists() {
		return true
	}
	size := int64(len(input.Raw))
	if size > openAIWSBridgeHistoryLimit-b.bytes {
		return false
	}
	if input.IsArray() {
		input.ForEach(func(_, _ gjson.Result) bool {
			size += openAIWSBridgeHistoryItemOverhead
			return size <= openAIWSBridgeHistoryLimit-b.bytes
		})
	} else {
		if input.Type == gjson.String {
			// Encoding a decoded string may expand HTML characters to escapes.
			size *= 6
		}
		size += openAIWSBridgeHistoryItemOverhead
	}
	return b.reserve(size)
}

func openAIWSBridgeHistoryCloseError() error {
	return openaiws.NewOpenAIWSClientCloseError(coderws.StatusTryAgainLater,
		"bridge replay history unavailable; reconnect and send full input",
		errors.New("openai websocket HTTP bridge replay history exceeded"))
}

// 流片段只能证明客户端收到过输出，不能直接作为下一轮输入。每项只记一次
// 身份，不拼接正文。优先使用 item_id，缺少 ID 时才使用 output_index。
type openAIWSOutputRef struct {
	id    string
	index int
}

type openAIWSOutputCoverage struct {
	pending map[openAIWSOutputRef]string
	idBytes int
}

func replayFragmentType(kind string) string {
	switch kind {
	case "response.output_text.delta", "response.output_text.done", "response.refusal.delta", "response.refusal.done":
		return "message"
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		return "function_call"
	case "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
		return "custom_tool_call"
	default:
		return ""
	}
}

func (c *openAIWSOutputCoverage) track(kind string, message []byte) bool {
	want := replayFragmentType(kind)
	if want == "" {
		return true
	}
	raw := gatewayprotocol.RequestJSONReadOnlyString(message)
	if strings.HasSuffix(kind, ".delta") && gjson.Get(raw, "delta").Raw == `""` {
		return true
	}
	ref := openAIWSOutputRef{id: gjson.Get(raw, "item_id").Str}
	if ref.id == "" {
		index, ok := openAIMessageEventIndex(message)
		if !ok {
			return false
		}
		ref.index = index
	}
	if existing, ok := c.pending[ref]; ok {
		return existing == want
	}
	if len(c.pending) >= openaiws.OpenAIWSAccountFailoverReplayMaxItems || c.idBytes+len(ref.id) > openaiws.OpenAIWSAccountFailoverReplayMaxBytes {
		return false
	}
	if c.pending == nil {
		c.pending = make(map[openAIWSOutputRef]string)
	}
	ref.id = strings.Clone(ref.id)
	c.idBytes += len(ref.id)
	c.pending[ref] = want
	return true
}

// 收到过正文的项目不能被同 ID 的空壳替代。这里只核对回放所需的字段，
// 不要求流片段逐字等于终态，服务端可以修订最终内容。
func replayFragmentCovered(item gjson.Result, kind string) bool {
	if kind == "" || item.Get("type").Str != kind || !completedBridgeItem(item) {
		return false
	}
	switch kind {
	case "function_call":
		return item.Get("call_id").Str != "" && item.Get("arguments").Str != ""
	case "custom_tool_call":
		return item.Get("call_id").Str != "" && item.Get("input").Str != ""
	default:
		content := item.Get("content")
		if content.Str != "" || item.Get("text").Str != "" {
			return true
		}
		found := false
		content.ForEach(func(_, part gjson.Result) bool {
			found = part.Get("text").Str != "" || part.Get("refusal").Str != ""
			return !found
		})
		return found
	}
}

func (c *openAIWSOutputCoverage) coveredBy(items []json.RawMessage, done map[int]int) bool {
	if len(c.pending) == 0 {
		return true
	}
	// 有索引的稀疏终态按原始 output_index 查，其余按最终数组位置查。
	for i, raw := range items {
		item := gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(raw))
		ref := openAIWSOutputRef{id: item.Get("id").Str}
		if ref.id != "" && replayFragmentCovered(item, c.pending[ref]) {
			delete(c.pending, ref)
		}
		ref = openAIWSOutputRef{index: i}
		if done == nil && replayFragmentCovered(item, c.pending[ref]) {
			delete(c.pending, ref)
		}
	}
	for ref, kind := range c.pending {
		pos, ok := done[ref.index]
		if ref.id != "" || !ok || !replayFragmentCovered(gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(items[pos])), kind) {
			return false
		}
	}
	return true
}

// 无存储的桥接只用客户端实际收到的输出续接，
// 不把未交付的上游事件、失败响应或断连后的计费尾流写回历史。
type openAIWSBridgeDelivery struct {
	coverage openAIWSOutputCoverage
	budget   *openAIWSBridgeHistoryBudget
	done     map[int]int // output_index → 交付顺序
	output   []json.RawMessage
	parent   string
	lost     bool
}

func (d *openAIWSBridgeDelivery) record(message []byte) {
	if d.lost {
		return
	}
	event := gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(message))
	switch kind := event.Get("type").Str; kind {
	case "response.output_item.done":
		index, ok := openAIMessageEventIndex(message)
		item := event.Get("item")
		if !completedBridgeItem(item) || (!ok && event.Get("output_index").Exists()) {
			return
		}
		if ok {
			if pos, exists := d.done[index]; exists {
				d.budget.release(int64(len(d.output[pos]) + openAIWSBridgeHistoryItemOverhead))
				d.output[pos] = d.keep(item)
				return
			}
			if d.done == nil {
				d.done = make(map[int]int)
			}
			d.done[index] = len(d.output)
		}
		d.output = append(d.output, d.keep(item))
	case "response.completed", "response.done":
		response := event.Get("response")
		parent := openAIWSCompletedParentID(kind, response)
		if parent == "" || response.Get("incomplete_details").Type != gjson.Null ||
			!utf8.Valid(message) || !gjson.ValidBytes(message) || !openaiws.WSJSONUnambiguous(event) {
			return
		}
		// 非空终态替换草稿。否则按完整索引排序，兼容缺索引的上游按交付顺序回放。
		output := response.Get("output")
		if output.IsArray() && output.Get("0").Exists() {
			for _, raw := range d.output {
				d.budget.release(int64(len(raw) + openAIWSBridgeHistoryItemOverhead))
			}
			d.output, d.done = nil, nil
			output.ForEach(func(_, item gjson.Result) bool {
				if completedBridgeItem(item) {
					d.output = append(d.output, d.keep(item))
				}
				return !d.lost
			})
		}
		if d.lost || !d.coverage.coveredBy(d.output, d.done) {
			d.lost = true
			return
		}
		d.output = orderedReplayItems(d.output, d.done)
		d.done = nil
		d.parent = parent
		d.deduplicate()
	default:
		d.lost = !d.coverage.track(kind, message)
	}
}

func orderedReplayItems(items []json.RawMessage, positions map[int]int) []json.RawMessage {
	if len(items) < 2 || len(positions) != len(items) {
		return items
	}
	ordered := make([]json.RawMessage, 0, len(items))
	for _, index := range slices.Sorted(maps.Keys(positions)) {
		ordered = append(ordered, items[positions[index]])
	}
	return ordered
}

func completedBridgeItem(item gjson.Result) bool {
	status := item.Get("status").String()
	return item.IsObject() && strings.TrimSpace(item.Get("type").Str) != "" && (status == "" || status == "completed")
}

func (d *openAIWSBridgeDelivery) keep(item gjson.Result) json.RawMessage {
	if !d.budget.reserve(int64(len(item.Raw) + openAIWSBridgeHistoryItemOverhead)) {
		d.lost = true
		return nil
	}
	return json.RawMessage(item.Raw)
}

func (d *openAIWSBridgeDelivery) deduplicate() {
	if len(d.output) < 2 {
		return
	}
	seen := make(map[string]struct{}, len(d.output))
	d.output = slices.DeleteFunc(d.output, func(raw json.RawMessage) bool {
		item := gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(raw))
		key := item.Get("id").Str
		if key == "" {
			if call := item.Get("call_id").Str; call != "" {
				key = item.Get("type").Str + "\x00" + call
			} else {
				key = item.Raw
			}
		}
		if _, exists := seen[key]; exists {
			d.budget.release(int64(len(raw) + openAIWSBridgeHistoryItemOverhead))
			return true
		}
		seen[key] = struct{}{}
		return false
	})
}

// Consume the command only after a successful turn. Both replay windows use
// the final sealed summary and all following configuration updates.
func (b *openAIWSBridgeHistoryBudget) compact(input, alternate, output []json.RawMessage) ([]json.RawMessage, []json.RawMessage, bool) {
	trigger := func(items []json.RawMessage) bool {
		return len(items) > 0 && gjson.Get(gatewayprotocol.RequestJSONReadOnlyString(items[len(items)-1]), "type").Str == "compaction_trigger"
	}
	if !trigger(input) {
		return input, alternate, false
	}
	for i := len(output) - 1; i >= 0; i-- {
		item := gjson.Parse(gatewayprotocol.RequestJSONReadOnlyString(output[i]))
		if gatewayprotocol.IsOpenAICompactionType(item.Get("type").Str) && item.Get("encrypted_content").Str != "" {
			window := slices.Clone(output[i:])
			var retained int64
			for _, raw := range window {
				retained += int64(len(raw) + openAIWSBridgeHistoryItemOverhead)
			}
			if retained < b.bytes {
				b.release(b.bytes - retained)
			}
			return window, slices.Clone(window), true
		}
	}
	if trigger(alternate) {
		alternate = alternate[: len(alternate)-1 : len(alternate)-1]
	}
	return input[: len(input)-1 : len(input)-1], alternate, false
}
