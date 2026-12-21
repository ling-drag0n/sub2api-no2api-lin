package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/jsonview"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 仅为显式要求 store:true 且带会话标识的客户端保存一轮待回执上下文。
// 不写入数据库、Redis 或日志；进程重启、跨节点或超过上限时由客户端带回原文。
const (
	httpToolHistoryTTL      = 3 * time.Minute
	httpToolHistorySessions = 128
	httpToolHistoryBytes    = 256 << 10
	httpToolHistoryItems    = 512
	httpToolHistoryMaxCalls = 64
)

type httpToolScope [sha256.Size]byte

func canStoreHTTPToolHistory(root gjson.Result) bool {
	if root.Get("store").Type != gjson.True || root.Get("conversation").Exists() ||
		root.Get("previous_response_id").Exists() || root.Get("prompt").Exists() || hasDuplicateJSONObjectKeys(root) {
		return false
	}
	if background := root.Get("background"); background.Exists() && background.Type != gjson.False {
		return false
	}
	if tools := root.Get("tools"); tools.Exists() {
		local := tools.IsArray()
		tools.ForEach(func(_, tool gjson.Result) bool {
			local = local && tool.Get("type").Str == "function" && !hasDuplicateJSONObjectKeys(tool)
			return local
		})
		return local
	}
	return true
}

// 身份和留存资格分开：本轮即使不允许存储，也必须在开始转发时淘汰上轮候选。
func httpToolSessionScope(c *gin.Context, key *domain.APIKey, userID int64, root gjson.Result, revision uint64) (httpToolScope, bool) {
	if c == nil || c.Request == nil || key == nil || key.ID <= 0 || key.User == nil || key.User.ID != userID ||
		(key.UserID != 0 && key.UserID != userID) || root.Get("model").Str == "" ||
		userID <= 0 || key.GroupID == nil || *key.GroupID <= 0 || key.Group == nil || key.Group.ID != *key.GroupID ||
		key.Group.Platform != domain.PlatformOpenAI {
		return httpToolScope{}, false
	}
	// 不使用 prompt_cache_key、内容相似度或粘性账号推断会话。多个会话头同时
	// 存在时必须全部匹配，包括同一个 session-id 下不同的 thread-id。
	headers := make(map[string]string)
	for _, name := range append([]string{"thread-id", "thread_id"}, gatewayprotocol.ExplicitOpenAIHeaderSessionNames...) {
		values := c.Request.Header.Values(name)
		if len(values) > 1 || (len(values) == 1 && !utf8.ValidString(values[0])) {
			return httpToolScope{}, false
		}
		if len(values) == 1 && strings.TrimSpace(values[0]) != "" {
			headers[name] = values[0]
		}
	}
	if len(headers) == 0 {
		return httpToolScope{}, false
	}
	for _, name := range []string{CodexProjectIDHeader, "OpenAI-Project", "OpenAI-Organization"} {
		if values := c.Request.Header.Values(name); len(values) > 1 || (len(values) == 1 && !utf8.ValidString(values[0])) {
			return httpToolScope{}, false
		} else if len(values) == 1 {
			headers[name] = values[0]
		}
	}
	// 同一个数据库 ID 轮换 Key 后不继承旧 Key 的待回执上下文。
	data, _ := json.Marshal([]any{revision, userID, key.ID, sha256.Sum256([]byte(key.Key)), *key.GroupID,
		root.Get("model").Str, root.Get("user").Str, root.Get("metadata.user_id").Str, root.Get("safety_identifier").Str, headers})
	return sha256.Sum256(data), true
}

type httpToolSnapshot struct {
	accountID int64
	principal [sha256.Size]byte
	items     []string
	calls     map[string]string // call_id -> 原始 item.id；两类 ID 永远不互相推导
	itemIDs   map[string]bool
	outputIDs []string // 仅本轮 response.output 的原始顺序
}

// 跨请求只保留不可变副本，绝不持有 gin.Context、原始请求缓冲区或账号对象。
type httpToolHistory struct {
	mu    sync.Mutex
	slots map[httpToolScope]*httpToolSlot
}

type httpToolSlot struct {
	until     time.Time
	timer     *time.Timer
	pending   *httpToolSnapshot
	displaced map[[sha256.Size]byte]bool
}

func (h *httpToolHistory) lookup(key httpToolScope) *httpToolSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slot := h.slots[key]; slot != nil && time.Now().Before(slot.until) {
		return slot.pending
	}
	return nil
}

func (h *httpToolHistory) invalidate(key httpToolScope) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slot := h.slots[key]; slot != nil {
		if slot.timer != nil {
			slot.timer.Stop()
		}
		delete(h.slots, key)
	}
}

// 排队、审核和计费准入期间不消费历史。仅在转发前原子认领，两个并发回执
// 最多只有一个能使用同一快照。新一轮开始后，旧响应即使晚到也不能覆盖它。
func (h *httpToolHistory) begin(key httpToolScope, previous *httpToolSnapshot) (*httpToolSlot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	old := h.slots[key]
	if previous != nil && (old == nil || old.pending != previous || !time.Now().Before(old.until)) {
		return nil, false
	}
	if old == nil && len(h.slots) >= httpToolHistorySessions {
		return nil, true // 容量不足只关闭本轮记录，不阻塞正常对话
	}
	if old != nil && old.timer != nil {
		old.timer.Stop()
	}
	if h.slots == nil {
		h.slots = make(map[httpToolScope]*httpToolSlot)
	}
	slot := &httpToolSlot{}
	if previous == nil && old != nil && old.pending != nil {
		// 新任务占用同一会话并复用旧调用 ID 时，裸回执无法辨认所属轮次。
		slot.displaced = make(map[[sha256.Size]byte]bool, len(old.pending.calls))
		for id := range old.pending.calls {
			slot.displaced[sha256.Sum256([]byte(id))] = true
		}
	}
	h.slots[key] = slot
	return slot, true
}

func (h *httpToolHistory) finish(key httpToolScope, slot *httpToolSlot, pending *httpToolSnapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if slot == nil || h.slots[key] != slot {
		return
	}
	if pending == nil {
		delete(h.slots, key)
		return
	}
	for id := range pending.calls {
		if slot.displaced[sha256.Sum256([]byte(id))] {
			delete(h.slots, key)
			return
		}
	}
	slot.displaced = nil
	slot.pending = pending
	slot.until = time.Now().Add(httpToolHistoryTTL)
	slot.timer = time.AfterFunc(httpToolHistoryTTL, func() { h.finish(key, slot, nil) })
}

// 仅保存可在普通 Responses HTTP 输入中完整表示的历史。托管工具、外部引用、
// 附件及未结束的调用不做部分恢复；任何一项越界都放弃整个快照。
func buildHTTPToolSnapshot(input gjson.Result, output string) *httpToolSnapshot {
	if len(input.Raw)+len(output) > httpToolHistoryBytes || !gjson.Parse(output).IsArray() {
		return nil
	}
	snapshot := &httpToolSnapshot{calls: make(map[string]string), itemIDs: make(map[string]bool)}
	if input.Type == gjson.String {
		input = gjson.Parse(`[{"type":"message","role":"user","content":` + input.Raw + `}]`)
	} else {
		// 包括 item.id 在内的所有子串必须脱离整个请求缓冲区。
		input = gjson.Parse(strings.Clone(input.Raw))
	}
	if !input.IsArray() || len(input.Raw)+len(output) > httpToolHistoryBytes {
		return nil
	}
	prior := make(map[string]bool)
	pending := 0
	input.ForEach(func(_, item gjson.Result) bool {
		if !snapshot.addItem(item, false) {
			snapshot = nil
			return false
		}
		id := item.Get("call_id").Str
		switch item.Get("type").Str {
		case "function_call":
			if _, seen := prior[id]; seen {
				snapshot = nil
				return false
			}
			prior[id] = true
			pending++
		case "function_call_output":
			if !prior[id] {
				snapshot = nil
				return false
			}
			prior[id] = false
			pending--
		}
		return true
	})
	if snapshot == nil || len(snapshot.items) == 0 || pending != 0 {
		return nil
	}
	gjson.Parse(output).ForEach(func(_, item gjson.Result) bool {
		if !snapshot.addItem(item, true) {
			snapshot = nil
			return false
		}
		if item.Get("type").Str == "function_call" {
			id := item.Get("call_id").Str
			_, reused := prior[id]
			if _, exists := snapshot.calls[id]; reused || exists || len(snapshot.calls) >= httpToolHistoryMaxCalls {
				snapshot = nil
				return false
			}
			snapshot.calls[id] = item.Get("id").Str
		}
		return true
	})
	if snapshot == nil || len(snapshot.calls) == 0 {
		return nil
	}
	return snapshot
}

func (s *httpToolSnapshot) addItem(item gjson.Result, fromModel bool) bool {
	if len(s.items) >= httpToolHistoryItems || !httpToolHistoryItem(item, fromModel) {
		return false
	}
	if id := item.Get("id"); id.Exists() {
		if id.Str == "" || s.itemIDs[id.Str] {
			return false
		}
		s.itemIDs[id.Str] = true
	}
	if fromModel {
		s.outputIDs = append(s.outputIDs, item.Get("id").Str)
	}
	s.items = append(s.items, item.Raw)
	return true
}

func httpToolHistoryItem(item gjson.Result, fromModel bool) bool {
	if !item.IsObject() || hasDuplicateJSONObjectKeys(item) || item.Get("tool_calls").Exists() {
		return false
	}
	if status := item.Get("status"); status.Exists() && status.Str != "completed" {
		return false
	}
	kind := item.Get("type")
	if kind.Exists() && kind.Str == "" {
		return false
	}
	switch kind.Str {
	case "", "message":
		role := item.Get("role").Str
		if (role != "user" && role != "assistant" && role != "system" && role != "developer") || (fromModel && role != "assistant") {
			return false
		}
		return httpToolHistoryText(item.Get("content"), true)
	case "reasoning":
		return item.Get("encrypted_content").Str != ""
	case "function_call":
		async := item.Get("async")
		return completeHTTPFunctionCall(item) && (!async.Exists() || async.Type == gjson.False)
	case "function_call_output":
		return !fromModel && item.Get("call_id").Str != "" && httpToolHistoryText(item.Get("output"), false)
	}
	return false
}

func httpToolHistoryText(content gjson.Result, message bool) bool {
	if content.Type == gjson.String {
		return true
	}
	valid := content.IsArray()
	content.ForEach(func(_, part gjson.Result) bool {
		kind := part.Get("type").Str
		valid = valid && (kind == "input_text" || (message && kind == "output_text")) &&
			part.Get("text").Type == gjson.String && !hasDuplicateJSONObjectKeys(part)
		return valid
	})
	return valid
}

func (s *httpToolSnapshot) matchesReferences(refs []string) bool {
	// 客户端可以只引用工具调用，也可以按原顺序引用整轮输出（含消息和推理）。
	if len(refs) == 0 || slices.Equal(refs, s.outputIDs) {
		return true
	}
	if len(refs) != len(s.calls) {
		return false
	}
	expected := make(map[string]bool, len(s.calls))
	for _, itemID := range s.calls {
		expected[itemID] = true
	}
	for _, id := range refs {
		if !expected[id] {
			return false
		}
		delete(expected, id)
	}
	return true
}

// 只有纯增量结果（可带真实引用）可用缓存补全，绝不把两段不明历史拼接起来。
func (s *httpToolSnapshot) restore(body []byte) ([]byte, []string) {
	input := jsonview.ParseRaw(body).Get("input")
	items := make([]string, len(s.items), len(s.items)+len(s.calls))
	copy(items, s.items)
	var refs []string
	seen := make(map[string]bool)
	resultIDs := make(map[string]bool)
	valid := input.IsArray()
	input.ForEach(func(_, item gjson.Result) bool {
		switch kind := item.Get("type").Str; {
		case kind == "function_call_output":
			id := item.Get("call_id").Str
			_, issued := s.calls[id]
			valid = issued && !seen[id]
			if itemID := item.Get("id"); itemID.Exists() {
				valid = valid && itemID.Str != "" && !s.itemIDs[itemID.Str] && !resultIDs[itemID.Str]
				resultIDs[itemID.Str] = true
			}
			seen[id] = true
			items = append(items, item.Raw)
		case kind == "item_reference" || !item.Get("type").Exists():
			id := item.Get("id").Str
			valid = id != "" && len(seen) == 0 && len(refs) < len(s.outputIDs) && httpToolFieldsOnly(item, "id", "type")
			refs = append(refs, id)
		default:
			valid = false
		}
		return valid
	})
	if !valid || len(seen) != len(s.calls) || !s.matchesReferences(refs) {
		return body, nil
	}
	restored := replaceOpenAIRawInput(body, input, items)
	ids, problem := checkHTTPToolPairs(jsonview.ParseRaw(restored).Get("input"), false)
	if problem != "" {
		return body, nil
	}
	return restored, ids
}
