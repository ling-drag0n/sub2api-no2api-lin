package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	codexOutboundSessionSeedContextKey = "openai_codex_outbound_session_seed"
	codexOutboundSessionBodyContextKey = "openai_codex_outbound_session_body"
)

// codexOutboundSessionIDs is the isolated projection of one downstream
// conversation. Raw header values are never copied into the upstream request.
type codexOutboundSessionIDs struct {
	installationID  string
	sessionID       string
	threadID        string
	clientRequestID string
	parentThreadID  string
	parentTurnID    string
	rootTurnID      string
	subagent        string
}

// 显式会话和线程头优先。元数据按字段回退，正文只更新 turn_id 时仍能读取头中的线程。
// 出站 ID 按账号隔离，缓存键只在缺少会话和线程时参与推导。
func resolveCodexOutboundSessionIDs(
	c *gin.Context,
	account *domain.Account,
	body []byte,
	promptCacheKey string,
) *codexOutboundSessionIDs {
	if account == nil || !account.IsOpenAIOAuth() {
		return nil
	}

	meta := openAIRequestBodyFieldView(c, body, "client_metadata")
	if strings.TrimSpace(promptCacheKey) == "" {
		promptCacheKey = openAIRequestBodyFieldView(c, body, "prompt_cache_key").Str
	}
	return codexSessionIDsFromMetadata(c, account, meta, promptCacheKey, "")
}

// X-Session-Affinity 只参与选路和缓存，不是声明的会话归属。
func codexDeclaredSessionHeader(c *gin.Context) string {
	return codexInboundHeaderValue(c, "session-id", "session_id", "conversation_id", gatewayprotocol.ClaudeCodeSessionHeader,
		gatewayprotocol.OpenCodeSessionIDHeader, gatewayprotocol.OpenCodeNativeSessionHeader, gatewayprotocol.CodeBuddyConversationHeader)
}

// 续接归属和出站投影共用客户端声明的标识。
func codexClientMetadataIDs(c *gin.Context, meta gjson.Result, sessionHeader, inheritedTurn string) (session, thread string, turn gjson.Result) {
	first := gatewayprotocol.FirstNonEmptyString
	var header gjson.Result
	if raw := meta.Get(openaiws.OpenAIWSTurnMetadataHeader).String(); gjson.Valid(raw) {
		turn = gjson.Parse(raw)
	}
	if inheritedTurn == "" {
		inheritedTurn = codexInboundHeaderValue(c, openaiws.OpenAIWSTurnMetadataHeader)
	}
	if gjson.Valid(inheritedTurn) {
		header = gjson.Parse(inheritedTurn)
	}
	session = first(sessionHeader,
		turn.Get("session_id").Str, meta.Get("session_id").Str, meta.Get("session-id").Str, header.Get("session_id").Str)
	thread = first(codexInboundHeaderValue(c, "thread-id", "thread_id"),
		turn.Get("thread_id").Str, meta.Get("thread_id").Str, meta.Get("thread-id").Str, header.Get("thread_id").Str)
	// 父级字段仍只选一份轮次元数据，优先读正文。
	if !turn.Exists() {
		turn = header
	}
	return session, thread, turn
}

// Full 和 WS 桥接按同一条线程和任务边界复用历史，不使用已投影的出站 ID。
func codexClientConversation(c *gin.Context, meta gjson.Result, inheritedTurn string) (session, thread, lane string) {
	session, thread, turn := codexClientMetadataIDs(c, meta, codexDeclaredSessionHeader(c), inheritedTurn)
	first := gatewayprotocol.FirstNonEmptyString
	switch kind := strings.ToLower(first(turn.Get("request_kind").Str, meta.Get("request_kind").Str)); kind {
	case "", "turn", "prewarm", "compaction":
		if strings.TrimSpace(turn.Get("thread_id").Str) == "" {
			if agent := first(codexInboundHeaderValue(c, "x-openai-subagent"), meta.Get("x-openai-subagent").Str); agent != "" {
				lane = "subagent=" + strings.ToLower(agent)
			}
		}
	default:
		lane = "kind=" + kind
	}
	return session, thread, lane
}

func codexSessionIDsFromMetadata(c *gin.Context, account *domain.Account, meta gjson.Result, promptCacheKey, inheritedTurn string) *codexOutboundSessionIDs {
	first := gatewayprotocol.FirstNonEmptyString
	sessionRaw, threadRaw, turn := codexClientMetadataIDs(c, meta, codexDeclaredSessionHeader(c), inheritedTurn)
	parentThreadRaw := first(meta.Get("x-codex-parent-thread-id").Str, turn.Get("parent_thread_id").Str, codexInboundHeaderValue(c, "x-codex-parent-thread-id"))
	parentTurnRaw := first(meta.Get("parent_turn_id").Str, meta.Get("parentTurnId").Str, turn.Get("parent_turn_id").Str)
	rootTurnRaw := first(meta.Get("root_turn_id").Str, meta.Get("rootTurnId").Str, turn.Get("root_turn_id").Str)
	subagent := first(meta.Get("x-openai-subagent").Str, turn.Get("subagent_kind").Str)
	if !validCodexSubagentValue(subagent) {
		subagent = ""
	}

	// request ID 和 turn_id 每轮都会变，不能用作会话或线程标识。
	if sessionRaw == "" {
		sessionRaw = first(threadRaw, codexInboundHeaderValue(c, gatewayprotocol.OpenCodeSessionAffinityHeader), promptCacheKey)
	}
	if sessionRaw == "" && isNativeResponsesHTTP(c) {
		// 只复用原始入站摘要，不从已改写的历史再推导，也不写回正文。
		session := responsesSessionFromContext(c)
		if session.source == "content" || session.source == "claude_metadata" {
			sessionRaw = session.scoped
		}
	}
	if sessionRaw == "" {
		// Keep the spoofed device/session projection stable per OAuth account
		// instead of generating a new identity on every request with no client
		// session header. Explicit client sessions still receive account-scoped
		// derived IDs above.
		stableSession := resolveConvergedSessionID(account)
		if stableSession == "" {
			stableSession = codexOutboundRequestSeed(c)
		}
		sessionRaw = stableSession
	}
	if threadRaw == "" {
		threadRaw = sessionRaw
	}

	namespace := codexOutboundSessionNamespace(c, account)
	threadID := deriveCodexOutboundSessionUUID("thread", namespace, threadRaw)
	sessionID := deriveCodexOutboundSessionUUID("session", namespace, sessionRaw)
	ids := &codexOutboundSessionIDs{
		installationID:  resolveConvergedInstallationID(account),
		sessionID:       sessionID,
		threadID:        threadID,
		clientRequestID: threadID,
		subagent:        subagent,
	}
	if parentThreadRaw != "" {
		ids.parentThreadID = deriveCodexOutboundSessionUUID("thread", namespace, parentThreadRaw)
	}
	if parentTurnRaw != "" {
		ids.parentTurnID = deriveCodexOutboundSessionUUID("turn", namespace, parentTurnRaw)
	}
	if rootTurnRaw != "" {
		ids.rootTurnID = deriveCodexOutboundSessionUUID("turn", namespace, rootTurnRaw)
	}
	return ids
}

func codexInboundHeaderValue(c *gin.Context, names ...string) string {
	if c == nil || c.Request == nil {
		return ""
	}
	for _, name := range names {
		if value := strings.TrimSpace(c.Request.Header.Get(name)); value != "" {
			return value
		}
	}
	return ""
}

func codexBodyMetadataValue(body []byte, names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(gjson.GetBytes(body, "client_metadata."+name).String()); value != "" {
			return value
		}
	}
	return ""
}

func codexOutboundRequestSeed(c *gin.Context) string {
	if c != nil {
		if value, exists := c.Get(codexOutboundSessionSeedContextKey); exists {
			if seed, ok := value.(string); ok && strings.TrimSpace(seed) != "" {
				return strings.TrimSpace(seed)
			}
		}
		seed := uuid.NewString()
		c.Set(codexOutboundSessionSeedContextKey, seed)
		return seed
	}
	return uuid.NewString()
}

func codexOutboundSessionNamespace(c *gin.Context, account *domain.Account) string {
	if account != nil {
		if virtualKey := strings.TrimSpace(account.CodexVirtualClientKey()); virtualKey != "" {
			return "account:" + virtualKey
		}
	}
	// Keep a deterministic fallback for synthetic tests or incomplete account
	// fixtures that do not expose a virtual-client key yet.
	return fmt.Sprintf("api_key:%d:account:%d", gatewayprotocol.GetAPIKeyIDFromContext(c), accountIDForCodexNamespace(account))
}

func accountIDForCodexNamespace(account *domain.Account) int64 {
	if account == nil {
		return 0
	}
	return account.ID
}

func deriveCodexOutboundSessionUUID(kind, namespace, raw string) string {
	seed := fmt.Sprintf(
		"sub2api:codex:%s:v1:%s:raw:%d:%s",
		kind,
		namespace,
		len(raw),
		raw,
	)
	return deriveCodexStableUUID(seed)
}

// applyCodexOutboundSessionHeaders is called before fingerprint headers are
// staged.  A non-off fingerprint plan therefore remains the final authority;
// this function only removes untrusted raw aliases in that case.
func applyCodexOutboundSessionHeaders(
	c *gin.Context,
	account *domain.Account,
	body []byte,
	promptCacheKey string,
	headers http.Header,
	fingerprintIDs *codexFingerprintIDs,
) {
	if account == nil || !account.IsOpenAIOAuth() || headers == nil {
		return
	}
	if isDistillationGroupRequest(c, account) {
		if sessionID, ok := distillationSessionIDFromContext(c, account); ok {
			apiKeyID := gatewayprotocol.GetAPIKeyIDFromContext(c)
			for _, name := range []string{"session-id", "session_id", "thread-id", "thread_id", "x-client-request-id", "conversation_id"} {
				headers.Del(name)
			}
			headers.Set("session-id", sessionID)
			headers.Set("thread-id", sessionID)
			headers.Set("x-client-request-id", sessionID)
			headers.Set("session_id", isolateOpenAISessionID(apiKeyID, sessionID))
			headers.Set("conversation_id", isolateOpenAISessionID(apiKeyID, sessionID))
		}
		return
	}
	if len(body) == 0 && c != nil {
		if value, exists := c.Get(codexOutboundSessionBodyContextKey); exists {
			if staged, ok := value.([]byte); ok {
				body = staged
			}
		}
	}
	var ids *codexOutboundSessionIDs
	if projection := resolvedCodexMetadataProjection(c, account, body); projection != nil {
		ids = projection.sessionIDs
	} else {
		ids = resolveCodexOutboundSessionIDs(c, account, body, promptCacheKey)
	}
	applyResolvedCodexOutboundSessionHeaders(c, account, headers, fingerprintIDs, ids)
}

func stageCodexOutboundSessionBody(c *gin.Context, body []byte) {
	if c == nil {
		return
	}
	if body == nil {
		c.Set(codexOutboundSessionBodyContextKey, []byte(nil))
		return
	}
	// The payload is immutable for the header-building phase. Keep a slice
	// reference instead of copying potentially multi-megabyte Responses input.
	c.Set(codexOutboundSessionBodyContextKey, body)
}

func applyResolvedCodexOutboundSessionHeaders(
	c *gin.Context,
	account *domain.Account,
	headers http.Header,
	fingerprintIDs *codexFingerprintIDs,
	ids *codexOutboundSessionIDs,
) {
	if account == nil || !account.IsOpenAIOAuth() || headers == nil {
		return
	}
	// Keep the legacy underscore projection used by the gateway's sticky-session
	// and billing code.  It is not the official Codex header, but removing it
	// would break existing compatibility callers and tests.
	legacySessionID := strings.TrimSpace(headers.Get("session_id"))
	legacyConversationID := strings.TrimSpace(headers.Get("conversation_id"))
	for _, name := range []string{
		"session-id",
		"session_id",
		"thread-id",
		"thread_id",
		"x-client-request-id",
		"x-codex-parent-thread-id",
		"x-openai-subagent",
	} {
		headers.Del(name)
	}
	if fingerprintIDs != nil && fingerprintIDs.mode != domain.CodexFingerprintOff {
		return
	}
	if ids == nil {
		return
	}
	headers.Set("session-id", ids.sessionID)
	headers.Set("thread-id", ids.threadID)
	headers.Set("x-client-request-id", ids.clientRequestID)
	if ids.parentThreadID != "" {
		headers.Set("x-codex-parent-thread-id", ids.parentThreadID)
	}
	if ids.subagent != "" {
		headers.Set("x-openai-subagent", ids.subagent)
	}
	if legacySessionID != "" {
		headers.Set("session_id", legacySessionID)
	} else {
		headers.Set("session_id", isolateOpenAISessionID(gatewayprotocol.GetAPIKeyIDFromContext(c), ids.sessionID))
	}
	if legacyConversationID != "" {
		headers.Set("conversation_id", legacyConversationID)
	}
}

// rewriteCodexOutboundSessionMetadata applies the OAuth client_metadata boundary
// and keeps body/header projections on the same isolated IDs. Opaque turn state
// remains untouched; identity, workspace, and approval fields are normalized.
func rewriteCodexOutboundSessionMetadata(body []byte, account *domain.Account, ids *codexOutboundSessionIDs, contexts ...*gin.Context) ([]byte, error) {
	if len(body) == 0 || account == nil || !account.IsOpenAIOAuth() {
		return body, nil
	}
	metadata := gjson.GetBytes(body, "client_metadata")
	if !metadata.Exists() || strings.TrimSpace(metadata.Raw) == "null" {
		return body, nil
	}
	if metadata.Type != gjson.JSON || !metadata.IsObject() {
		rewritten, err := sjson.DeleteBytes(body, "client_metadata")
		if err != nil {
			return body, fmt.Errorf("remove invalid Codex client_metadata: %w", err)
		}
		return rewritten, nil
	}

	clientMetadata, err := gatewayprotocol.DecodeCodexMetadataObject(metadata.Raw)
	if err != nil {
		return body, fmt.Errorf("decode Codex client_metadata: %w", err)
	}
	if !sanitizeOpenAICodexClientMetadataMap(clientMetadata, account, ids) {
		stageCodexMetadataProjection(clientMetadata, account, ids, nil, contexts...)
		return body, nil
	}
	encoded, err := json.Marshal(clientMetadata)
	if err != nil {
		return body, fmt.Errorf("encode Codex client_metadata: %w", err)
	}
	stageCodexMetadataProjection(clientMetadata, account, ids, nil, contexts...)
	return sjson.SetRawBytes(body, "client_metadata", encoded)
}
