package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// 一次 Forward 只记录最后一次实际出站。请求准备、压缩重试及 keepalive
// 可能跨 goroutine；发布后只读，既不回读压缩体，也不从访问日志反推身份。
type openAICacheTurn struct {
	client *cacheClientSnapshot
	sent   atomic.Pointer[domain.CacheObservation]
}

type cacheTurnKey struct{}
type cacheBodyKey struct{}
type cacheInputKey struct{}

// 只有实际切回 HTTP 才记录，错误文本和未知原因不写入用量。
func cacheHTTPFallback(reason string) string {
	switch reason {
	case "ws_request_size_http", "ws_message_too_big_http", "http_ws_frame_size_http", "http_ws_message_too_big_http":
		return "size"
	case "http_ws_dial_failed_http", "http_ws_upgrade_required_http", "http_ws_ws_unsupported_http", "http_ws_upstream_5xx_http":
		return "handshake"
	case "ws_transport_retry_http", "http_ws_read_event_http", "http_ws_continuation_closed_http", "http_ws_write_request_http":
		return "transport"
	default:
		return "other"
	}
}

// 工具历史恢复、模型映射等发生在 Forward 之前。只在正文已被替换时携带原始摘要。
func WithOpenAICacheInput(ctx context.Context, c *gin.Context, account *domain.Account, original, forwarded []byte) context.Context {
	if sameOpenAIRequestBody(original, forwarded) {
		return ctx
	}
	if input := snapshotCacheClient(c, account, original, ""); input != nil {
		return context.WithValue(ctx, cacheInputKey{}, input)
	}
	return ctx
}

func beginHTTPCacheTurn(ctx context.Context, c *gin.Context, account *domain.Account, body []byte) (context.Context, *openAICacheTurn) {
	client, _ := ctx.Value(cacheInputKey{}).(*cacheClientSnapshot)
	if client == nil {
		client = snapshotCacheClient(c, account, body, "")
	}
	return beginCacheTurn(ctx, client)
}

type cacheHTTPBody struct {
	turn        *openAICacheTurn
	observation domain.CacheObservation
}

func beginCacheTurn(ctx context.Context, client *cacheClientSnapshot) (context.Context, *openAICacheTurn) {
	if client == nil {
		return ctx, nil
	}
	turn := &openAICacheTurn{client: client}
	return context.WithValue(ctx, cacheTurnKey{}, turn), turn
}

func (t *openAICacheTurn) finish(result *domain.OpenAIForwardResult) {
	if t != nil && result != nil && result.CacheObservation == nil {
		result.CacheObservation = completeCacheObservation(t.sent.Load())
	}
}

// 在网关交还本轮结果时计时，而不是等异步计费落库。出站快照发布后保持只读。
func completeCacheObservation(sent *domain.CacheObservation) *domain.CacheObservation {
	if sent == nil {
		return nil
	}
	snapshot := *sent
	snapshot.CompletedAt = time.Now().UnixMicro()
	return &snapshot
}

// 无可信会话也有本轮出站事实；会话只用于决定能否查找上轮。
type cacheClientSnapshot struct {
	conversation string
	key          string
	cachePrompt
}

type cachePrompt struct {
	prefix, instructions, tools string
}

func snapshotCacheClient(c *gin.Context, account *domain.Account, body []byte, inheritedTurn string) *cacheClientSnapshot {
	if account == nil || !account.IsOpenAIOAuth() {
		return nil
	}
	return digestCacheClient(c, body, inheritedTurn)
}

func digestCacheClient(c *gin.Context, body []byte, inheritedTurn string) *cacheClientSnapshot {
	return cacheClientFromFields(c, body, inheritedTurn, gatewayprotocol.ReadOnlyOpenAIRequestBodyIndexFor(c, body).Lookup)
}

func cacheClientFromFields(c *gin.Context, body []byte, inheritedTurn string, lookup func(string) gjson.Result) *cacheClientSnapshot {
	client := &cacheClientSnapshot{
		conversation: cacheConversationFromFields(c, lookup, inheritedTurn),
		cachePrompt:  digestCachePrompt(body, lookup),
	}
	if key := lookup("prompt_cache_key").Str; strings.TrimSpace(key) != "" {
		client.key = cacheDigest([]byte(key))
	}
	return client
}

// 同一客户端帧可能从 API Key 换到 OAuth。原始摘要和回退原因跟随帧而非账号。
const wsCacheInputKey = "openai_ws_cache_input"

type wsCacheFrame struct {
	client   *cacheClientSnapshot
	fallback string
}

func CaptureOpenAIWSCacheInput(c *gin.Context, frame []byte, inheritedTurn string) {
	c.Set(wsCacheInputKey, wsCacheFrame{client: digestCacheClient(c, frame, inheritedTurn)})
}

func currentWSCacheFrame(c *gin.Context) wsCacheFrame {
	value, _ := c.Get(wsCacheInputKey)
	frame, _ := value.(wsCacheFrame)
	return frame
}

// 仅在该帧最终走 HTTP 时读取；重选到 WS 并成功不算回退。
func recordWSBridgeReason(c *gin.Context, reason string) {
	frame := currentWSCacheFrame(c)
	frame.fallback = reason
	c.Set(wsCacheInputKey, frame)
}

func wsCacheClient(c *gin.Context, account *domain.Account, frame []byte, inheritedTurn string) *cacheClientSnapshot {
	if !account.IsOpenAIOAuth() {
		return nil
	}
	if original := currentWSCacheFrame(c).client; original != nil {
		return original
	}
	return digestCacheClient(c, frame, inheritedTurn)
}

// 只认客户端声明的线程和子任务边界，不能用缓存键、相同首问或投影后的 ID 推断。
func cacheConversationFromFields(c *gin.Context, lookup func(string) gjson.Result, inheritedTurn string) string {
	seed := codexConversationSeed(c, lookup("client_metadata"), inheritedTurn)
	if seed == "" {
		seed = claudeCodeMetadataSeed(lookup)
	}
	if seed == "" {
		return ""
	}
	return cacheDigest([]byte(seed))
}

func cacheDigest(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func withCacheBody(ctx context.Context, c *gin.Context, body []byte) context.Context {
	turn, _ := ctx.Value(cacheTurnKey{}).(*openAICacheTurn)
	if turn == nil {
		return ctx
	}
	return context.WithValue(ctx, cacheBodyKey{}, &cacheHTTPBody{turn, cacheBodyObservation(c, body, turn.client)})
}

func observeCacheHTTPDispatch(req *http.Request) {
	body, _ := req.Context().Value(cacheBodyKey{}).(*cacheHTTPBody)
	if body == nil {
		return
	}
	snapshot := body.observation
	snapshot.Session = openaiws.OutboundSessionDigest(req.Header)
	body.turn.record(&snapshot)
}

// 转发内重试只保留最后一次实际派发的快照，不把仅构建未发送的请求计入。
func (t *openAICacheTurn) record(snapshot *domain.CacheObservation) {
	snapshot.StartedAt = time.Now().UnixMicro()
	if previous := t.sent.Load(); previous != nil {
		snapshot.DispatchAttempts = previous.DispatchAttempts + 1
	}
	t.sent.Store(snapshot)
}

func cacheWSObservation(c *gin.Context, wire []byte, client *cacheClientSnapshot, session string) *domain.CacheObservation {
	if client == nil {
		return nil
	}
	obs := cacheBodyObservation(c, wire, client)
	obs.Session = session
	obs.StartedAt = time.Now().UnixMicro()
	return &obs
}

// 只比较网关接收和最终发出的值，不用调度哈希猜测上游缓存键。
func cacheBodyObservation(c *gin.Context, body []byte, client *cacheClientSnapshot) domain.CacheObservation {
	index := gatewayprotocol.ReadOnlyOpenAIRequestBodyIndexFor(c, body)
	prompt := digestCachePrompt(body, index.Lookup)
	key := index.Lookup("prompt_cache_key")
	o := domain.CacheObservation{
		Conversation: client.conversation, ClientKey: client.key,
		ClientPrefix: client.prefix, ClientTools: client.tools, ClientInstructions: client.instructions,
		Prefix: prompt.prefix, Tools: prompt.tools, Instructions: prompt.instructions,
		Mode: "full", DispatchAttempts: 1,
	}
	if format := index.Lookup("text.format"); format.Type != gjson.Null {
		o.Format = cacheDigest([]byte(format.Raw))
	}
	switch {
	case !key.Exists():
		o.KeySource = "none"
	case key.Type != gjson.String:
		o.KeySource = "unknown"
	case strings.TrimSpace(key.Str) == "":
		o.KeySource = "empty"
	default:
		o.Key = cacheDigest([]byte(key.Str))
		o.KeySource = "derived"
		if client.key == o.Key {
			o.KeySource = "client"
		}
	}
	if index.Lookup("previous_response_id").Str != "" {
		o.Mode = "explicit"
	}
	return o
}

// 复用正文索引。只摘要指令、工具及到首问为止的稳定片段，不复制后续历史。
func digestCachePrompt(body []byte, lookup func(string) gjson.Result) cachePrompt {
	instructions := lookup("instructions")
	instructionBytes := body[instructions.Index : instructions.Index+len(instructions.Raw)]
	var p cachePrompt
	// Sum 不会重置哈希状态，指令只读一次，前缀仍为「指令原文 + NUL + 首问」。
	h := sha256.New()
	var sum [sha256.Size]byte
	if len(instructionBytes) > 0 {
		_, _ = h.Write(instructionBytes)
		p.instructions = hex.EncodeToString(h.Sum(sum[:0])[:12])
	}
	if tools := lookup("tools"); tools.IsArray() && tools.Get("0").Exists() {
		p.tools = cacheDigest(body[tools.Index : tools.Index+len(tools.Raw)])
	}
	// 增量帧只包含新增输入，不能把它当作首问。
	if lookup("previous_response_id").Str != "" {
		return p
	}
	input := lookup("input")
	if !input.Exists() {
		input = lookup("messages")
	}
	var prefix []byte
	if input.Type == gjson.String && input.Str != "" {
		prefix = body[input.Index : input.Index+len(input.Raw)]
	} else if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			role := item.Get("role").Str
			if role == "user" || item.Get("type").Str == "input_text" {
				prefix = body[input.Index : item.Index+len(item.Raw)]
				return false
			}
			return role == "system" || role == "developer"
		})
	}
	if len(prefix) != 0 {
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(prefix)
		p.prefix = hex.EncodeToString(h.Sum(sum[:0])[:12])
	}
	return p
}
