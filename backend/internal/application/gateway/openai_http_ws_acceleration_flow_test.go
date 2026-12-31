package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type accelerationDialResult struct {
	conn    openaiws.OpenAIWSClientConn
	status  int
	headers http.Header
	body    []byte
	err     error
}

type accelerationSequenceDialer struct {
	mu      sync.Mutex
	results []accelerationDialResult
	calls   int
	headers []http.Header
}

func (d *accelerationSequenceDialer) Dial(_ context.Context, _ string, headers http.Header, _ string) (openaiws.OpenAIWSClientConn, int, http.Header, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.headers = append(d.headers, headers.Clone())
	index := d.calls
	d.calls++
	if index >= len(d.results) {
		index = len(d.results) - 1
	}
	result := d.results[index]
	if result.err != nil {
		return nil, result.status, openaiws.CloneHeader(result.headers), &openaiws.OpenAIWSHandshakeError{
			Body: append([]byte(nil), result.body...),
			Err:  result.err,
		}
	}
	return result.conn, result.status, openaiws.CloneHeader(result.headers), nil
}

func (d *accelerationSequenceDialer) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

type accelerationTokenProvider struct {
	GatewayOpenAITokenProvider
	refreshes atomic.Int32
}

func (p *accelerationTokenProvider) RefreshAfterUnauthorized(context.Context, *domain.Account) error {
	p.refreshes.Add(1)
	return nil
}

func (p *accelerationTokenProvider) GetAccessToken(context.Context, *domain.Account) (string, error) {
	return "refreshed-fixture-token", nil
}

type accelerationFailConn struct {
	writeErr error
	readErr  error
	closed   atomic.Bool
}

func (c *accelerationFailConn) WriteJSON(context.Context, any) error {
	if c.writeErr != nil {
		return c.writeErr
	}
	return nil
}

func (c *accelerationFailConn) ReadMessage(context.Context) ([]byte, error) {
	if c.readErr != nil {
		return nil, c.readErr
	}
	return nil, io.EOF
}

func (c *accelerationFailConn) Ping(context.Context) error { return nil }

func (c *accelerationFailConn) Close() error {
	c.closed.Store(true)
	return nil
}

func newHTTPWSSSEAccelerationFlowFixture(
	t *testing.T,
	dialer openaiws.OpenAIWSClientDialer,
	httpUpstream *testutil.HttpUpstreamRecorder,
) (*OpenAIGatewayService, *domain.Account, *gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.IngressModeDefault = domain.OpenAIWSIngressModeOff
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 1
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 2
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 2

	pool := openaiws.NewOpenAIWSConnPool(cfg)
	pool.SetClientDialerForTest(dialer)
	t.Cleanup(pool.Close)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		cache:            &stubGatewayCache{},
		httpUpstream:     httpUpstream,
		openaiWSPool:     pool,
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}
	account := &domain.Account{
		ID:          9101,
		Name:        "http-ws-acceleration-fixture",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Status:      domain.StatusActive,
		Schedulable: true,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token":       "fixture-token",
			"refresh_token":      "fixture-refresh-token",
			"chatgpt_account_id": "fixture-account",
		},
		Extra: map[string]any{
			domain.OpenAIWSSSEAccelerationExtraKey:      true,
			"openai_oauth_responses_websockets_v2_mode": domain.OpenAIWSIngressModeOff,
		},
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "http-ws-acceleration-fixture/1.0")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	return svc, account, c, recorder
}

func TestHTTPWSSSEAccelerationForwardUsesWSWhenAccountWSModeOff(t *testing.T) {
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.output_text.delta","response_id":"resp_accel","delta":"ok"}`),
		[]byte(`{"type":"response.completed","response":{"id":"resp_accel","model":"gpt-5.6","usage":{"input_tokens":4,"output_tokens":2}}}`),
	}}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: conn, status: http.StatusSwitchingProtocols}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, recorder := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, 4, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)
	require.Nil(t, httpUpstream.LastReq)
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.writes, 1)
	require.Equal(t, "response.create", conn.writes[0]["type"])
	require.Equal(t, true, conn.writes[0]["stream"])
	require.Contains(t, recorder.Body.String(), "response.completed")
}

func TestHTTPWSSSEAccelerationHandshake426FallsBackToHTTP(t *testing.T) {
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{
		status: http.StatusUpgradeRequired,
		err:    errors.New("upgrade required"),
	}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`data: {"type":"response.completed","response":{"id":"resp_http_fallback","model":"gpt-5.6","usage":{"input_tokens":3,"output_tokens":1}}}`,
			"",
		}, "\n"))),
	}}
	svc, account, c, recorder := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.OpenAIWSMode)
	require.NotNil(t, httpUpstream.LastReq)
	require.Equal(t, 1, dialer.callCount())
	require.Contains(t, recorder.Body.String(), "resp_http_fallback")
}

func TestHTTPWSSSEAccelerationRefreshes401AndRetriesSameWSRequest(t *testing.T) {
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.completed","response":{"id":"resp_after_refresh","model":"gpt-5.6","usage":{"input_tokens":5,"output_tokens":3}}}`),
	}}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{
		{status: http.StatusUnauthorized, err: errors.New("expired token")},
		{conn: conn, status: http.StatusSwitchingProtocols},
	}}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	provider := &accelerationTokenProvider{}
	svc.openAITokenProvider = provider

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello","include":["reasoning.encrypted_content"]}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, int32(1), provider.refreshes.Load())
	require.Equal(t, 2, dialer.callCount())
	require.Len(t, conn.writes, 1, "response.create must be sent exactly once after the successful handshake")
	require.Equal(t, []any{"reasoning.encrypted_content"}, conn.writes[0]["include"], "handshake refresh must not trim the first submitted payload")
	require.Nil(t, httpUpstream.LastReq)
}

func TestHTTPWSSSEAccelerationKeepsInjectedHostedToolsOnHTTP(t *testing.T) {
	dialer := &accelerationSequenceDialer{}
	httpUpstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_tool\",\"model\":\"gpt-5.6\",\"usage\":{\"input_tokens\":3,\"output_tokens\":1}}}\n\n")),
	}}
	svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
	c.Request.Header.Set("originator", "codex_cli_rs")

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.OpenAIWSMode)
	require.Zero(t, dialer.callCount(), "a hosted tool inserted during preparation must keep the request on HTTP")
	require.NotNil(t, httpUpstream.LastReq)
}

func TestHTTPWSSessionInjectedImageToolRouting(t *testing.T) {
	for _, tc := range []struct {
		name, extra, stream string
		bridge, disconnect  bool
	}{
		{"stream", "", "true", true, false},
		{"json", "", "false", true, false},
		{"disabled", "", "true", false, false},
		{"caller_hosted", `,"tools":[{"type":"web_search"}]`, "true", true, false},
		{"close_after_metadata", "", "true", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []string{httpWSSessionFlowCompleted("resp_image", "[]")}
			if tc.disconnect {
				events = []string{`{"type":"codex.rate_limits"}`, `{"type":"codex.response.metadata"}`, "close"}
			}
			conn := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn(events)}
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
			svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = tc.bridge
			svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
			c, rec := newHTTPWSSessionFlowContext()
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			c.Request.Header.Set("originator", "codex_cli_rs")
			body := []byte(`{"model":"gpt-5.6","stream":` + tc.stream + `,"store":false,"input":[` + httpWSSessionFlowUserOne + `]` + tc.extra + `}`)
			res, err := svc.Forward(t.Context(), c, account, body)
			require.Empty(t, upstream.Requests)
			require.Equal(t, 1, dialer.callCount())
			frames := conn.payloads()
			require.Len(t, frames, 1)
			require.True(t, gjson.GetBytes(frames[0], `tools.#(type=="image_generation")`).Exists())
			frame := currentHTTPWSSession(c).firstFrame
			require.Equal(t, "injected", frame.ImageTool)
			require.Equal(t, "auto", frame.ToolChoice)
			if tc.disconnect {
				require.ErrorContains(t, err, openAIHTTPWSDeltaDisconnect)
				require.Equal(t, "prepared_unsafe", frame.Disconnect)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, res)
			require.True(t, res.OpenAIWSMode)
			require.Equal(t, tc.stream == "false", gjson.Valid(rec.Body.String()))
			require.Contains(t, rec.Body.String(), "resp_image")
		})
	}
}

func TestHTTPWSSessionToolChoiceNoneSkipsImageBridge(t *testing.T) {
	for _, tc := range []struct {
		name, tools    string
		stream, hosted bool
	}{
		{"stream", "", true, false},
		{"json_function", `,"tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{}}}]`, false, false},
		{"caller_image", `,"tools":[{"type":"image_generation"}]`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn([]string{
				`{"type":"codex.rate_limits"}`, `{"type":"codex.response.metadata"}`, "close",
			})}
			fresh := newHTTPWSSessionFlowRecoverySuccessConn("resp_recovered")
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, fresh)
			svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
			svc.cfg.Gateway.OpenAIWS.RetryBackoffInitialMS = 1
			c, rec := newHTTPWSSessionFlowContext()
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			c.Request.Header.Set("originator", "codex_cli_rs")
			body := httpWSSessionFlowRequestWithStream("["+httpWSSessionFlowUserOne+"]", `,"tool_choice":"none"`+tc.tools, tc.stream)
			res, err := svc.Forward(t.Context(), c, account, body)

			require.Empty(t, upstream.Requests)
			require.Len(t, first.payloads(), 1)
			for _, payload := range append(first.payloads(), fresh.payloads()...) {
				frame := gjson.ParseBytes(payload)
				require.Equal(t, "none", frame.Get("tool_choice").Str)
				require.NotContains(t, frame.Raw, strings.Trim(codexImageGenerationBridgeMarker, "<>"))
				require.Equal(t, tc.hosted, frame.Get(`tools.#(type=="image_generation")`).Exists())
				require.Equal(t, gjson.GetBytes(body, "tools.0.name").Str, frame.Get("tools.0.name").Str)
			}
			frame := currentHTTPWSSession(c).firstFrame
			require.Equal(t, "none", frame.ToolChoice)
			if tc.hosted {
				require.ErrorContains(t, err, openAIHTTPWSDeltaDisconnect)
				require.Equal(t, "provided", frame.ImageTool)
				require.Equal(t, "original_unsafe", frame.Disconnect)
				require.Equal(t, 1, dialer.callCount())
				return
			}
			require.NoError(t, err)
			require.Equal(t, "none", frame.ImageTool)
			require.Equal(t, "retry_ws", frame.Disconnect)
			require.NotNil(t, res)
			require.True(t, res.OpenAIWSMode)
			require.Equal(t, 2, dialer.callCount())
			require.Len(t, fresh.payloads(), 1)
			require.Equal(t, !tc.stream, gjson.Valid(rec.Body.String()))
			require.Contains(t, rec.Body.String(), "resp_recovered")
		})
	}
}

func TestHTTPWSSSEAccelerationDoesNotReplayAfterWSWriteOrReadFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		conn *accelerationFailConn
	}{
		{name: "write", conn: &accelerationFailConn{writeErr: errors.New("write failed")}},
		{name: "read", conn: &accelerationFailConn{readErr: errors.New("read failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: tc.conn, status: http.StatusSwitchingProtocols}}}
			httpUpstream := &testutil.HttpUpstreamRecorder{}
			svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)

			result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
			require.Error(t, err)
			require.Nil(t, result)
			var failover *domain.UpstreamFailoverError
			require.False(t, errors.As(err, &failover), "a request sent to WS must not be replayable on another account")
			require.Nil(t, httpUpstream.LastReq)
		})
	}
}

func TestHTTPWSSSEAccelerationDoesNotHTTPFallbackFor401403429(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			dialer := &openAIWSRejectDialer{
				statusCode: status,
				err:        errors.New("handshake rejected"),
			}
			httpUpstream := &testutil.HttpUpstreamRecorder{}
			svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
			if status == http.StatusUnauthorized {
				delete(account.Credentials, "refresh_token")
			}

			result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
			require.Error(t, err)
			require.Nil(t, result)
			require.Nil(t, httpUpstream.LastReq)
			require.Equal(t, int32(1), dialer.dialCount.Load())
		})
	}
}

func TestHTTPWSSSEAccelerationDoesNotRefreshOrReplay401Event(t *testing.T) {
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"error","error":{"code":"token_expired","type":"authentication_error","message":"token expired"}}`),
	}}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: conn, status: http.StatusSwitchingProtocols}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	provider := &accelerationTokenProvider{}
	svc.openAITokenProvider = provider

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
	require.Error(t, err)
	require.Nil(t, result)
	require.Zero(t, provider.refreshes.Load(), "an error event follows response.create and is not a safe handshake refresh")
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.writes, 1)
	require.Nil(t, httpUpstream.LastReq)
	var failover *domain.UpstreamFailoverError
	if errors.As(err, &failover) {
		require.False(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount)
	}
}

func TestHTTPWSSSEAccelerationDoesNotStripOrReplayInvalidEncryptedContent(t *testing.T) {
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"error","error":{"code":"invalid_encrypted_content","type":"invalid_request_error","message":"The encrypted content could not be verified."}}`),
	}}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: conn, status: http.StatusSwitchingProtocols}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	body := []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":[{"type":"reasoning","encrypted_content":"gAAA-fixture","summary":[{"type":"summary_text","text":"keep me"}]},{"role":"user","content":"hello"}]}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.Error(t, err)
	require.Nil(t, result)
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.writes, 1, "an encrypted-content error must not replay a modified response.create")
	forwarded := requestToJSONString(conn.writes[0])
	require.Equal(t, "gAAA-fixture", gjson.Get(forwarded, "input.0.encrypted_content").String())
	require.Equal(t, "keep me", gjson.Get(forwarded, "input.0.summary.0.text").String())
	require.Nil(t, httpUpstream.LastReq)
	var failover *domain.UpstreamFailoverError
	if errors.As(err, &failover) {
		require.False(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount)
	}
}

func TestHTTPWSSSEAccelerationFirstOutputTimeoutStopsFailoverReplay(t *testing.T) {
	conn := &openAIWSCaptureConn{
		readDelays: []time.Duration{0, 2 * time.Second},
		events: [][]byte{
			[]byte(`{"type":"response.created","response":{"id":"resp_accel_timeout","model":"gpt-5.6"}}`),
			[]byte(`{"type":"response.output_text.delta","response_id":"resp_accel_timeout","delta":"too late"}`),
		},
	}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: conn, status: http.StatusSwitchingProtocols}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	svc.cfg.Gateway.OpenAIFirstOutputTimeoutSeconds = 1
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	result, err := svc.Forward(ctx, c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
	require.Error(t, err)
	require.Nil(t, result)
	var failover *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, http.StatusGatewayTimeout, failover.StatusCode)
	require.False(t, failover.ShouldRetryNextAccount(), "a submitted response.create is not replayable after first-output timeout")
	require.False(t, failover.RetryableOnSameAccount)
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.writes, 1)
	require.Nil(t, httpUpstream.LastReq)
}

func TestHTTPWSSSEAccelerationDoesNotReplayAfterTextDeltaAndEOF(t *testing.T) {
	conn := &openAIWSCaptureConn{events: [][]byte{
		[]byte(`{"type":"response.output_text.delta","response_id":"resp_accel_partial","delta":"already delivered"}`),
	}}
	dialer := &accelerationSequenceDialer{results: []accelerationDialResult{{conn: conn, status: http.StatusSwitchingProtocols}}}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, c, recorder := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)

	_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.6","stream":true,"store":false,"input":"hello"}`))
	require.Error(t, err)
	require.Contains(t, recorder.Body.String(), "already delivered")
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.writes, 1)
	require.Nil(t, httpUpstream.LastReq)
	var failover *domain.UpstreamFailoverError
	if errors.As(err, &failover) {
		require.False(t, failover.ShouldRetryNextAccount())
		require.False(t, failover.RetryableOnSameAccount)
	}
}
