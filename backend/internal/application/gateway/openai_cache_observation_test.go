//go:build unit

package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCacheObservationConversationBoundary(t *testing.T) {
	c := responsesAffinityContext(1)
	_, account, _ := siwcForwardFixture(false)
	c.Request.Header.Set("X-Session-Affinity", "shared")
	body := []byte(`{"input":"secret question","prompt_cache_key":"shared"}`)
	require.Empty(t, cacheConversation(c, account, body))
	_, turn := beginCacheTurn(t.Context(), "")
	require.Nil(t, turn)
	require.Nil(t, cacheWSObservation(c, body, "", ""))
	c.Request.Header.Set("thread-id", "client-secret")
	thread := cacheConversation(c, account, body)
	require.NotEmpty(t, thread)
	require.NotContains(t, thread, "client-secret")
	c.Request.Header.Del("thread-id")
	require.Equal(t, thread, cacheConversation(c, account, []byte(`{"client_metadata":{"thread_id":"client-secret","turn_id":"turn-2"}}`)))
	require.NotEqual(t, thread, cacheConversation(c, account, []byte(`{"client_metadata":{"thread_id":"client-secret","request_kind":"review"}}`)))
	require.NotEmpty(t, cacheConversation(c, account, []byte(`{"metadata":{"session_id":"explicit"}}`)))
	account.Type = domain.AccountTypeAPIKey
	c.Request.Header.Set("session_id", "ignored")
	require.Empty(t, cacheConversation(c, account, body))
}

func TestCacheObservationOnlyHashesStableWirePrefix(t *testing.T) {
	c := responsesAffinityContext(1)
	const first = `{"role":"developer","content":"policy"},{"role":"user","content":"secret question"}`
	const tools = `[{"type":"function","name":"secret_tool"}]`
	suffix := `,{"role":"assistant","content":"` + strings.Repeat("x", 1<<20) + `"},{"role":"user","content":"next"}`
	observe := func(instructions, input, extra string) domain.CacheObservation {
		return cacheBodyObservation(c, []byte(fmt.Sprintf(`  {"instructions":"%s","input":[%s]%s}`, instructions, input, extra)), "thread")
	}
	a := observe("rules", first, "")
	require.NotEmpty(t, a.Prefix)
	b := observe("rules", first+suffix, `,"tools":`+tools+`,"prompt_cache_key":"secret-key"`)
	require.Equal(t, a.Prefix, b.Prefix)
	require.NotEqual(t, a.Key, b.Key)
	require.NotEqual(t, a.Tools, b.Tools)
	require.Equal(t, cacheDigest([]byte(tools)), b.Tools)
	require.Equal(t, a.Tools, observe("rules", first, `,"tools":[]`).Tools)
	require.NotEqual(t, a.Prefix, observe("changed", first, "").Prefix)
	require.NotEqual(t, a.Prefix, observe("rules", strings.Replace(first, "question", "changed", 1), "").Prefix)
	require.Empty(t, observe("rules", first, `,"previous_response_id":"resp_a"`).Prefix)
	require.Empty(t, observe("rules", `{"role":"developer","content":"policy"}`, "").Prefix)
	raw, err := json.Marshal(b)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret")
}

func TestCacheObservationRetryUsesLastSentRequest(t *testing.T) {
	ctx, turn := beginCacheTurn(t.Context(), "client")
	newRequest := func(key string) *http.Request {
		req, err := http.NewRequestWithContext(withCacheBody(ctx, nil, []byte(`{"prompt_cache_key":"`+key+`"}`)), http.MethodPost, "/", nil)
		require.NoError(t, err)
		req.Header.Set("session_id", key)
		return req
	}
	observeCacheHTTPDispatch(newRequest("initial"))
	final := newRequest("final")
	observeCacheHTTPDispatch(final)
	_ = newRequest("prepared-only")
	var result domain.OpenAIForwardResult
	turn.finish(&result)
	require.Equal(t, cacheDigest([]byte("final")), result.CacheObservation.Key)
	require.Equal(t, openaiws.OutboundSessionDigest(final.Header), result.CacheObservation.Session)
	requireCacheTurnTimes(t, result.CacheObservation)
	require.Zero(t, turn.sent.Load().CompletedAt)
}

func requireCacheTurnTimes(t *testing.T, obs *domain.CacheObservation) {
	t.Helper()
	require.NotNil(t, obs)
	require.Positive(t, obs.StartedAt)
	require.GreaterOrEqual(t, obs.CompletedAt, obs.StartedAt)
	require.LessOrEqual(t, obs.CompletedAt, time.Now().UnixMicro())
}

func TestCacheObservationSIWCHTTP(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		svc, account, upstream := siwcForwardFixture(passthrough)
		c := responsesAffinityContext(1)
		c.Request.Header.Set("session_id", "client")
		body := []byte(`{"model":"gpt-5.4","prompt_cache_key":"shared","input":"first"}`)
		inbound := gatewayprotocol.OpenAIRequestBodyIndexFor(c, body)
		_ = cacheBodyObservation(c, []byte(`{"input":"other"}`), "id")
		require.Same(t, inbound, gatewayprotocol.OpenAIRequestBodyIndexFor(c, body))
		result, err := svc.Forward(c.Request.Context(), c, account, body)
		require.NoError(t, err)
		obs := result.CacheObservation
		requireCacheTurnTimes(t, obs)
		require.Equal(t, cacheConversation(c, account, body), obs.Conversation)
		require.NotEmpty(t, obs.Session)
		require.Equal(t, openaiws.OutboundSessionDigest(upstream.LastReq.Header), obs.Session)
		require.Equal(t, cacheDigest([]byte(gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Str)), obs.Key)
		require.NotEmpty(t, obs.Prefix)
	}
}

func TestCacheObservationHTTPToWS(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_observation", "[]"))
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
	body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", "")
	result, c := forwardHTTPWSSessionFlowTurn(t, svc, account, body)
	obs := result.CacheObservation
	requireCacheTurnTimes(t, obs)
	require.NotEmpty(t, obs.Session)
	require.NotEmpty(t, obs.Prefix)
	want := cacheBodyObservation(c, conn.payloads()[0], cacheConversation(c, account, body))
	require.Equal(t, want.Key, obs.Key)
	require.Equal(t, want.Prefix, obs.Prefix)
	require.Equal(t, want.Conversation, obs.Conversation)
}

func TestCacheObservationChatToResponses(t *testing.T) {
	for _, siwc := range []bool{false, true} {
		svc, account, upstream := siwcForwardFixture(false)
		if !siwc {
			delete(account.Credentials, "auth_mode")
		}
		c := responsesAffinityContext(1)
		c.Request.URL.Path = "/v1/chat/completions"
		c.Request.Header.Set("session_id", "chat-client")
		body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"first"}]}`)
		result, err := svc.ForwardAsChatCompletions(t.Context(), c, account, body, "", "")
		require.NoError(t, err)
		requireCacheTurnTimes(t, result.CacheObservation)
		require.NotEmpty(t, result.CacheObservation.Prefix)
		require.Equal(t, openaiws.OutboundSessionDigest(upstream.LastReq.Header), result.CacheObservation.Session)
		require.Equal(t, cacheDigest([]byte(gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Str)), result.CacheObservation.Key)
	}
}

func BenchmarkCacheObservationWithIndexedHistory(b *testing.B) {
	c := responsesAffinityContext(1)
	body := []byte(`{"input":[{"role":"user","content":"first"},{"role":"assistant","content":"` + strings.Repeat("x", 1<<20) + `"}]}`)
	gatewayprotocol.OpenAIRequestBodyIndexFor(c, body)
	b.ReportAllocs()
	for b.Loop() {
		_ = cacheBodyObservation(c, body, "thread")
	}
}

func TestCacheObservationWSManagedAndHTTPBridge(t *testing.T) {
	for _, mode := range []string{domain.OpenAIWSIngressModeCtxPool, domain.OpenAIWSIngressModeHTTPBridge} {
		t.Run(mode, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_ws", "[]"))
			svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
			account.Extra["openai_oauth_responses_websockets_v2_mode"] = mode
			_, _, httpUpstream := siwcForwardFixture(false)
			svc.httpUpstream = httpUpstream
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			results := make(chan *domain.OpenAIForwardResult, 1)
			server, serverErr := startPassthroughLifecycleServer(t, ctx, svc, account, &openaiws.OpenAIWSIngressHooks{
				AfterTurn: func(_ int, result *domain.OpenAIForwardResult, _ error) { results <- result },
			})
			defer server.Close()
			frame := []byte(`{"type":"response.create","model":"gpt-5.4","client_metadata":{"thread_id":"body-only"},"prompt_cache_key":"managed","input":"first"}`)
			client := dialPassthroughLifecycleClientWithPayload(t, server, frame)
			defer func() { _ = client.CloseNow() }()
			select {
			case result := <-results:
				require.NotNil(t, result)
				requireCacheTurnTimes(t, result.CacheObservation)
				require.Equal(t, cacheConversation(nil, account, frame), result.CacheObservation.Conversation)
				var wire []byte
				if mode == domain.OpenAIWSIngressModeHTTPBridge {
					require.Empty(t, conn.payloads())
					wire = httpUpstream.LastBody
				} else {
					require.Len(t, conn.payloads(), 1)
					wire = conn.payloads()[0]
				}
				require.NotEmpty(t, wire)
				require.Equal(t, cacheDigest([]byte(gjson.GetBytes(wire, "prompt_cache_key").Str)), result.CacheObservation.Key)
			case err := <-serverErr:
				t.Fatalf("ingress stopped before result: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestCacheObservationWSInheritedTurnMetadataKeepsConversation(t *testing.T) {
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t)
	c := newHTTPWSSessionIdentityContext()
	session := openAIWSIngressSession{
		ctx: t.Context(), c: c, account: account, service: svc,
		originalModel: "gpt-5.1",
	}
	frame := func(turn int, meta string) string {
		t.Helper()
		payload, err := session.parseClientPayload(turn, []byte(`{"type":"response.create","model":"gpt-5.1","input":"test","client_metadata":`+meta+`}`))
		require.NoError(t, err)
		return payload.cacheConversation
	}
	first := frame(1, `{"x-codex-turn-metadata":"{\"session_id\":\"room\",\"thread_id\":\"thread-a\",\"window_id\":\"window-a\"}"}`)
	require.NotEmpty(t, first)
	require.Equal(t, first, frame(2, `{}`))
	assert.Equal(t, first, frame(3, `{"x-codex-window-id":"window-a"}`))
	// 直接声明的 thread_id 优先于上一帧继承的元数据。
	direct := frame(4, `{"thread_id":"thread-b"}`)
	override := frame(5, `{"x-codex-turn-metadata":"{\"thread_id\":\"thread-b\"}"}`)
	require.NotEmpty(t, override)
	require.NotEqual(t, first, override)
	require.Equal(t, override, direct)
	require.Empty(t, frame(6, `{"x-codex-window-id":"window-b"}`))
}

func TestCacheObservationWSPassthroughTurns(t *testing.T) {
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(cfg, upstream)
	account := passthroughLifecycleAccount()
	account.Type = domain.AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "test"}
	account.Extra = map[string]any{"openai_oauth_responses_websockets_v2_mode": domain.OpenAIWSIngressModePassthrough}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	results := make(chan *domain.OpenAIForwardResult, 2)
	server, _ := startPassthroughLifecycleServer(t, ctx, svc, account, &openaiws.OpenAIWSIngressHooks{
		AfterTurn: func(_ int, result *domain.OpenAIForwardResult, _ error) { results <- result },
	})
	defer server.Close()
	frame := func(key string) []byte {
		return []byte(`{"type":"response.create","model":"gpt-5.1","client_metadata":{"thread_id":"thread"},"input":"hello","prompt_cache_key":"` + key + `"}`)
	}
	client := dialPassthroughLifecycleClientWithPayload(t, server, frame("a"))
	defer func() { _ = client.CloseNow() }()
	var previousEnd int64
	for _, key := range []string{"a", "b"} {
		if key == "b" {
			require.NoError(t, client.Write(ctx, coderws.MessageText, frame(key)))
		}
		wire := requirePassthroughUpstreamWrite(t, upstream, time.Second)
		upstream.Send(`{"type":"response.completed","response":{"id":"resp_` + key + `","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`)
		_, err := readPassthroughLifecycleFrame(t, client, time.Second)
		require.NoError(t, err)
		select {
		case result := <-results:
			require.NotNil(t, result)
			requireCacheTurnTimes(t, result.CacheObservation)
			require.GreaterOrEqual(t, result.CacheObservation.StartedAt, previousEnd)
			previousEnd = result.CacheObservation.CompletedAt
			require.Equal(t, cacheDigest([]byte(gjson.GetBytes(wire, "prompt_cache_key").Str)), result.CacheObservation.Key)
			require.Equal(t, cacheConversation(nil, account, frame(key)), result.CacheObservation.Conversation)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
