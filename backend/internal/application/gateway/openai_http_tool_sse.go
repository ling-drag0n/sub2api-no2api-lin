package gateway

import (
	"strconv"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 终态缺少 output 时，只信任本次响应中成对出现的 added/done 原件。
// 客户端展示层可以拼接 delta；这里没有原件就放弃续接，不猜缺失参数。
type httpToolSSEItems struct {
	response string
	items    []string
	done     []bool
	size     int
	invalid  bool
}

func observeHTTPToolFrame(c *gin.Context, kind string, data []byte) {
	switch kind {
	case "response.created", "response.output_item.added", "response.output_item.done":
	default:
		return
	}
	t := activeHTTPToolTurn(c)
	if t == nil || t.slot == nil || !t.input.Exists() || t.frames.invalid {
		return
	}
	if !t.frames.observe(kind, data) {
		t.frames = httpToolSSEItems{invalid: true}
	}
}

func (f *httpToolSSEItems) observe(kind string, data []byte) bool {
	root := jsonview.ParseRaw(data)
	if root.Get("type").Str != kind || hasDuplicateJSONObjectKeys(root) || !gjson.ValidBytes(data) {
		return false
	}
	if kind == "response.created" {
		response := root.Get("response")
		id := response.Get("id").Str
		if f.response != "" || id == "" || len(id) > httpToolHistoryBytes || hasDuplicateJSONObjectKeys(response) {
			return false
		}
		f.response = strings.Clone(id)
		return true
	}
	if id := root.Get("response_id"); id.Exists() && id.Str != f.response {
		return false
	}
	index, item := root.Get("output_index"), root.Get("item")
	i := int(index.Int())
	if f.response == "" || index.Type != gjson.Number || index.Raw != strconv.Itoa(i) || i < 0 || i >= httpToolHistoryItems ||
		!item.IsObject() || item.Get("id").Str == "" || hasDuplicateJSONObjectKeys(item) {
		return false
	}
	if kind == "response.output_item.added" {
		if i != len(f.items) || f.size+len(item.Raw) > httpToolHistoryBytes {
			return false
		}
		f.items = append(f.items, strings.Clone(item.Raw))
		f.done = append(f.done, false)
		f.size += len(item.Raw)
		return true
	}
	if i >= len(f.items) || f.done[i] || !sameHTTPToolItem(gjson.Parse(f.items[i]), item) || !httpToolCompleted(item) {
		return false
	}
	f.size += len(item.Raw) - len(f.items[i])
	if f.size > httpToolHistoryBytes {
		return false
	}
	f.items[i], f.done[i] = strings.Clone(item.Raw), true
	return true
}

func sameHTTPToolItem(a, b gjson.Result) bool {
	return a.Get("id").Str == b.Get("id").Str && a.Get("type").Str == b.Get("type").Str &&
		a.Get("call_id").Str == b.Get("call_id").Str && a.Get("name").Str == b.Get("name").Str
}

func (f *httpToolSSEItems) complete(id string, visible gjson.Result) gjson.Result {
	if f.invalid || f.response != id || len(f.items) == 0 || len(visible.Raw) > httpToolHistoryBytes {
		return gjson.Result{}
	}
	for _, done := range f.done {
		if !done {
			return gjson.Result{}
		}
	}
	// 不把客户端可见的任意长度数组展开到内存。只核对最多一轮的原件。
	if visible.Exists() && !visible.IsArray() {
		return gjson.Result{}
	}
	n, valid := 0, true
	visible.ForEach(func(_, item gjson.Result) bool {
		if n >= len(f.items) {
			valid = false
			return false
		}
		original := gjson.Parse(f.items[n])
		n++
		valid = sameHTTPToolItem(original, item) && original.Get("arguments").Str == item.Get("arguments").Str
		return valid
	})
	if !valid || (n != 0 && n != len(f.items)) {
		return gjson.Result{}
	}
	if n != 0 {
		return visible
	}
	// 流式透传不改客户端终态；调用原件已经通过 output_item.done 送达。
	return gjson.Parse("[" + strings.Join(f.items, ",") + "]")
}

func captureHTTPToolBufferedSSE(c *gin.Context, body []byte, events string, hasFinalOutput bool) {
	t := activeHTTPToolTurn(c)
	if t == nil || t.slot == nil || !t.input.Exists() {
		return
	}
	if !hasFinalOutput {
		if !jsonview.ParseRaw(body).Get(`output.#(type=="function_call")`).Exists() {
			return
		}
		gatewayprotocol.ForEachOpenAISSEDataPayload(events, func(data []byte) {
			observeHTTPToolFrame(c, jsonview.ParseRaw(data).Get("type").Str, data)
		})
	}
	captureHTTPToolResponse(c, body, false, !hasFinalOutput)
}
