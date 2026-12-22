package gateway

import (
	"strconv"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 完整终态可以单独出现，但不能与已收到的调用冲突。缺失终态输出时，
// 只有同一响应连续、成对的 added/done 原件可以补全，绝不猜测 delta。
type httpToolSSEItems struct {
	response string
	items    []httpToolSSEItem
	size     int
	unpaired bool
	terminal bool
	invalid  bool
}

type httpToolSSEItem struct {
	raw       string // added，收到 done 并核对后由 done 替换
	arguments string // 可选的 function_call_arguments.done，核对后立即释放
	done      bool
}

func observeHTTPToolFrame(c *gin.Context, kind string, data []byte) {
	switch kind {
	case "response.created", "response.output_item.added", "response.output_item.done", "response.function_call_arguments.done":
	default:
		if !openAIStreamEventTypeIsTerminal(kind) && kind != "error" {
			return
		}
	}
	t := activeHTTPToolTurn(c)
	if t == nil || t.slot == nil || !t.input.Exists() {
		return
	}
	// 客户端可能已经按中间帧执行工具。终态若与之矛盾，两边的 ID 都需防复用。
	root := jsonview.ParseRaw(data)
	switch kind {
	case "response.output_item.added", "response.output_item.done":
		t.slot.noteCall(root.Get("item.call_id").Str)
	case "response.function_call_arguments.done":
		t.slot.noteCall(root.Get("call_id").Str)
	case "response.completed", "response.done":
		root.Get("response.output").ForEach(func(_, item gjson.Result) bool {
			t.slot.noteCall(item.Get("call_id").Str)
			return len(t.slot.issued) <= httpToolHistoryMaxCalls
		})
	}
	if !t.frames.invalid && !t.frames.observe(kind, data) {
		t.frames = httpToolSSEItems{invalid: true}
	}
}

func (f *httpToolSSEItems) observe(kind string, data []byte) bool {
	root := jsonview.ParseRaw(data)
	if f.terminal || root.Get("type").Str != kind || hasDuplicateJSONObjectKeys(root) || !gjson.ValidBytes(data) {
		return false
	}
	switch kind {
	case "response.output_item.added", "response.output_item.done", "response.function_call_arguments.done":
		return f.observeItem(kind, root)
	case "response.created", "response.completed", "response.done":
	default:
		return false
	}
	response := root.Get("response")
	id := response.Get("id").Str
	if declared := root.Get("response_id"); declared.Exists() && declared.Str != id {
		return false
	}
	if id == "" || len(id) > httpToolHistoryBytes || hasDuplicateJSONObjectKeys(response) ||
		(f.response != "" && id != f.response) {
		return false
	}
	if kind == "response.created" {
		if f.response != "" || len(f.items) != 0 {
			return false
		}
		f.response = strings.Clone(id)
		return true
	}
	f.terminal = true
	output := response.Get("output")
	return !output.Exists() || (output.IsArray() && (output.Get("#").Int() == 0 || f.matches(output, false)))
}

func (f *httpToolSSEItems) observeItem(kind string, root gjson.Result) bool {
	if f.response == "" {
		f.unpaired = true // 无 created 时仍可核对完整终态，但不能重建。
	}
	if id := root.Get("response_id"); id.Exists() {
		if id.Str == "" || len(id.Str) > httpToolHistoryBytes || (f.response != "" && id.Str != f.response) {
			return false
		}
		if f.response == "" {
			f.response = strings.Clone(id.Str)
		}
	}
	index := root.Get("output_index")
	i := int(index.Int())
	if index.Type != gjson.Number || index.Raw != strconv.Itoa(i) || i < 0 || i >= httpToolHistoryItems {
		return false
	}
	if i >= len(f.items) {
		f.unpaired = f.unpaired || i != len(f.items) || kind != "response.output_item.added"
		for i >= len(f.items) {
			f.items = append(f.items, httpToolSSEItem{})
		}
	}
	frame := &f.items[i]
	if frame.done {
		return false
	}
	if kind == "response.function_call_arguments.done" {
		if frame.arguments != "" || root.Get("item_id").Str == "" || root.Get("arguments").Type != gjson.String ||
			f.size+len(root.Raw) > httpToolHistoryBytes {
			return false
		}
		frame.arguments = strings.Clone(root.Raw)
		f.size += len(root.Raw)
		return true
	}
	item := root.Get("item")
	done := kind == "response.output_item.done"
	if !item.IsObject() || item.Get("id").Str == "" || hasDuplicateJSONObjectKeys(item) ||
		(!done && (frame.raw != "" || frame.arguments != "")) ||
		(done && (!httpToolCompleted(item) || !frame.matches(item))) {
		return false
	}
	f.size += len(item.Raw) - len(frame.raw) - len(frame.arguments)
	if f.size > httpToolHistoryBytes {
		return false
	}
	*frame = httpToolSSEItem{raw: strings.Clone(item.Raw), done: done}
	return true
}

func (f httpToolSSEItem) matches(item gjson.Result) bool {
	if f.raw != "" && !sameHTTPToolItem(gjson.Parse(f.raw), item, f.done) {
		return false
	}
	if f.arguments == "" {
		return true
	}
	args := gjson.Parse(f.arguments)
	if item.Get("type").Str != "function_call" || args.Get("item_id").Str != item.Get("id").Str ||
		item.Get("arguments").Type != gjson.String || args.Get("arguments").Str != item.Get("arguments").Str {
		return false
	}
	for _, key := range []string{"call_id", "name", "namespace"} {
		if field := args.Get(key); field.Exists() && field.Str != item.Get(key).Str {
			return false
		}
	}
	return true
}

func sameHTTPToolItem(a, b gjson.Result, done bool) bool {
	if a.Get("id").Str != b.Get("id").Str || a.Get("type").Str != b.Get("type").Str ||
		a.Get("call_id").Str != b.Get("call_id").Str || a.Get("name").Str != b.Get("name").Str ||
		a.Get("namespace").Str != b.Get("namespace").Str {
		return false
	}
	if a.Get("type").Str != "function_call" {
		return true
	}
	args := a.Get("arguments")
	// added 的空参数是占位。done 是已经交给客户端执行的原件，必须逐字相同。
	return (!done && (!args.Exists() || args.Raw == `""`)) ||
		(args.Type == gjson.String && b.Get("arguments").Type == gjson.String && args.Str == b.Get("arguments").Str)
}

// 完整终态只需与有证据的下标一致；重建时还须证明每一项都有来源。
func (f *httpToolSSEItems) matches(output gjson.Result, exact bool) bool {
	if len(output.Raw) > httpToolHistoryBytes {
		return false
	}
	n, valid := 0, true
	output.ForEach(func(_, item gjson.Result) bool {
		if n == len(f.items) {
			valid = !exact
			return false
		}
		valid = !hasDuplicateJSONObjectKeys(item) && f.items[n].matches(item)
		n++
		return valid
	})
	return valid && n == len(f.items)
}

func (f *httpToolSSEItems) complete(id string, visible gjson.Result) gjson.Result {
	if f.invalid || f.unpaired || f.response != id || len(f.items) == 0 || len(visible.Raw) > httpToolHistoryBytes {
		return gjson.Result{}
	}
	for _, frame := range f.items {
		if !frame.done {
			return gjson.Result{}
		}
	}
	// 不把客户端可见的任意长度数组展开到内存。只核对最多一轮的原件。
	if visible.Exists() && !visible.IsArray() {
		return gjson.Result{}
	}
	if visible.Get("#").Int() != 0 {
		if !f.matches(visible, true) {
			return gjson.Result{}
		}
		return visible
	}
	// 流式透传不改客户端终态；调用原件已经通过 output_item.done 送达。
	raw := make([]string, len(f.items))
	for i, frame := range f.items {
		raw[i] = frame.raw
	}
	return gjson.Parse("[" + strings.Join(raw, ",") + "]")
}

func observeHTTPToolBufferedSSE(c *gin.Context, response []byte, events string, hasFinalOutput bool) {
	t := activeHTTPToolTurn(c)
	if t == nil || t.slot == nil || !t.input.Exists() {
		return
	}
	root := jsonview.ParseRaw(response)
	output := root.Get("output")
	if !output.Get(`#(type=="function_call")`).Exists() {
		t.frames.invalid = true
		return
	}
	// 完整与补全终态都在规范化参数、还原命名空间前核对；留存时仍用客户端正文。
	gatewayprotocol.ForEachOpenAISSEDataPayload(events, func(data []byte) {
		observeHTTPToolFrame(c, jsonview.ParseRaw(data).Get("type").Str, data)
	})
	if !t.frames.terminal || (!hasFinalOutput && !t.frames.complete(root.Get("id").Str, output).Exists()) {
		t.frames.invalid = true
	}
}
