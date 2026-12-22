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
	slots map[httpToolScope]*httpToolSession
}

// 同一会话可有多个在途请求。每个请求只能结算一次，只有最后开始的请求能留下正文。
type httpToolSlot struct {
	session *httpToolSession
	issued  map[[sha256.Size]byte]struct{}
}

// 只在当前转发中收集摘要。即使帧互相冲突，任一已发出的 ID 都可能有迟到的回执。
func (slot *httpToolSlot) noteCall(id string) {
	if id == "" || len(slot.issued) > httpToolHistoryMaxCalls {
		return
	}
	if slot.issued == nil {
		slot.issued = make(map[[sha256.Size]byte]struct{})
	}
	slot.issued[sha256.Sum256([]byte(id))] = struct{}{}
}

type httpToolSession struct {
	active       int
	latest       *httpToolSlot
	pending      *httpToolSnapshot
	pendingUntil time.Time
	// 正文只保留一轮。ID 摘要必须跨过已消费、无工具或不留存的中间轮。
	recent       map[[sha256.Size]byte]time.Time
	blockedUntil time.Time
	scheduled    bool
}

func (s *httpToolSession) available() *httpToolSnapshot {
	if s != nil && s.active == 0 && time.Now().Before(s.pendingUntil) {
		return s.pending
	}
	return nil
}

func (h *httpToolHistory) lookup(key httpToolScope) *httpToolSnapshot {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.slots[key].available()
}

func (h *httpToolHistory) invalidate(key httpToolScope) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s := h.slots[key]; s != nil {
		// 不留存的请求只淘汰旧正文，既不登记新 ID，也不延长原窗口。
		s.latest, s.pending = nil, nil
	}
}

// 排队、审核和计费准入期间不消费历史。仅在转发前原子认领，两个并发回执
// 最多只有一个能使用同一快照。新一轮开始后，旧响应即使晚到也不能覆盖它。
func (h *httpToolHistory) begin(key httpToolScope, previous *httpToolSnapshot) (*httpToolSlot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.slots[key]
	if previous != nil && s.available() != previous {
		return nil, false
	}
	if s == nil {
		if len(h.slots) >= httpToolHistorySessions {
			return nil, true // 容量不足只关闭本轮记录，不阻塞正常对话
		}
		if h.slots == nil {
			h.slots = make(map[httpToolScope]*httpToolSession)
		}
		s = &httpToolSession{}
		h.slots[key] = s
	}
	s.active++
	s.pending = nil
	s.latest = &httpToolSlot{session: s}
	return s.latest, true
}

func (h *httpToolHistory) finish(key httpToolScope, slot *httpToolSlot, pending *httpToolSnapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := h.slots[key]
	if slot == nil || s == nil || slot.session != s {
		return
	}
	slot.session = nil
	s.active--
	now := time.Now()
	if pending != nil {
		for id := range pending.calls {
			slot.noteCall(id)
		}
	}
	if pending != nil || len(slot.issued) > 0 {
		// 去重与发布分开：迟到或矛盾的响应也要登记，但绝不能发布正文。
		unique := s.recordCalls(slot.issued, now)
		if unique && slot == s.latest && pending != nil && len(slot.issued) == len(pending.calls) {
			s.pending, s.pendingUntil = pending, now.Add(httpToolHistoryTTL)
		}
	}
	if slot == s.latest {
		s.latest = nil
	}
	h.scheduleExpiry(key, s)
}

// 仅在持锁时调用。即使只有一个 ID 冲突，也要登记整轮的其他 ID，避免随后误接。
func (s *httpToolSession) recordCalls(calls map[[sha256.Size]byte]struct{}, now time.Time) bool {
	expires := now.Add(httpToolHistoryTTL)
	if now.Before(s.blockedUntil) || len(calls) > httpToolHistoryMaxCalls {
		s.recent, s.pending, s.blockedUntil = nil, nil, expires
		return false
	}
	if s.recent == nil {
		s.recent = make(map[[sha256.Size]byte]time.Time, len(calls))
	}
	s.expire(now)
	unique := true
	for digest := range calls {
		if _, used := s.recent[digest]; used {
			unique = false
		} else if len(s.recent) >= httpToolHistoryItems {
			// 不驱逐仍有效的 ID。达到上限时本会话只能用完整原文续接。
			s.recent, s.pending, s.blockedUntil = nil, nil, expires
			return false
		}
		s.recent[digest] = expires
	}
	if !unique && s.pending != nil {
		for id := range s.pending.calls {
			if _, overlap := calls[sha256.Sum256([]byte(id))]; overlap {
				s.pending = nil
				break
			}
		}
	}
	return unique
}

// 各自到期，不因另一轮结束而延长正文或其他调用的寿命。
func (s *httpToolSession) expire(now time.Time) time.Time {
	next := s.blockedUntil
	if now.Before(s.pendingUntil) && s.pending != nil {
		next = s.pendingUntil
	} else {
		s.pending = nil
	}
	for digest, until := range s.recent {
		if !now.Before(until) {
			delete(s.recent, digest)
		} else if !now.Before(next) || until.Before(next) {
			next = until
		}
	}
	return next
}

// 每会话只挂一个计时器。新增记录的期限不会早于当前计时器。
func (h *httpToolHistory) scheduleExpiry(key httpToolScope, s *httpToolSession) {
	if s.scheduled {
		return
	}
	now := time.Now()
	next := s.expire(now)
	if !now.Before(next) {
		if s.active == 0 {
			delete(h.slots, key)
		}
		return
	}
	s.scheduled = true
	time.AfterFunc(next.Sub(now), func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		s.scheduled = false
		h.scheduleExpiry(key, s)
	})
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
