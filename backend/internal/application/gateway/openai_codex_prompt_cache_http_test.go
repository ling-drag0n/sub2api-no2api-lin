package gateway

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodexPromptCacheHTTPFirstAttempt(t *testing.T) {
	for _, tc := range []struct {
		name        string
		path        string
		stream      bool
		passthrough bool
	}{
		{"ordinary", "/v1/responses", false, false},
		{"stream", "/v1/responses", true, false},
		{"compact", "/v1/responses/compact", false, false},
		{"passthrough", "/v1/responses", false, true},
		{"passthrough_stream", "/v1/responses", true, true},
		{"passthrough_compact", "/v1/responses/compact", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-6-luna","stream":` + strconv.FormatBool(tc.stream) + `,
				"instructions":"test","prompt_cache_key":"session","prompt_cache_breakpoint":{},
				"prompt_cache_options":{"mode":"explicit","ttl":"30m"},
				"input":[{"role":"user","type":"message","prompt_cache_breakpoint":true,
					"content":[{"type":"input_text","text":"literal prompt_cache_breakpoint","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`)
			original := bytes.Clone(body)
			account := newOpenAIOAuthNamespaceTestAccount()
			account.Extra = map[string]any{"openai_passthrough": tc.passthrough}
			c := newOpenAIRejectedFieldTestContext(body)
			c.Request.URL.Path = tc.path
			upstream := &testutil.HttpUpstreamRecorder{}
			upstream.OnDo = func() {
				for _, path := range []string{"prompt_cache_breakpoint", "input.0.prompt_cache_breakpoint", "input.0.content.0.prompt_cache_breakpoint"} {
					if gjson.GetBytes(upstream.LastBody, path).Exists() {
						upstream.Resp = newOpenAIRejectedFieldTestResponse(http.StatusBadRequest, `{"error":{"code":"invalid_parameter","message":"prompt_cache_breakpoint is not supported on this model","param":"prompt_cache_breakpoint","type":"invalid_request_error"}}`)
						return
					}
				}
				const response = `{"id":"resp_cache","object":"response","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`
				if tc.stream {
					upstream.Resp = newOpenAIRejectedFieldTestResponse(http.StatusOK, "data: {\"type\":\"response.completed\",\"response\":"+response+"}\n\n")
					upstream.Resp.Header.Set("Content-Type", "text/event-stream")
					return
				}
				upstream.Resp = newOpenAIRejectedFieldTestResponse(http.StatusOK, response)
			}

			result, err := newOpenAIRejectedFieldTestService(upstream).Forward(context.Background(), c, account, body)
			require.Len(t, upstream.Requests, 1, "the first request must already be compatible")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, c.Writer.Status())
			require.Equal(t, "/backend-api/codex"+tc.path[len("/v1"):], upstream.LastReq.URL.Path)
			require.Equal(t, 2, result.Usage.InputTokens)
			require.Equal(t, 1, result.Usage.OutputTokens)
			require.Equal(t, "session", gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String())
			require.False(t, gjson.GetBytes(upstream.LastBody, "prompt_cache_options.mode").Exists())
			if tc.passthrough {
				require.Equal(t, "30m", gjson.GetBytes(upstream.LastBody, "prompt_cache_options.ttl").Str)
			}
			require.Equal(t, "literal prompt_cache_breakpoint", gjson.GetBytes(upstream.LastBody, "input.0.content.0.text").String())
			require.Equal(t, original, body, "a failover attempt must retain the client request")
		})
	}
}

// Wei-Shaw/sub2api#9530 的请求形态：没有顶层缓存选项，只有 system 消息的两个内容块带断点。
func TestCodexPromptCacheSystemContent(t *testing.T) {
	body := []byte(`{"model":"gpt-6.3-astra","stream":false,"prompt_cache_key":"system-session",
		"input":[{"role":"system","content":[
			{"type":"input_text","text":"stable policy","prompt_cache_breakpoint":{"mode":"explicit"}},
			{"type":"input_text","text":"stable context","prompt_cache_breakpoint":{"mode":"explicit"}}]},
			{"role":"user","content":"hello"}]}`)
	upstream := &testutil.HttpUpstreamRecorder{Resp: openAIPassthroughTransportRetrySuccessResponse()}
	result, err := newOpenAIRejectedFieldTestService(upstream).Forward(context.Background(),
		newOpenAIRejectedFieldTestContext(body), newOpenAIOAuthNamespaceTestAccount(), body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.Requests, 1)
	require.NotContains(t, string(upstream.LastBody), `"prompt_cache_breakpoint"`)
	require.Equal(t, "system-session", gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String())
	require.Contains(t, string(upstream.LastBody), "stable policy")
	require.Contains(t, string(upstream.LastBody), "stable context")
	require.Contains(t, string(upstream.LastBody), "hello")
}

func TestCodexPromptCachePublicRelayForward(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run("passthrough="+strconv.FormatBool(passthrough), func(t *testing.T) {
			account := openAIOAuthCustomRelayAccount()
			account.Extra["custom_base_url"] = "https://relay.example/v1"
			account.Extra["openai_passthrough"] = passthrough
			body := []byte(`{"model":"gpt-5.5","instructions":"test","stream":false,"prompt_cache_options":{"mode":"explicit","ttl":"30m"},
				"input":[{"type":"message","role":"user","internal_chat_message_metadata_passthrough":{},
				"content":[{"type":"input_text","text":"keep","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`)
			upstream := &testutil.HttpUpstreamRecorder{Resp: openAIPassthroughTransportRetrySuccessResponse()}
			svc := newOpenAIRejectedFieldTestService(upstream)
			svc.cfg = openAIOAuthCustomRelayTestService().cfg
			_, err := svc.Forward(t.Context(), newOpenAIRejectedFieldTestContext(body), account, body)
			require.NoError(t, err)
			require.Len(t, upstream.Requests, 1)
			require.Equal(t, "/v1/responses", upstream.LastReq.URL.Path)
			require.Equal(t, "explicit", gjson.GetBytes(upstream.LastBody, "input.0.content.0.prompt_cache_breakpoint.mode").Str)
			require.False(t, gjson.GetBytes(upstream.LastBody, "input.0.internal_chat_message_metadata_passthrough").Exists())
			if passthrough {
				require.Equal(t, "explicit", gjson.GetBytes(upstream.LastBody, "prompt_cache_options.mode").Str)
			}
		})
	}
}

func TestCodexPromptCacheHTTPBuilderScope(t *testing.T) {
	siwc := newOpenAIOAuthNamespaceTestAccount()
	siwc.Credentials["auth_mode"] = domain.OpenAIAuthModeSIWC
	relay := openAIOAuthCustomRelayAccount()
	relay.Extra["custom_base_url"] = "https://relay.example/v1"
	for _, tc := range []struct {
		name    string
		account *domain.Account
		path    string
		keep    bool
	}{
		{"codex_relay", openAIOAuthCustomRelayAccount(), "/backend-api/codex/responses", false},
		{"public_relay", relay, "/v1/responses", true},
		{"siwc", siwc, "/v1/responses", true},
		{"api_key", newOpenAIRejectedFieldTestAccount(), "/v1/responses", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-6-luna","input":[{"role":"user","content":[{"type":"input_text","text":"keep","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`)
			req, err := openAIOAuthCustomRelayTestService().buildUpstreamRequest(context.Background(),
				newOpenAIRejectedFieldTestContext(body), tc.account, body, "fixture-token", false, "", true)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, req.Body.Close()) })
			require.Equal(t, tc.path, req.URL.Path)
			out, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			if req.Header.Get("Content-Encoding") == "zstd" {
				out = decodeZstdBody(t, out)
			}
			require.Equal(t, tc.keep, gjson.GetBytes(out, "input.0.content.0.prompt_cache_breakpoint").Exists())
			require.Equal(t, "keep", gjson.GetBytes(out, "input.0.content.0.text").String())
		})
	}
}

func TestCodexPromptCacheHTTPAccountSwitch(t *testing.T) {
	body := []byte(`{"model":"gpt-5.5","instructions":"test","stream":false,"prompt_cache_key":"same","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi","prompt_cache_breakpoint":{}}]}]}`)
	c := newOpenAIRejectedFieldTestContext(body)
	upstream := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		newOpenAIRejectedFieldTestResponse(503, `{"error":{"message":"unavailable"}}`),
		newOpenAIRejectedFieldTestResponse(200, `{"id":"resp_public","output":[],"usage":{"input_tokens":1,"output_tokens":1}}`),
	}}
	svc := newOpenAIRejectedFieldTestService(upstream)
	_, err := svc.Forward(context.Background(), c, newOpenAIOAuthNamespaceTestAccount(), body)
	var failover *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	result, err := svc.Forward(context.Background(), c, newOpenAIRejectedFieldTestAccount(), body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.Bodies, 2)
	const marker = "input.0.content.0.prompt_cache_breakpoint"
	require.False(t, gjson.GetBytes(upstream.Bodies[0], marker).Exists())
	require.True(t, gjson.GetBytes(upstream.Bodies[1], marker).Exists())
	require.True(t, gjson.GetBytes(body, marker).Exists())
}

func TestCodexPromptCacheCompressionRetry(t *testing.T) {
	upstream := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		newOpenAIRejectedFieldTestResponse(400, `{"detail":"Bad Request"}`),
		openAIPassthroughTransportRetrySuccessResponse(),
	}}
	svc, c, _, account, _ := newOpenAIPassthroughTransportRetryFixture(t, upstream)
	body := compressionTestBody(t, c, []byte(`{"model":"gpt-5.5","stream":false,"input":"hi","prompt_cache_breakpoint":{}}`))
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.Bodies, 2)
	require.Equal(t, "zstd", upstream.Requests[0].Header.Get("Content-Encoding"))
	require.Empty(t, upstream.Requests[1].Header.Get("Content-Encoding"))
	require.False(t, gjson.GetBytes(upstream.Bodies[0], "prompt_cache_breakpoint").Exists())
	require.Equal(t, upstream.Bodies[0], upstream.Bodies[1])
}

func TestCodexPromptCacheHTTPToWSPrewarm(t *testing.T) {
	svc, account, c, _, conn := newCodexPrewarmNonStreamFixture(t,
		`{"type":"response.completed","response":{"id":"resp_warm"}}`,
		`{"type":"response.completed","response":{"id":"resp_final","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
	)
	body := []byte(`{"model":"gpt-5.1","stream":false,"prompt_cache_key":"session","prompt_cache_breakpoint":{},
		"input":[{"role":"user","type":"message","prompt_cache_breakpoint":true,
			"content":[{"type":"input_text","text":"keep","prompt_cache_breakpoint":{}}]}]}`)
	original := bytes.Clone(body)
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.True(t, result.OpenAIWSMode)
	require.Len(t, conn.writes, 2)
	require.Equal(t, false, conn.writes[0]["generate"])
	require.Equal(t, "resp_warm", conn.writes[1]["previous_response_id"])
	for _, write := range conn.writes {
		require.Equal(t, "session", write["prompt_cache_key"])
		require.NotContains(t, requestToJSONString(write), `"prompt_cache_breakpoint"`)
	}
	require.Contains(t, requestToJSONString(conn.writes[1]), "keep")
	require.Equal(t, original, body)
}

func TestCodexPromptCacheWSToHTTPBridge(t *testing.T) {
	upstream := &testutil.HttpUpstreamRecorder{Resp: openAIPassthroughTransportRetrySuccessResponse()}
	svc := newOpenAIRejectedFieldTestService(upstream)
	payload := []byte(`{"type":"response.create","model":"gpt-5.5","prompt_cache_key":"session","input":[{"role":"user","content":[{"type":"input_text","text":"keep","prompt_cache_breakpoint":{}}]}]}`)
	c := newOpenAIRejectedFieldTestContext(payload)
	c.Request.Method = http.MethodGet
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, newOpenAIOAuthNamespaceTestAccount(),
		"test-token", payload, len(payload), "gpt-5.5", "", "", "", "", 1, func([]byte) error { return nil })
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, upstream.Requests, 1)
	require.False(t, gjson.GetBytes(upstream.LastBody, "input.0.content.0.prompt_cache_breakpoint").Exists())
	require.Equal(t, "keep", gjson.GetBytes(upstream.LastBody, "input.0.content.0.text").String())
	require.Equal(t, "session", gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String())
}
