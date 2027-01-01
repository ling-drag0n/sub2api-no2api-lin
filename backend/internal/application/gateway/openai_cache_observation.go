package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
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
	conversation string
	sent         atomic.Pointer[domain.CacheObservation]
}

type cacheTurnKey struct{}
type cacheBodyKey struct{}

type cacheHTTPBody struct {
	turn        *openAICacheTurn
	observation domain.CacheObservation
}

func beginCacheTurn(ctx context.Context, conversation string) (context.Context, *openAICacheTurn) {
	if conversation == "" {
		return ctx, nil
	}
	turn := &openAICacheTurn{conversation: conversation}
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

func cacheConversation(c *gin.Context, account *domain.Account, body []byte) string {
	if account == nil || !account.IsOpenAIOAuth() {
		return ""
	}
	index := gatewayprotocol.ReadOnlyOpenAIRequestBodyIndexFor(c, body)
	return cacheConversationFromFields(c, index.Lookup, "")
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
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

func withCacheBody(ctx context.Context, c *gin.Context, body []byte) context.Context {
	turn, _ := ctx.Value(cacheTurnKey{}).(*openAICacheTurn)
	if turn == nil {
		return ctx
	}
	return context.WithValue(ctx, cacheBodyKey{}, &cacheHTTPBody{turn, cacheBodyObservation(c, body, turn.conversation)})
}

func observeCacheHTTPDispatch(req *http.Request) {
	body, _ := req.Context().Value(cacheBodyKey{}).(*cacheHTTPBody)
	if body == nil {
		return
	}
	snapshot := body.observation
	snapshot.Session = openaiws.OutboundSessionDigest(req.Header)
	snapshot.StartedAt = time.Now().UnixMicro()
	body.turn.sent.Store(&snapshot)
}

func cacheWSObservation(c *gin.Context, wire []byte, conversation, session string) *domain.CacheObservation {
	if conversation == "" {
		return nil
	}
	obs := cacheBodyObservation(c, wire, conversation)
	obs.Session = session
	obs.StartedAt = time.Now().UnixMicro()
	return &obs
}

func cacheBodyObservation(c *gin.Context, body []byte, conversation string) domain.CacheObservation {
	index := gatewayprotocol.ReadOnlyOpenAIRequestBodyIndexFor(c, body)
	o := domain.CacheObservation{Conversation: conversation, Key: cacheDigest([]byte(index.Lookup("prompt_cache_key").Str))}
	// OAuth 的 Chat 入口在这里已转成 Responses；只比较上游真正收到的字段。
	tools := index.Lookup("tools")
	if tools.IsArray() && tools.Get("0").Exists() {
		o.Tools = cacheDigest(body[tools.Index : tools.Index+len(tools.Raw)])
	} else {
		o.Tools = cacheDigest(nil)
	}
	// 增量帧没有发送完整历史，不能把新增输入当成首问变化。
	if index.Lookup("previous_response_id").Str != "" {
		return o
	}
	input := index.Lookup("input")
	// 用实际发送的指令及连续 system/developer 到首问的原始片段。
	// 顶层索引与请求准备共用；不复制、规范化或哈希其后的大段历史。
	instructions := index.Lookup("instructions")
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
		h := sha256.New()
		_, _ = h.Write(body[instructions.Index : instructions.Index+len(instructions.Raw)])
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(prefix)
		o.Prefix = hex.EncodeToString(h.Sum(nil)[:12])
	}
	return o
}
