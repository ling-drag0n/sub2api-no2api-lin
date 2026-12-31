package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
)

// HTTPWSSessionTurnPlan keeps the client's full request available while a
// proven history prefix is replaced with a WS continuation anchor. No input
// or output content is retained in the next checkpoint, only item digests.
type HTTPWSSessionTurnPlan struct {
	Payload            []byte
	Delta              bool
	PreviousResponseID string
	CheckpointReusable bool
	Reason             string
	NextCheckpoint     openaiws.HTTPWSSessionCheckpoint
	siwc               bool
}

const httpWSSessionMaxBaseline = 2048

// planHTTPWSSessionTurn is pure: the caller owns session/connection affinity
// and invokes it only after acquiring that socket's exclusive lease. The next
// checkpoint is committed only after a completed response, using
// CompleteHTTPWSSessionTurn.
func planHTTPWSSessionTurn(body []byte, scope string, accountID int64, previous *openaiws.HTTPWSSessionCheckpoint, siwc bool) (HTTPWSSessionTurnPlan, error) {
	plan := HTTPWSSessionTurnPlan{siwc: siwc}
	if scope == "" {
		return HTTPWSSessionTurnPlan{Payload: body, Reason: "anonymous"}, nil
	}
	request, err := decodeHTTPWSSessionObject(body)
	if err != nil {
		return plan, err
	}
	// 客户端指定的父响应可以是旧分支，不能把它的增量拼到本地最新历史。
	plan.Payload = body
	if id := httpWSSessionString(request["previous_response_id"]); id != "" {
		plan.PreviousResponseID = id
		plan.Reason = "explicit_previous_response"
		return plan, nil
	}
	prefix := 0
	if previous != nil {
		prefix = len(previous.InputItemHashes)
	}
	history, reason, err := readHTTPWSSessionHistory(request["input"], prefix, httpWSSessionMaxBaseline, false)
	if err != nil || reason != "" {
		plan.Reason = reason
		return plan, err
	}
	fingerprint, err := httpWSSessionRequestFingerprint(request)
	if err != nil {
		return plan, err
	}
	model := httpWSSessionString(request["model"])
	windowID := openaiws.OpenAIWSPayloadCodexWindowID(body)
	plan.CheckpointReusable = history.tools.paired(nil)
	plan.NextCheckpoint = openaiws.HTTPWSSessionCheckpoint{
		Scope:              scope,
		AccountID:          accountID,
		Model:              model,
		WindowID:           windowID,
		RequestFingerprint: fingerprint,
		InputItemHashes:    history.hashes,
	}
	if reason := httpWSSessionCheckpointMismatch(previous, scope, accountID, model, windowID, fingerprint); reason != "" {
		plan.Reason = reason
		return plan, nil
	}
	if !httpWSSessionHashPrefix(previous.InputItemHashes, history.hashes) {
		plan.Reason = "history_prefix_changed"
		return plan, nil
	}
	if siwc && len(history.hashes) == prefix {
		plan.Reason = "history_not_extended"
		return plan, nil
	}
	if !plan.CheckpointReusable || !history.tools[history.priorTools:].paired(previous.PendingToolCalls) {
		plan.Reason = "tool_output_provenance_missing"
		return plan, nil
	}
	request["previous_response_id"], err = json.Marshal(previous.ResponseID)
	if err != nil {
		return plan, err
	}
	request["input"] = json.RawMessage("[]")
	if len(history.hashes) > prefix {
		// tail 从前缀后的分隔逗号开始，保留新增项的原始 JSON。
		request["input"] = append(json.RawMessage{'['}, history.tail[1:]...)
	}
	plan.Payload, err = json.Marshal(request)
	if err != nil {
		return plan, err
	}
	plan.Delta = true
	plan.PreviousResponseID = previous.ResponseID
	if len(history.hashes) == prefix {
		plan.Reason = "empty_history_delta"
	} else {
		plan.Reason = "history_prefix_delta"
	}
	return plan, nil
}

// CompleteHTTPWSSessionTurn incorporates the actual upstream output into the
// expected next HTTP history. Partial/failed responses must never call this.
// output is the Responses output array, including completed tool call items.
func CompleteHTTPWSSessionTurn(plan HTTPWSSessionTurnPlan, responseID string, output json.RawMessage) (openaiws.HTTPWSSessionCheckpoint, bool, error) {
	if !plan.CheckpointReusable || strings.TrimSpace(responseID) == "" {
		return openaiws.HTTPWSSessionCheckpoint{}, false, nil
	}
	if len(output) > 0 && !json.Valid(output) {
		return openaiws.HTTPWSSessionCheckpoint{}, false, fmt.Errorf("decode HTTP WS output: invalid JSON")
	}
	history, reason, err := readHTTPWSSessionHistory(output, 0, httpWSSessionMaxBaseline-len(plan.NextCheckpoint.InputItemHashes), plan.siwc)
	if err != nil || reason != "" || plan.NextCheckpoint.Scope == "" {
		return openaiws.HTTPWSSessionCheckpoint{}, false, err
	}
	pending, valid := history.tools.pendingCalls()
	if !valid {
		return openaiws.HTTPWSSessionCheckpoint{}, false, nil
	}
	checkpoint := plan.NextCheckpoint
	checkpoint.ResponseID = strings.TrimSpace(responseID)
	checkpoint.InputItemHashes = slices.Concat(checkpoint.InputItemHashes, history.hashes)
	checkpoint.PendingToolCalls = pending
	return checkpoint, true, nil
}

func httpWSSessionCheckpointMismatch(previous *openaiws.HTTPWSSessionCheckpoint, scope string, accountID int64, model, windowID, fingerprint string) string {
	if previous == nil {
		return "checkpoint_missing"
	}
	if previous.ResponseID == "" || len(previous.InputItemHashes) == 0 {
		return "checkpoint_incomplete"
	}
	if len(previous.InputItemHashes) > httpWSSessionMaxBaseline {
		return "baseline_too_large"
	}
	if scope == "" || previous.Scope != scope {
		return "scope_changed"
	}
	if previous.AccountID != accountID {
		return "account_changed"
	}
	if previous.Model != model {
		return "model_changed"
	}
	if previous.WindowID != windowID {
		return "window_changed"
	}
	if previous.RequestFingerprint != fingerprint {
		return "request_shape_changed"
	}
	return ""
}

func decodeHTTPWSSessionObject(body []byte) (map[string]json.RawMessage, error) {
	var request map[string]json.RawMessage
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, fmt.Errorf("decode HTTP WS request: %w", err)
	}
	if request == nil {
		return nil, fmt.Errorf("decode HTTP WS request: expected object")
	}
	return request, nil
}

func httpWSSessionInputItems(input json.RawMessage) ([]json.RawMessage, error) {
	input = bytes.TrimSpace(input)
	if len(input) == 0 || bytes.Equal(input, []byte("null")) {
		return nil, nil
	}
	if input[0] != '[' {
		if !json.Valid(input) {
			return nil, fmt.Errorf("decode HTTP WS input: invalid JSON")
		}
		return []json.RawMessage{bytes.Clone(input)}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(input, &items); err != nil {
		return nil, fmt.Errorf("decode HTTP WS input: %w", err)
	}
	return items, nil
}

func httpWSSessionRequestFingerprint(request map[string]json.RawMessage) (string, error) {
	shape := make(map[string]json.RawMessage, len(request))
	for key, value := range request {
		switch key {
		case "input", "previous_response_id", "type", "stream_options", "access_programs", "background":
			continue
		case "client_metadata":
			// 每轮元数据会变化，只有 Lite 标记影响协议。
			if httpWSSessionResponsesLiteMetadata(value) {
				shape[key] = json.RawMessage("true")
			}
		case "generate":
			if bytes.Equal(bytes.TrimSpace(value), []byte("false")) {
				continue
			}
			shape[key] = value
		default:
			shape[key] = value
		}
	}
	encoded, err := json.Marshal(shape)
	if err != nil {
		return "", err
	}
	return httpWSSessionDigest(encoded)
}

type httpWSSessionHistory struct {
	hashes     []string
	tools      httpWSSessionTools
	priorTools int
	tail       json.RawMessage
}

// 输入来自已校验的 JSON。一个 decoder 逐项生成摘要，只保留配对所需的工具项。
// 用原数组的字节偏移截取增量，避免将比较时规范化的字段发回上游。
func readHTTPWSSessionHistory(raw json.RawMessage, prefix, limit int, siwcOutput bool) (httpWSSessionHistory, string, error) {
	var history httpWSSessionHistory
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return history, "", nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	array := raw[0] == '['
	if array {
		if _, err := decoder.Token(); err != nil {
			return history, "", err
		}
	}
	for !array || decoder.More() {
		if len(history.hashes) >= limit {
			return httpWSSessionHistory{}, "baseline_too_large", nil
		}
		var item map[string]any
		if err := decoder.Decode(&item); err != nil || item == nil {
			return httpWSSessionHistory{}, "non_self_contained_input", nil
		}
		if siwcOutput {
			// 与下一轮 SIWC 回放投影一致，只删除临时 item ID，保留 call_id。
			kind, _ := item["type"].(string)
			if siwcDropsReplayID(kind, item["role"] != nil) {
				delete(item, "id")
			}
		}
		hash, eligible, err := httpWSSessionDecodedItemDigest(item)
		if err != nil || !eligible {
			return httpWSSessionHistory{}, "non_self_contained_input", err
		}
		history.hashes = append(history.hashes, hash)
		history.tools.add(item)
		if len(history.hashes) == prefix {
			history.priorTools = len(history.tools)
			history.tail = bytes.TrimSpace(raw[decoder.InputOffset():])
		}
		if !array {
			break
		}
	}
	return history, "", nil
}

func httpWSSessionItemDigest(raw json.RawMessage) (string, bool, error) {
	item, err := decodeOpenAIJSONMap(raw)
	if err != nil {
		return "", false, nil
	}
	return httpWSSessionDecodedItemDigest(item)
}

// Canonicalization only changes the comparison snapshot. The wire input is
// untouched. Native item IDs, ciphertext, tool arguments and unknown semantic
// fields remain part of the digest; references cannot establish a checkpoint.
func httpWSSessionDecodedItemDigest(item map[string]any) (string, bool, error) {
	kind, _ := item["type"].(string)
	if kind == "" {
		if role, ok := item["role"].(string); !ok || role == "" {
			return "", false, nil
		}
		kind = "message"
		item["type"] = kind
	}
	switch kind {
	case "message", "reasoning", "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output", "additional_tools", "configuration_update", "compaction":
	case "agent_message", "local_shell_call", "tool_search_call", "tool_search_output", "web_search_call", "image_generation_call", "context_compaction":
		if !httpWSSessionNativeItemComplete(item) {
			return "", false, nil
		}
	case "compaction_summary":
		if encrypted, ok := item["encrypted_content"].(string); !ok || strings.TrimSpace(encrypted) == "" {
			return "", false, nil
		}
		return httpWSSessionCanonicalDigest(item)
	default:
		return "", false, nil
	}
	if kind == "reasoning" {
		if encrypted, ok := item["encrypted_content"].(string); !ok || encrypted == "" {
			return "", false, nil
		}
		// OAuth input carries reasoning through encrypted_content, not the
		// response-only rs_* lookup ID/content. Match the same projection used
		// by filterCodexInputWithOptions so round-trip history stays comparable.
		delete(item, "id")
		delete(item, "content")
		if item["summary"] == nil {
			item["summary"] = []any{}
		}
	}
	var nullable []string
	switch kind {
	case "message":
		nullable = []string{"id", "status", "encrypted_content", "phase"}
	case "function_call":
		nullable = []string{"id", "status", "encrypted_content", "namespace", "encrypted_function_args"}
	case "custom_tool_call":
		nullable = []string{"id", "status", "encrypted_content", "namespace"}
	case "function_call_output":
		nullable = []string{"id", "name", "namespace"}
	case "custom_tool_call_output":
		nullable = []string{"id", "name"}
	case "reasoning", "local_shell_call", "tool_search_call", "web_search_call", "image_generation_call", "context_compaction":
		nullable = []string{"encrypted_content"}
	}
	for _, key := range nullable {
		if item[key] == nil {
			delete(item, key)
		}
	}
	if metadata, ok := item["internal_chat_message_metadata_passthrough"].(map[string]any); ok {
		for _, key := range []string{"turn_id", "create_time", "content_item_kinds", "content_item_metadata", "content_token_count"} {
			delete(metadata, key)
		}
		for _, key := range []string{"cell_id", "executed_tool_calls", "tool_calls_complete"} {
			if metadata[key] == nil {
				delete(metadata, key)
			}
		}
		if len(metadata) == 0 {
			delete(item, "internal_chat_message_metadata_passthrough")
		}
	} else if item["internal_chat_message_metadata_passthrough"] == nil {
		delete(item, "internal_chat_message_metadata_passthrough")
	}
	if content, ok := item["content"].([]any); ok {
		for _, part := range content {
			if block, ok := part.(map[string]any); ok {
				for _, field := range []string{"annotations", "logprobs"} {
					if values, ok := block[field].([]any); ok && len(values) == 0 {
						delete(block, field)
					}
				}
			}
		}
	}
	return httpWSSessionCanonicalDigest(item)
}

func httpWSSessionDigest(raw []byte) (string, error) {
	var value any
	if err := decodeOpenAIJSONUseNumber(raw, &value); err != nil {
		return "", err
	}
	hash, _, err := httpWSSessionCanonicalDigest(value)
	return hash, err
}

func httpWSSessionCanonicalDigest(value any) (string, bool, error) {
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", false, err
	}
	digest := sha256.Sum256(canonical)
	return hex.EncodeToString(digest[:]), true, nil
}

func httpWSSessionHashPrefix(prefix, current []string) bool {
	if len(prefix) == 0 || len(prefix) > len(current) {
		return false
	}
	for i := range prefix {
		if prefix[i] != current[i] {
			return false
		}
	}
	return true
}

func httpWSSessionString(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return strings.TrimSpace(value)
}

type httpWSSessionTools []map[string]any

func (tools *httpWSSessionTools) add(item map[string]any) {
	switch item["type"] {
	case "tool_search_call", "tool_search_output":
		if item["execution"] == "server" {
			return
		}
	case "function_call", "custom_tool_call", "local_shell_call", "function_call_output", "custom_tool_call_output":
	default:
		return
	}
	*tools = append(*tools, item)
}

func httpWSSessionToolResultType(kind string) string {
	switch kind {
	case "function_call", "local_shell_call":
		return "function_call_output"
	case "custom_tool_call":
		return "custom_tool_call_output"
	case "tool_search_call":
		return "tool_search_output"
	default:
		return ""
	}
}

func (tools httpWSSessionTools) pendingCalls() (map[string]string, bool) {
	var calls map[string]string
	for _, item := range tools {
		kind, _ := item["type"].(string)
		result := httpWSSessionToolResultType(kind)
		if result == "" {
			continue
		}
		id, _ := item["call_id"].(string)
		if strings.TrimSpace(id) == "" || calls[id] != "" {
			return nil, false
		}
		if calls == nil {
			calls = make(map[string]string)
		}
		calls[id] = result
	}
	return calls, true
}

// 补发完整历史前复用与增量规划相同的配对规则。
func httpWSSessionToolOutputsPaired(items []json.RawMessage, knownCalls map[string]string) bool {
	var tools httpWSSessionTools
	for _, raw := range items {
		item, err := decodeOpenAIJSONMap(raw)
		if err != nil {
			return false
		}
		tools.add(item)
	}
	return tools.paired(knownCalls)
}

func (tools httpWSSessionTools) paired(knownCalls map[string]string) bool {
	if len(tools) == 0 {
		return len(knownCalls) == 0
	}
	calls := make(map[string]string, len(knownCalls))
	seen := make(map[string]bool, len(knownCalls))
	nativeExecCalls := make(map[string]bool)
	for id, kind := range knownCalls {
		calls[id], seen[id] = kind, true
	}
	for _, item := range tools {
		kind, _ := item["type"].(string)
		id, _ := item["call_id"].(string)
		if result := httpWSSessionToolResultType(kind); result != "" {
			if strings.TrimSpace(id) == "" || seen[id] {
				return false
			}
			if kind == "custom_tool_call" && httpWSSessionNativeExecCall(item) {
				nativeExecCalls[id] = true
			}
			calls[id], seen[id] = result, true
			continue
		}
		if id == "" || calls[id] != kind {
			return false
		}
		if kind == "tool_search_output" {
			if _, ok := item["tools"].([]any); !ok || item["execution"] != "client" {
				return false
			}
		} else if output, ok := item["output"].(string); ok {
			name, _ := item["name"].(string)
			if kind == "custom_tool_call_output" && strings.TrimSpace(name) == "exec" &&
				item["namespace"] == nil && item["status"] == nil && strings.TrimSpace(output) != "" &&
				(nativeExecCalls[id] || knownCalls[id] == kind) {
				return false
			}
		} else if _, ok := item["output"].([]any); !ok {
			return false
		}
		delete(calls, id)
	}
	return len(calls) == 0
}

func httpWSSessionNativeItemComplete(item map[string]any) bool {
	text := func(key string) string {
		value, _ := item[key].(string)
		return strings.TrimSpace(value)
	}
	hasText := func(key string) bool { return text(key) != "" }
	array := func(key string) bool {
		_, ok := item[key].([]any)
		return ok
	}
	switch text("type") {
	case "agent_message":
		return hasText("author") && hasText("recipient") && array("content")
	case "local_shell_call":
		action, ok := item["action"].(map[string]any)
		if !hasText("call_id") || !ok || action["type"] != "exec" {
			return false
		}
		command, ok := action["command"].([]any)
		if !ok {
			return false
		}
		for _, part := range command {
			if _, ok := part.(string); !ok {
				return false
			}
		}
		return true
	case "tool_search_call":
		_, hasArguments := item["arguments"]
		return hasArguments && (text("execution") == "server" || (text("execution") == "client" && hasText("call_id")))
	case "tool_search_output":
		return (text("execution") == "server" || (text("execution") == "client" && hasText("call_id"))) && hasText("status") && array("tools")
	case "web_search_call":
		if hasText("encrypted_content") {
			return true
		}
		_, ok := item["action"].(map[string]any)
		return ok
	case "image_generation_call":
		return hasText("result")
	case "context_compaction":
		return hasText("encrypted_content")
	default:
		return false
	}
}

func httpWSSessionNativeExecCall(item map[string]any) bool {
	name, _ := item["name"].(string)
	namespace, _ := item["namespace"].(string)
	status, _ := item["status"].(string)
	_, input := item["input"].(string)
	namespace = strings.TrimSpace(namespace)
	status = strings.TrimSpace(status)
	return input && strings.TrimSpace(name) == "exec" &&
		(namespace == "" || namespace == "functions") && (status == "" || status == "completed")
}
