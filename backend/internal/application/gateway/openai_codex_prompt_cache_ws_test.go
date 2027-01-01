package gateway

import (
	"context"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	codexPromptCacheWSFirstFrame    = `{"type":"response.create","model":"gpt-5.5","stream":false,"prompt_cache_key":"ws-session-key","prompt_cache_options":{"mode":"explicit","ttl":"30m"},"prompt_cache_breakpoint":"top-level-breakpoint","input":[{"type":"message","role":"user","prompt_cache_breakpoint":"item-breakpoint","content":[{"type":"input_text","text":"literal prompt_cache_breakpoint text stays unchanged","prompt_cache_breakpoint":"content-breakpoint"}]},{"type":"function_call_output","call_id":"call_fixture","output":"keep this output"}],"metadata":{"keep":"yes"}}`
	codexPromptCacheWSFollowUpFrame = `{"type":"response.create","model":"gpt-5.5","stream":false,"previous_response_id":"resp_prompt_cache_1","prompt_cache_key":"ws-session-key","prompt_cache_options":{"mode":"explicit","ttl":"30m"},"prompt_cache_breakpoint":"top-level-breakpoint-2","input":[{"type":"message","role":"user","prompt_cache_breakpoint":"item-breakpoint-2","content":[{"type":"input_text","text":"literal prompt_cache_breakpoint text stays unchanged","prompt_cache_breakpoint":"content-breakpoint-2"}]},{"type":"function_call_output","call_id":"call_fixture_2","output":"keep this output"}],"metadata":{"keep":"yes"}}`
)

func TestCodexPromptCacheWSManagedOutboundFrames(t *testing.T) {
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	upstream := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.completed","response":{"id":"resp_prompt_cache_1","model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}}`),
		[]byte(`{"type":"response.completed","response":{"id":"resp_prompt_cache_2","model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}}`),
	}}
	pool := openaiws.NewOpenAIWSConnPool(cfg)
	pool.SetClientDialerForTest(&openAIWSCaptureDialer{conn: upstream})
	t.Cleanup(pool.Close)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     &testutil.HttpUpstreamRecorder{},
		cache:            &stubGatewayCache{},
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := codexPromptCacheWSOAuthAccount()
	account.Extra = map[string]any{"responses_websockets_v2_enabled": true}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	server, serverErr := startPassthroughLifecycleServer(t, ctx, svc, account)
	defer server.Close()

	client := dialPassthroughLifecycleClientWithPayload(t, server, []byte(codexPromptCacheWSFirstFrame))
	defer func() { _ = client.CloseNow() }()

	require.Equal(t, "resp_prompt_cache_1", gjson.GetBytes(mustReadPassthroughFrame(t, client, ctx), "response.id").String())

	writeWSFrame(t, client, []byte(codexPromptCacheWSFollowUpFrame))
	require.Equal(t, "resp_prompt_cache_2", gjson.GetBytes(mustReadPassthroughFrame(t, client, ctx), "response.id").String())
	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))

	select {
	case err := <-serverErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("managed websocket did not finish")
	}

	require.Len(t, upstream.writes, 2)
	for _, frame := range upstream.writes {
		assertCodexPromptCacheWSFrame(t, []byte(requestToJSONString(frame)))
	}
}

func TestCodexPromptCacheWSAttemptIsolation(t *testing.T) {
	svc, account, c, _, _ := newCodexPrewarmNonStreamFixture(t)
	req, err := decodeOpenAIJSONMap([]byte(`{"model":"gpt-6-luna","input":[{"role":"user","content":[
		{"type":"input_text","text":"keep","prompt_cache_breakpoint":{"mode":"explicit"}}]}],
		"metadata":{"large_id":9007199254740993}}`))
	require.NoError(t, err)
	const marker = "input.0.content.0.prompt_cache_breakpoint"
	for i, target := range []string{"https://relay.example/backend-api/codex", "https://relay.example/v1"} {
		account.Extra["custom_base_url_enabled"] = true
		account.Extra["custom_base_url"] = target
		attempt := openAIWSForwardAttempt{
			service: svc, ctx: context.Background(), c: c, account: account,
			decision: domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2},
		}
		require.NoError(t, attempt.prepare(req, "fixture-token", i+1, ""))
		require.Equal(t, i == 1, gjson.GetBytes(attempt.resolvePayloadJSON(), marker).Exists())
		require.Equal(t, i == 1, gjson.Get(requestToJSONString(attempt.payload), marker).Exists())
		require.Equal(t, "9007199254740993", gjson.Get(requestToJSONString(attempt.payload), "metadata.large_id").Raw)
		require.True(t, gjson.Get(requestToJSONString(req), marker).Exists(), "the next attempt shares the original input")
	}
}

func TestCodexPromptCacheWSFullInputPrewarm(t *testing.T) {
	svc, account, c, _, conn := newCodexPrewarmNonStreamFixture(t,
		`{"type":"response.completed","response":{"id":"resp_warm"}}`,
		`{"type":"response.completed","response":{"id":"resp_final","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}`,
	)
	// 全局预热会复制整个 input，区别于账号级续发的空 input 预热。
	svc.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
	account.Extra[domain.CodexPrewarmContinuationExtraKey] = false
	req, err := decodeOpenAIJSONMap([]byte(`{"model":"gpt-6-luna","prompt_cache_key":"session",
		"input":[{"role":"user","content":[{"type":"input_text","text":"keep","prompt_cache_breakpoint":{"mode":"explicit"}}]}]}`))
	require.NoError(t, err)
	decision := domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2}
	result, err := svc.forwardOpenAIWSV2(context.Background(), c, account, req, "fixture-token", decision,
		false, false, "gpt-6-luna", "gpt-6-luna", time.Now(), 1, "", nil, nil, false)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, conn.writes, 2)
	require.Equal(t, false, conn.writes[0]["generate"])
	for _, frame := range conn.writes {
		part := gjson.Get(requestToJSONString(frame), "input.0.content.0")
		require.Equal(t, "keep", part.Get("text").Str)
		require.False(t, part.Get("prompt_cache_breakpoint").Exists())
		require.Equal(t, "session", frame["prompt_cache_key"])
	}
	require.True(t, gjson.Get(requestToJSONString(req), "input.0.content.0.prompt_cache_breakpoint").Exists())
}

func TestCodexPromptCacheWSPassthroughOutboundFrames(t *testing.T) {
	for _, mode := range []string{"off", "device"} {
		t.Run(mode, func(t *testing.T) { testCodexPromptCacheWSPassthrough(t, mode) })
	}
}

func testCodexPromptCacheWSPassthrough(t *testing.T, mode string) {
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(cfg, upstream)
	account := passthroughLifecycleAccount()
	account.Type = domain.AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "fixture-token"}
	account.Extra = map[string]any{
		"openai_oauth_responses_websockets_v2_mode": domain.OpenAIWSIngressModePassthrough,
		domain.CodexFingerprintModeExtraKey:         mode,
	}
	withSession := func(frame string) []byte {
		return []byte(`{"client_metadata":{"session_id":"room","thread_id":"thread"},` + frame[1:])
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	server, serverErr := startPassthroughLifecycleServer(t, ctx, svc, account)
	defer server.Close()
	client := dialPassthroughLifecycleClientWithPayload(t, server, withSession(codexPromptCacheWSFirstFrame))
	defer func() { _ = client.CloseNow() }()

	firstWrite := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	assertCodexPromptCacheWSFrame(t, firstWrite)
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_prompt_cache_1","model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}}`)
	require.Equal(t, "resp_prompt_cache_1", gjson.GetBytes(mustReadPassthroughFrame(t, client, ctx), "response.id").String())

	control := `{"type":"session.update","session":{"model":"gpt-5.5"},"prompt_cache_breakpoint":"control-value"}`
	writeWSFrame(t, client, []byte(control))
	require.JSONEq(t, control, string(requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)))

	writeWSFrame(t, client, withSession(codexPromptCacheWSFollowUpFrame))
	secondWrite := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
	assertCodexPromptCacheWSFrame(t, secondWrite)
	for field, raw := range map[string]string{"session_id": "room", "thread_id": "thread"} {
		id := gjson.GetBytes(firstWrite, "client_metadata."+field).Str
		require.NotEmpty(t, id, field)
		require.NotEqual(t, raw, id, field)
		require.Equal(t, id, gjson.GetBytes(secondWrite, "client_metadata."+field).Str, field)
	}
	upstream.Send(`{"type":"response.completed","response":{"id":"resp_prompt_cache_2","model":"gpt-5.5","usage":{"input_tokens":1,"output_tokens":1}}}`)
	require.Equal(t, "resp_prompt_cache_2", gjson.GetBytes(mustReadPassthroughFrame(t, client, ctx), "response.id").String())

	require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
	select {
	case err := <-serverErr:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("passthrough websocket did not finish")
	}
}

func codexPromptCacheWSOAuthAccount() *domain.Account {
	return &domain.Account{
		ID:          9001,
		Name:        "prompt-cache-ws-oauth",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{"access_token": "fixture-token"},
	}
}

func writeWSFrame(t *testing.T, conn *coderws.Conn, payload []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	require.NoError(t, conn.Write(ctx, coderws.MessageText, payload))
}

func mustReadPassthroughFrame(t *testing.T, conn *coderws.Conn, ctx context.Context) []byte {
	t.Helper()
	_, payload, err := conn.Read(ctx)
	require.NoError(t, err)
	return payload
}

func assertCodexPromptCacheWSFrame(t *testing.T, payload []byte) {
	t.Helper()
	require.True(t, gjson.ValidBytes(payload))
	require.False(t, gjson.GetBytes(payload, "prompt_cache_breakpoint").Exists())
	require.False(t, gjson.GetBytes(payload, "input.0.prompt_cache_breakpoint").Exists())
	require.False(t, gjson.GetBytes(payload, "input.0.content.0.prompt_cache_breakpoint").Exists())
	require.Equal(t, "ws-session-key", gjson.GetBytes(payload, "prompt_cache_key").String())
	require.False(t, gjson.GetBytes(payload, "prompt_cache_options.mode").Exists())
	require.Equal(t, "30m", gjson.GetBytes(payload, "prompt_cache_options.ttl").Str)
	require.Equal(t, "literal prompt_cache_breakpoint text stays unchanged", gjson.GetBytes(payload, "input.0.content.0.text").String())
	require.Equal(t, "keep this output", gjson.GetBytes(payload, "input.1.output").String())
	require.Equal(t, "yes", gjson.GetBytes(payload, "metadata.keep").String())
}
