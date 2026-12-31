package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"strconv"
	"strings"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const siwcSessionScopeHeader = "X-Sub2API-SIWC-Session-Scope"

// HTTP 入站无显式线程时，首问区分候选连接；模板只用于缓存，不能用于续接。
func siwcResponsesAffinity(c *gin.Context, body []byte, fullSession bool) (conversation, cacheSession string) {
	keyID := gatewayprotocol.GetAPIKeyIDFromContext(c)
	if keyID <= 0 {
		return "", ""
	}
	session := responsesSessionFromContext(c)
	if session.source == "" {
		// 复合池可直接进入 Forward，不在此处重复登记选号并发。
		session = stageResponsesSession(c, body)
	}
	template := session.template
	switch session.source {
	case "claude_metadata":
		return session.scoped, session.scoped
	case "content":
		conversation = session.scoped
	case "prompt_cache_key":
		seed, prefix := gatewayprotocol.DeriveResponsesAffinitySeeds(c, body)
		if seed == "" {
			return "", ""
		}
		cacheKey := openAIRequestBodyFieldView(c, body, "prompt_cache_key").Str
		conversation = isolateOpenAISessionID(keyID, seed+":"+cacheKey)
		if fullSession && prefix != "" {
			template = prefix + ":" + cacheKey
		}
	}
	if fullSession && template != "" {
		return conversation, isolateOpenAISessionID(keyID, template)
	}
	return conversation, conversation
}

// WS 构建器可能多次投影同一握手。只读取原始入站信号，避免重复散列
// 上一次写入的会话头。内容回退仅来自当前账号的 HTTP 计划。
func applySIWCResponsesHeaders(headers http.Header, c *gin.Context, account *domain.Account) {
	session := responsesSessionFromContext(c)
	if session.source == "" {
		ApplyOpenAISIWCHeadersForAccount(headers, account)
		return
	}
	id := session.scoped
	if !validSIWCConversationHeaders(c.Request.Header) {
		id = ""
	} else if session.source == "content" || session.source == "prompt_cache_key" {
		id = stagedSIWCHTTPPlan(c, account).cacheSession
	}
	applySIWCHeaders(headers, account, id)
}

func validSIWCConversationHeaders(headers http.Header) bool {
	if session, valid := siwcSessionFromHeaders(headers); !valid || session != "" {
		return valid
	}
	var alias string
	for _, name := range gatewayprotocol.ExplicitOpenAIHeaderSessionNames {
		values := headers.Values(name)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 || !validSIWCSessionHeader(values[0]) || (alias != "" && alias != values[0]) {
			return false
		}
		alias = values[0]
	}
	return true
}

// 以实际账号隔离会话，无需通过临时 HTTP 头传递账号范围。
func ApplyOpenAISIWCHeadersForAccount(headers http.Header, account *domain.Account) {
	sessionID, _ := siwcSessionFromHeaders(headers)
	applySIWCHeaders(headers, account, sessionID)
}

// SIWC direct grants use a public API identity. Rebuild session IDs at this
// boundary so client-provided aliases cannot collide across OAuth principals.
func ApplyOpenAISIWCHeaders(headers http.Header) {
	ApplyOpenAISIWCHeadersForAccount(headers, nil)
}

func applySIWCHeaders(headers http.Header, account *domain.Account, sessionID string) {
	if headers == nil {
		return
	}
	for key := range headers {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "x-oai-") || strings.HasPrefix(lower, "x-openai-attach-") {
			delete(headers, key)
		}
	}
	scope := strings.TrimSpace(headers.Get("chatgpt-account-id"))
	if account != nil && account.ID > 0 {
		scope = strconv.FormatInt(account.ID, 10)
	}
	for _, name := range []string{
		"originator", "version", "chatgpt-account-id", "x-openai-fedramp", "conversation_id",
		"session-id", "session_id", "thread-id", "thread_id", "x-client-request-id",
		"x-openai-expected-account-id", "x-openai-subagent", "cookie", siwcHistoryHeader, siwcSessionScopeHeader,
	} {
		deleteOpenAIHeaderEqualFold(headers, name)
	}
	headers.Set("User-Agent", fmt.Sprintf("%s (%s; %s)", openai.SIWCAgentNameHint, runtime.GOOS, runtime.GOARCH))
	if sessionID != "" {
		// SIWC expects a UUID-shaped, stable session identity. Scope it with
		// the selected account/request namespace before deriving the UUID so the
		// same client value cannot collide across tenants or OAuth accounts.
		seed := "siwc-session:" + scope + ":" + sessionID
		headers.Set("session_id", gatewayprotocol.InternalGenerateSessionUUID(seed))
	}
	// 与 ranxi 的请求身份保持一致：每次发送独立生成，不复用会话 ID。
	headers.Set("X-Client-Request-Id", uuid.NewString())
}

// 缺少会话头时可使用正文信号，重复或无效的头则直接丢弃。
func siwcSessionFromHeaders(headers http.Header) (string, bool) {
	var session string
	for key, values := range headers {
		if !strings.EqualFold(key, "session-id") && !strings.EqualFold(key, "session_id") {
			continue
		}
		if session != "" || len(values) != 1 || !validSIWCSessionHeader(values[0]) {
			return "", false
		}
		session = values[0]
	}
	return session, true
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
func normalizeOpenAISIWCBody(body []byte, compact, websocket bool, accounts ...*domain.Account) ([]byte, error) {
	options := siwcRequestOptions{}
	if len(accounts) > 0 {
		options = siwcRequestOptionsForAccount(accounts[0])
	}
	return normalizeOpenAISIWCBodyWithOptions(body, compact, websocket, options)
}

func normalizeOpenAISIWCBodyWithOptions(body []byte, compact, websocket bool, options siwcRequestOptions) ([]byte, error) {
	normalized, err := normalizeOpenAISIWCFields(body, compact, websocket)
	if err != nil {
		return nil, err
	}
	normalized, inputErr := normalizeSIWCInputItemsForWireWithOptions(normalized, options)
	if inputErr != nil {
		return nil, inputErr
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
	} else if !gjson.GetBytes(normalized, "input").Exists() {
		// The SIWC Responses envelope always carries an input array, including
		// metadata-only turns. Omitting it makes the request differ from the
		// upstream contract and can be rejected before dispatch.
		normalized, err = sjson.SetRawBytes(normalized, "input", []byte(`[]`))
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
