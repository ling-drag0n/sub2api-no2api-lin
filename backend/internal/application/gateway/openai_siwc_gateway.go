package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strings"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// SIWC direct grants use a public API identity. Session IDs have already
// passed through the gateway's existing isolation before this boundary.
func ApplyOpenAISIWCHeaders(headers http.Header) {
	if headers == nil {
		return
	}
	sessionID, sessionValues := "", 0
	for key, values := range headers {
		lower := strings.ToLower(key)
		if lower == "session_id" || lower == "session-id" {
			sessionValues += len(values)
			if len(values) > 0 {
				sessionID = values[0]
			}
		}
		if strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "x-oai-") || strings.HasPrefix(lower, "x-openai-attach-") {
			delete(headers, key)
		}
	}
	for _, name := range []string{
		"originator", "version", "chatgpt-account-id", "x-openai-fedramp", "conversation_id",
		"session-id", "session_id", "thread-id", "thread_id", "x-client-request-id",
		"x-openai-expected-account-id", "x-openai-subagent", "cookie", siwcHistoryHeader,
	} {
		deleteOpenAIHeaderEqualFold(headers, name)
	}
	headers.Set("User-Agent", fmt.Sprintf("%s (%s; %s)", openai.SIWCAgentNameHint, runtime.GOOS, runtime.GOARCH))
	if sessionValues == 1 && validSIWCSessionHeader(sessionID) {
		headers.Set("session_id", sessionID)
	}
	// 与 ranxi 的请求身份保持一致：每次发送独立生成，不复用会话 ID。
	headers.Set("X-Client-Request-Id", uuid.NewString())
}

func validSIWCSessionHeader(raw string) bool {
	if len(raw) == 0 || len(raw) > 256 {
		return false
	}
	for _, r := range raw {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

// Both streaming and collected non-streaming SIWC requests use upstream SSE.
// Native WebSockets have separate envelope fields.
func normalizeOpenAISIWCBody(body []byte, compact, websocket bool) ([]byte, error) {
	normalized, err := normalizeOpenAISIWCFields(body, compact, websocket)
	if err != nil {
		return nil, err
	}
	if websocket {
		normalized, err = sjson.DeleteBytes(normalized, "stream")
	} else {
		normalized, err = sjson.SetBytes(normalized, "stream", true)
	}
	if err != nil {
		return nil, err
	}
	return sjson.SetBytes(normalized, "store", false)
}

// 预处理不改客户端的 stream；只有实际出站编码器设置上游 envelope。
func normalizeOpenAISIWCFields(body []byte, compact, websocket bool) ([]byte, error) {
	if compact {
		return nil, &siwcInputError{"endpoint", "unsupported_endpoint", "SIWC supports /v1/responses over HTTP or WebSocket; /v1/responses/compact is unavailable"}
	}
	if !gjson.ValidBytes(body) || !gjson.ParseBytes(body).IsObject() {
		return nil, fmt.Errorf("invalid SIWC request body")
	}
	normalized := body
	var err error
	// SIWC preview 要求省略输出预算和采样字段；对应 ranxi 的删除规则，
	// 以官方 preview-limitations 契约为准，不沿用 Dean 保留输出预算的差异。
	for _, key := range []string{
		"background", "conversation", "max_tokens", "max_completion_tokens", "max_output_tokens", "max_tool_calls",
		"metadata", "moderation", "multi_agent", "prompt", "prompt_cache_retention",
		"prompt_cache_options", "safety_identifier", "temperature", "top_logprobs",
		"top_p", "truncation", "user", "client_metadata",
	} {
		normalized, err = sjson.DeleteBytes(normalized, key)
		if err != nil {
			return nil, err
		}
	}
	if !websocket {
		normalized, err = sjson.DeleteBytes(normalized, "previous_response_id")
		if err != nil {
			return nil, err
		}
	}
	if input := gjson.GetBytes(normalized, "input"); input.Type == gjson.String {
		content, _ := json.Marshal(input.String())
		message := []byte(`[{"type":"message","role":"user","content":` + string(content) + `}]`)
		normalized, err = sjson.SetRawBytes(normalized, "input", message)
		if err != nil {
			return nil, err
		}
	}
	if instructions := gjson.GetBytes(normalized, "instructions"); instructions.Type == gjson.String && strings.TrimSpace(instructions.String()) == "" {
		normalized, err = sjson.DeleteBytes(normalized, "instructions")
		if err != nil {
			return nil, err
		}
	}
	input := gjson.GetBytes(normalized, "input")
	if input.IsArray() {
		items := make([]string, 0)
		changed, effort := false, ""
		input.ForEach(func(_, item gjson.Result) bool {
			if item.Get("type").String() == "configuration_update" {
				changed = true
				if value := item.Get("reasoning.effort"); value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
					effort = value.String()
				}
			} else {
				items = append(items, item.Raw)
			}
			return true
		})
		if changed {
			normalized = replaceOpenAIRawInput(normalized, input, items)
			if effort != "" {
				normalized, err = sjson.SetBytes(normalized, "reasoning.effort", effort)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	return normalized, nil
}
