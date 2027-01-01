//go:build unit

package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardResponsesCacheRequest(t *testing.T, c *gin.Context, credential string, body []byte, passthrough bool, mode string) *testutil.HttpUpstreamRecorder {
	t.Helper()
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
	account := instructionsEchoOAuthAccount(passthrough)
	if account.Extra == nil {
		account.Extra = make(map[string]any)
	}
	account.Extra[domain.CodexFingerprintModeExtraKey] = mode
	account.Credentials = map[string]any{"access_token": "test", "chatgpt_account_id": credential}
	hash, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, body)
	defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
	_, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, upstream.LastReq)
	return upstream
}

func TestResponsesOutboundAffinityAcrossTurns(t *testing.T) {
	var direct [2]string
	for _, path := range []struct {
		mode string
		pass bool
	}{{"off", false}, {"off", true}, {"device", false}, {"device", true}} {
		send := func(key int64, requestID, input, extra string, headers ...string) [2]string {
			t.Helper()
			c := responsesAffinityContext(key)
			c.Request.Header.Set("x-client-request-id", requestID)
			for i := 0; i < len(headers); i += 2 {
				c.Request.Header.Set(headers[i], headers[i+1])
			}
			body := []byte(`{"model":"gpt-6.1-terra","instructions":"test","stream":true,"input":` + input + extra + `}`)
			up := forwardResponsesCacheRequest(t, c, "acct", body, path.pass, path.mode)
			h := up.LastReq.Header
			require.NotEmpty(t, h.Get("session-id"))
			require.NotEmpty(t, h.Get("thread-id"))
			require.NotEmpty(t, h.Get("session_id"))
			require.Equal(t, h.Get("thread-id"), h.Get("x-client-request-id"))
			if len(headers) == 0 && extra == "" {
				require.False(t, gjson.GetBytes(up.LastBody, "prompt_cache_key").Exists())
			}
			return [2]string{h.Get("session-id"), h.Get("thread-id")}
		}
		const first = `[{"role":"user","content":"hi"}]`
		const next = `[{"role":"user","content":"hi"},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]`
		anon := send(7, "request-1", first, "")
		if path.mode == "off" && !path.pass {
			direct = anon
		}
		require.Equal(t, direct, anon, path)
		require.Equal(t, anon, send(7, "request-2", next, ""), path)
		require.Equal(t, anon, send(7, "", next, `,"client_metadata":{"turn_id":"turn-2"}`))
		require.NotEqual(t, anon, send(8, "request-1", first, ""))
		require.NotEqual(t, anon, send(7, "request-1", `[{"role":"user","content":"other"}]`, ""))
		room := send(7, "request-1", first, "", "session-id", "room")
		require.Equal(t, room, send(7, "request-2", next, "", "X-Session-Affinity", "room"))
		require.Equal(t, room, send(7, "request-2", next, "", "conversation_id", "room", "X-Session-Id", "other"))
		thread := send(7, "request-1", first, `,"prompt_cache_key":"a"`, "thread-id", "thread")
		require.Equal(t, thread, send(7, "request-2", next, `,"prompt_cache_key":"b"`, "thread-id", "thread"))
		require.Equal(t, thread, send(7, "request-3", next, `,"client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"thread\"}"}`))
		// 本轮元数据只更新 turn_id 时，仍应使用请求头中的稳定线程。
		require.Equal(t, thread, send(7, "request-4", next, `,"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"turn-4\"}"}`,
			"x-codex-turn-metadata", `{"thread_id":"thread"}`))
		both := send(7, "request-5", next, `,"client_metadata":{"session_id":"room","thread_id":"thread"}`)
		require.Equal(t, [2]string{room[0], thread[1]}, both)
		cache := send(7, "request-1", first, `,"prompt_cache_key":"stable"`)
		require.Equal(t, cache, send(7, "request-2", next, `,"prompt_cache_key":"stable"`))
		require.NotEqual(t, cache, send(7, "request-2", next, `,"prompt_cache_key":"other"`))
	}
}

func BenchmarkResponsesOutboundSession(b *testing.B) {
	account := instructionsEchoOAuthAccount(false)
	for name, size := range map[string]int{"short": 64, "1MiB": 1 << 20} {
		body := []byte(`{"model":"m","input":[{"role":"user","content":"hi"},{"role":"assistant","content":"` + strings.Repeat("x", size) + `"}],"client_metadata":{"turn_id":"turn"}}`)
		c := responsesAffinityContext(7)
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		stageResponsesSession(c, body)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				resolveCodexOutboundSessionIDs(c, account, body, "")
			}
		})
	}
}

func TestResponsesNativeToolHistoryPrefix(t *testing.T) {
	const history = `{"type":"function_call","id":"fc_item","name":"lookup","arguments":"{\"z\": 1, \"a\": 2}","call_id":"call_original"},{"type":"function_call_output","call_id":"call_original","output":"ok"}`
	for _, tc := range []struct{ parent, tail string }{
		{},
		{parent: `,"previous_response_id":null`},
		{parent: `,"previous_response_id":""`},
		{parent: `,"previous_response_id":" "`},
		{tail: `,{"role":"user","content":"next"},{"type":"function_call","call_id":"legacy","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"legacy","output":"done"}`},
	} {
		body := []byte(`{"model":"gpt-6.1-terra","instructions":"test","stream":true,"input":[{"role":"user","content":"hi"},` + history + tc.tail + `]` + tc.parent + `}`)
		up := forwardResponsesCacheRequest(t, responsesAffinityContext(7), "acct", body, false, "off")
		items := gjson.GetBytes(up.LastBody, "input").Array()
		require.GreaterOrEqual(t, len(items), 3)
		require.JSONEq(t, "["+history+"]", "["+items[1].Raw+","+items[2].Raw+"]")
		if tc.tail != "" {
			require.Len(t, items, 6)
			require.Equal(t, "fc_legacy", items[4].Get("call_id").Str)
			require.Equal(t, "fc_legacy", items[5].Get("call_id").Str)
		}
	}
}

func TestResponsesHeaderPromptCacheKey(t *testing.T) {
	forward := func(apiKeyID int64, credential, header, session, extra string, passthrough bool) (string, string) {
		t.Helper()
		c := responsesAffinityContext(apiKeyID)
		c.Request.Header.Set(header, session)
		body := []byte(`{"model":"gpt-6.1-terra","instructions":"test","stream":true,"input":[{"role":"user","content":"hi"}]` + extra + `}`)
		upstream := forwardResponsesCacheRequest(t, c, credential, body, passthrough, "off")
		return gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String(), upstream.LastReq.Header.Get("session_id")
	}
	key, session := forward(7, "acct", "X-Session-Id", "session-a", "", false)
	require.NotEmpty(t, key)
	require.NotEmpty(t, session)
	require.NotContains(t, key, "session-a")
	require.NotContains(t, session, "session-a")
	next, nextSession := forward(7, "acct", "X-Session-Id", "session-a", `,"metadata":{"turn":"2"}`, false)
	require.Equal(t, key, next)
	require.Equal(t, session, nextSession)
	otherKey, _ := forward(8, "acct", "X-Session-Id", "session-a", "", false)
	otherAccount, _ := forward(7, "other", "X-Session-Id", "session-a", "", false)
	otherSession, _ := forward(7, "acct", "X-Session-Id", "session-b", "", false)
	require.NotEqual(t, key, otherKey)
	require.NotEqual(t, key, otherAccount)
	require.NotEqual(t, key, otherSession)
	for _, header := range []string{"X-Session-Affinity", "X-OpenCode-Session", "X-Conversation-ID", "Session-Id", "session_id", "conversation_id"} {
		alias, _ := forward(7, "acct", header, "session-a", "", false)
		require.Equal(t, key, alias, header)
	}
	const explicit = `,"prompt_cache_key":"chosen"`
	chosen, _ := forward(7, "acct", "X-Session-Id", "session-a", explicit, false)
	withoutHeader, _ := forward(7, "acct", "X-Request-Id", "turn-b", explicit, false)
	require.NotEmpty(t, chosen)
	require.Equal(t, withoutHeader, chosen)
	require.NotEqual(t, key, chosen)
	empty, _ := forward(7, "acct", "X-Session-Id", "session-a", ` ,"prompt_cache_key":""`, false)
	require.Empty(t, empty)
	noSession, _ := forward(7, "acct", "X-Request-Id", "turn-a", "", false)
	require.Empty(t, noSession)
	pass, _ := forward(7, "acct", "X-Session-Id", "session-a", "", true)
	require.Empty(t, pass)
}

func TestResponsesHeaderPromptCacheKeyScope(t *testing.T) {
	for _, tc := range []struct {
		path      string
		transport OpenAIClientTransport
		keyID     int64
	}{
		{"/v1/responses/compact", OpenAIClientTransportHTTP, 1},
		{"/v1/chat/completions", OpenAIClientTransportHTTP, 1},
		{"/v1/responses", OpenAIClientTransportWS, 1},
		{"/v1/responses", OpenAIClientTransportHTTP, 0},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
		c.Request.Header.Set("X-Session-Id", "s1")
		SetOpenAIClientTransport(c, tc.transport)
		require.Empty(t, responsesHeaderPromptCacheKey(c, instructionsEchoOAuthAccount(false), tc.keyID))
	}
}
