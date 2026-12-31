package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Every completed event becomes readable only after its corresponding request
// was written. This models three separate HTTP requests borrowing one socket,
// without allowing the pool's idle reader to consume future turns early.
type httpWSSessionFlowConn struct {
	mu        sync.Mutex
	writes    [][]byte
	responses [][]byte
	gates     []<-chan struct{}
	events    chan httpWSSessionFlowEvent
	closed    chan struct{}
	closeOnce sync.Once
}

type httpWSSessionFlowEvent struct {
	payload []byte
	gate    <-chan struct{}
}

func newHTTPWSSessionFlowConn(responses ...string) *httpWSSessionFlowConn {
	conn := &httpWSSessionFlowConn{events: make(chan httpWSSessionFlowEvent, len(responses)), closed: make(chan struct{})}
	for _, response := range responses {
		conn.responses = append(conn.responses, []byte(response))
	}
	return conn
}

func (c *httpWSSessionFlowConn) WriteJSON(ctx context.Context, value any) error {
	wire, err := json.Marshal(value)
	if err != nil {
		return err
	}
	c.mu.Lock()
	index := len(c.writes)
	c.writes = append(c.writes, append([]byte(nil), wire...))
	if index >= len(c.responses) {
		c.mu.Unlock()
		return fmt.Errorf("unexpected WS session turn %d", index+1)
	}
	response := append([]byte(nil), c.responses[index]...)
	var gate <-chan struct{}
	if index < len(c.gates) {
		gate = c.gates[index]
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return openaiws.ErrOpenAIWSConnClosed
	case c.events <- httpWSSessionFlowEvent{payload: response, gate: gate}:
		return nil
	}
}

func (c *httpWSSessionFlowConn) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, openaiws.ErrOpenAIWSConnClosed
	case event := <-c.events:
		if event.gate != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-c.closed:
				return nil, openaiws.ErrOpenAIWSConnClosed
			case <-event.gate:
			}
		}
		return event.payload, nil
	}
}

func (c *httpWSSessionFlowConn) Ping(context.Context) error {
	select {
	case <-c.closed:
		return openaiws.ErrOpenAIWSConnClosed
	default:
		return nil
	}
}

func (c *httpWSSessionFlowConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

func (c *httpWSSessionFlowConn) payloads() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	result := make([][]byte, len(c.writes))
	for i, payload := range c.writes {
		result[i] = append([]byte(nil), payload...)
	}
	return result
}

const (
	httpWSSessionFlowUserOne   = `{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}`
	httpWSSessionFlowUserTwo   = `{"type":"message","role":"user","content":[{"type":"input_text","text":"second"}]}`
	httpWSSessionFlowUserThree = `{"type":"message","role":"user","content":[{"type":"input_text","text":"third"}]}`
	httpWSSessionFlowAnswerOne = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"first answer"}]}`
	httpWSSessionFlowAnswerTwo = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"second answer"}]}`
)

func httpWSSessionFlowCompleted(id, output string) string {
	return fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"model":"gpt-5.6","status":"completed","output":%s,"usage":{"input_tokens":4,"output_tokens":2}}}`, id, output)
}

func httpWSSessionFlowRequest(input, extra string) []byte {
	return []byte(fmt.Sprintf(`{"model":"gpt-5.6","stream":true,"store":false,"input":%s%s}`, input, extra))
}

func newHTTPWSSessionFlowContext() (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "http-ws-session-fixture/1.0")
	c.Request.Header.Set("session_id", "http-ws-full-session-fixture")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	return c, recorder
}

func newHTTPWSSessionFlowFixture(t *testing.T, conns ...openaiws.OpenAIWSClientConn) (*OpenAIGatewayService, *domain.Account, *accelerationSequenceDialer, *testutil.HttpUpstreamRecorder) {
	t.Helper()
	dialer := &accelerationSequenceDialer{}
	for _, conn := range conns {
		dialer.results = append(dialer.results, accelerationDialResult{conn: conn, status: http.StatusSwitchingProtocols})
	}
	httpUpstream := &testutil.HttpUpstreamRecorder{}
	svc, account, _, _ := newHTTPWSSSEAccelerationFlowFixture(t, dialer, httpUpstream)
	delete(account.Extra, domain.OpenAIWSSSEAccelerationExtraKey)
	account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeFullSession
	return svc, account, dialer, httpUpstream
}

func forwardHTTPWSSessionFlowTurn(t *testing.T, svc *OpenAIGatewayService, account *domain.Account, body []byte) (*domain.OpenAIForwardResult, *gin.Context) {
	t.Helper()
	c, recorder := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Contains(t, recorder.Body.String(), "response.completed")
	return result, c
}

func TestHTTPWSMeteredFailureRetainsResult(t *testing.T) {
	for _, tc := range []struct {
		name, mode, event string
		stream            bool
	}{
		{"first_turn_error", domain.OpenAIHTTPWSSessionModeFirstTurn, `{"type":"error","error":{"code":"server_is_overloaded"},"usage":{"input_tokens":11,"output_tokens":3}}`, true},
		{"missing_final_response", domain.OpenAIHTTPWSSessionModeFullSession, `{"type":"response.completed","usage":{"input_tokens":11,"output_tokens":3}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(tc.event)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = tc.mode
			c, _ := newHTTPWSSessionFlowContext()
			body := fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"store":false,"input":"hello"}`, tc.stream)
			result, err := svc.Forward(t.Context(), c, account, []byte(body))
			require.Error(t, err)
			require.NotNil(t, result)
			require.False(t, result.SucceededForScheduling())
			require.Equal(t, 11, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
			require.Equal(t, 1, dialer.callCount())
			require.Len(t, conn.payloads(), 1)
			require.Empty(t, httpUpstream.Requests)
		})
	}
}

func TestHTTPWSToolResultOverloadKeepsReportedUsage(t *testing.T) {
	const body = `{"model":"gpt-5.6","stream":true,"store":false,"input":[{"role":"user","content":"hello"},{"type":"function_call","name":"lookup","call_id":"call_a","arguments":"{}"},{"type":"function_call_output","call_id":"call_a","output":"ok"}]}`
	conn := newHTTPWSSessionFlowConn(`{"type":"error","error":{"code":"server_is_overloaded","message":"busy"},"usage":{"prompt_tokens":11,"completion_tokens":3}}`)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	c, _ := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(t.Context(), c, account, []byte(body))
	require.Error(t, err)
	require.Len(t, conn.payloads(), 1)
	require.Empty(t, httpUpstream.Requests)
	require.Equal(t, 1, dialer.callCount())
	require.NotNil(t, result)
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
}

func TestHTTPWSPrewarmMeteredFailureStopsReplay(t *testing.T) {
	for _, event := range []string{
		`{"type":"response.completed","usage":{"input_tokens":11,"output_tokens":3}}`,
		`{"type":"error","error":{"code":"server_is_overloaded"},"usage":{"input_tokens":11,"output_tokens":3}}`,
	} {
		t.Run(gjson.Get(event, "type").String(), func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(`{"type":"response.completed","response":{"id":"resp_prewarm","usage":{"input_tokens":0,"output_tokens":0}}}`, event)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			delete(account.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
			account.Extra[domain.CodexPrewarmContinuationExtraKey] = true
			c, _ := newHTTPWSSessionFlowContext()
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
			result, err := svc.Forward(t.Context(), c, account, []byte(`{"model":"gpt-5.6","stream":false,"input":"hello"}`))
			require.Error(t, err)
			require.Len(t, conn.payloads(), 2)
			require.Equal(t, "false", gjson.GetBytes(conn.payloads()[0], "generate").Raw)
			require.Equal(t, "resp_prewarm", gjson.GetBytes(conn.payloads()[1], "previous_response_id").String())
			require.NotNil(t, result)
			require.False(t, result.SucceededForScheduling())
			require.Equal(t, 11, result.Usage.InputTokens)
			require.Equal(t, 3, result.Usage.OutputTokens)
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
		})
	}
}

func TestHTTPWSSessionQuotaObservedOnHandshakeOnly(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_quota_1", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_quota_2", "[]"),
	)
	svc, account, dialer, _ := newHTTPWSSessionFlowFixture(t, conn)
	repo := &snapshotUpdateAccountRepo{updateExtraCalls: make(chan map[string]any, 2)}
	svc.accountRepo = repo
	svc.codexSnapshotThrottle = NewAccountWriteThrottle(0)
	dialer.results[0].headers = http.Header{
		"X-Request-Id":                        {"handshake-request"},
		"X-Codex-Primary-Used-Percent":        {"30"},
		"X-Codex-Primary-Window-Minutes":      {"300"},
		"X-Codex-Primary-Reset-After-Seconds": {"120"},
		"X-Codex-Secondary-Used-Percent":      {"70"},
		"X-Codex-Secondary-Window-Minutes":    {"10080"},
	}
	for _, input := range []string{
		"[" + httpWSSessionFlowUserOne + "]",
		"[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]",
	} {
		result, _ := forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, ""))
		require.Equal(t, "handshake-request", result.ResponseHeaders.Get("X-Request-Id"))
		require.NotContains(t, result.ResponseHeaders, "X-Codex-Primary-Used-Percent")
		require.NotContains(t, result.ResponseHeaders, "X-Codex-Secondary-Used-Percent")
	}
	require.Equal(t, 1, dialer.callCount())
	select {
	case snapshot := <-repo.updateExtraCalls:
		require.Equal(t, 30.0, snapshot["codex_5h_used_percent"])
		require.Equal(t, 70.0, snapshot["codex_7d_used_percent"])
		require.Equal(t, 120, snapshot["codex_5h_reset_after_seconds"])
	case <-time.After(2 * time.Second):
		t.Fatal("missing quota observation at handshake")
	}
	require.Empty(t, repo.updateExtraCalls)
}

func TestHTTPWSSessionFlowThreeHTTPTurnsReuseWSWithDelta(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_full_1", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_full_2", "["+httpWSSessionFlowAnswerTwo+"]"),
		httpWSSessionFlowCompleted("resp_full_3", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	firstInput := "[" + httpWSSessionFlowUserOne + "]"
	secondInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	thirdInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "," + httpWSSessionFlowAnswerTwo + "," + httpWSSessionFlowUserThree + "]"
	for _, input := range []string{firstInput, secondInput, thirdInput} {
		forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, ""))
	}

	require.Equal(t, 1, dialer.callCount(), "all HTTP turns must use the same upstream socket")
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 3)
	require.False(t, gjson.GetBytes(payloads[0], "previous_response_id").Exists())
	for index, previous := range []string{"resp_full_1", "resp_full_2"} {
		payload := payloads[index+1]
		require.Equal(t, previous, gjson.GetBytes(payload, "previous_response_id").String())
		require.Len(t, gjson.GetBytes(payload, "input").Array(), 1)
	}
	require.JSONEq(t, httpWSSessionFlowUserTwo, gjson.GetBytes(payloads[1], "input.0").Raw)
	require.JSONEq(t, httpWSSessionFlowUserThree, gjson.GetBytes(payloads[2], "input.0").Raw)
}

func TestHTTPWSSessionFlowToolOutputContinuesOnSameWS(t *testing.T) {
	for _, test := range []struct {
		name string
		call string
	}{
		{name: "with_native_item_id", call: `{"type":"function_call","id":"fc_item_full_1","status":"completed","call_id":"call_full_1","name":"lookup","arguments":"{}"}`},
		{name: "without_item_id", call: `{"type":"function_call","call_id":"call_full_1","name":"lookup","arguments":"{}"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			output := `{"type":"function_call_output","call_id":"call_full_1","output":"tool result"}`
			tools := `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
			conn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_tool_full_1", "["+test.call+"]"),
				httpWSSessionFlowCompleted("resp_tool_full_2", "["+httpWSSessionFlowAnswerTwo+"]"),
			)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tools))
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+","+test.call+","+output+"]", tools))

			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
			payloads := conn.payloads()
			require.Len(t, payloads, 2)
			require.Equal(t, "resp_tool_full_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
			require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
			require.JSONEq(t, output, gjson.GetBytes(payloads[1], "input.0").Raw)
		})
	}
}

func TestHTTPWSSessionFlowExplicitPreviousPreservesDelta(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_explicit_full_1", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_explicit_full_2", "["+httpWSSessionFlowAnswerTwo+"]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_explicit_full_1"`))

	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 2)
	require.Equal(t, "resp_explicit_full_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.JSONEq(t, "["+httpWSSessionFlowUserTwo+"]", gjson.GetBytes(payloads[1], "input").Raw)
}

func TestHTTPWSSessionFlowLostSocketReplaysFullHistoryOnNewWS(t *testing.T) {
	firstConn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_lost_full_1", "["+httpWSSessionFlowAnswerOne+"]"))
	secondConn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_lost_full_2", "[]"))
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, secondConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	connID, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_lost_full_1")
	require.True(t, ok)
	svc.openaiWSPool.EvictConn(account.ID, connID)
	fullInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(fullInput, ""))

	require.Equal(t, 2, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := secondConn.payloads()
	require.Len(t, payloads, 1)
	require.False(t, gjson.GetBytes(payloads[0], "previous_response_id").Exists(), "a new socket has no usable response checkpoint")
	require.JSONEq(t, fullInput, gjson.GetBytes(payloads[0], "input").Raw)
}

func TestHTTPWSSessionFlowDoesNotReplayAmbiguousWriteOrReadFailure(t *testing.T) {
	for _, test := range []struct {
		name string
		conn *accelerationFailConn
	}{
		{name: "write", conn: &accelerationFailConn{writeErr: errors.New("session write failed")}},
		{name: "read", conn: &accelerationFailConn{readErr: errors.New("session read failed")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, test.conn)
			c, _ := newHTTPWSSessionFlowContext()
			_, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			require.Error(t, err)
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests, "response.create may already have reached the upstream")
			var failover *domain.UpstreamFailoverError
			if errors.As(err, &failover) {
				require.False(t, failover.ShouldRetryNextAccount())
				require.False(t, failover.RetryableOnSameAccount)
			}
		})
	}
}

func TestHTTPWSSessionFlowExplicitPreviousWithoutSessionHeader(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_no_header_1", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_no_header_2", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	for index, extra := range []string{"", `,"previous_response_id":"resp_no_header_1"`} {
		c, _ := newHTTPWSSessionFlowContext()
		c.Request.Header.Del("session_id")
		c.Set("api_key", &domain.APIKey{ID: 41})
		input := httpWSSessionFlowUserOne
		if index == 1 {
			input = httpWSSessionFlowUserTwo
		}
		result, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+input+"]", extra))
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.OpenAIWSMode)
	}
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 2)
	require.Equal(t, "resp_no_header_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
}

func TestHTTPWSSessionFlowCrossAPIKeyCannotContinueOrDestroyOwnerSession(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_owner_full_1", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_owner_full_2", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	dialer.results[0].headers = http.Header{http.CanonicalHeaderKey(openaiws.OpenAIWSTurnStateHeader): []string{"fixture-owner-turn-state"}}
	ownerCtx, ownerRecorder := newHTTPWSSessionFlowContext()
	ownerCtx.Set("api_key", &domain.APIKey{ID: 51})
	result, err := svc.Forward(context.Background(), ownerCtx, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "fixture-owner-turn-state", ownerRecorder.Header().Get(openaiws.OpenAIWSTurnStateHeader))

	foreignCtx, foreignRecorder := newHTTPWSSessionFlowContext()
	foreignCtx.Set("api_key", &domain.APIKey{ID: 52})
	_, err = svc.Forward(context.Background(), foreignCtx, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_owner_full_1"`))
	require.Error(t, err)
	require.Empty(t, foreignRecorder.Header().Get(openaiws.OpenAIWSTurnStateHeader), "a rejected foreign API key must not receive the owner's opaque turn-state handshake header")
	require.Len(t, conn.payloads(), 1, "the other API key must not dispatch on the owner's response chain")
	require.Empty(t, httpUpstream.Requests)

	nextOwnerCtx, _ := newHTTPWSSessionFlowContext()
	nextOwnerCtx.Set("api_key", &domain.APIKey{ID: 51})
	result, err = svc.Forward(context.Background(), nextOwnerCtx, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_owner_full_1"`))
	require.NoError(t, err, "a rejected foreign request must not evict the owner's clean socket or checkpoint")
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.payloads(), 2)
}

func TestHTTPWSSessionFlowLostExplicitPreviousDoesNotDispatch(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_lost_explicit_1", "["+httpWSSessionFlowAnswerOne+"]"))
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	connID, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_lost_explicit_1")
	require.True(t, ok)
	svc.openaiWSPool.EvictConn(account.ID, connID)

	c, _ := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_lost_explicit_1"`))
	require.Error(t, err)
	require.Equal(t, 1, dialer.callCount(), "an incremental-only continuation must not dial a fresh socket")
	require.Len(t, conn.payloads(), 1)
	require.Empty(t, httpUpstream.Requests, "the missing WS anchor must not be replayed through HTTP")
}

func TestHTTPWSSessionFlowExplicitModeControlsLegacySwitch(t *testing.T) {
	for _, test := range []struct {
		name    string
		mode    string
		legacy  bool
		prewarm bool
		wsOff   bool
		wantWS  bool
	}{
		{name: "first_turn_without_legacy", mode: domain.OpenAIHTTPWSSessionModeFirstTurn, wantWS: true},
		{name: "first_turn_with_prewarm", mode: domain.OpenAIHTTPWSSessionModeFirstTurn, prewarm: true, wantWS: true},
		{name: "first_turn_respects_off_despite_prewarm", mode: domain.OpenAIHTTPWSSessionModeFirstTurn, prewarm: true, wsOff: true},
		{name: "legacy_acceleration_also_respects_off", legacy: true, prewarm: true, wsOff: true},
		{name: "full_session_independent_of_off", mode: domain.OpenAIHTTPWSSessionModeFullSession, wsOff: true, wantWS: true},
		{name: "new_context_pool_with_prewarm_keeps_http", mode: domain.OpenAIHTTPWSSessionModeOff, prewarm: true},
		{name: "explicit_off_overrides_legacy", mode: domain.OpenAIHTTPWSSessionModeOff, legacy: true},
		{name: "explicit_off_overrides_legacy_and_prewarm", mode: domain.OpenAIHTTPWSSessionModeOff, legacy: true, prewarm: true},
		{name: "legacy_prewarm_without_new_mode", prewarm: true, wsOff: true, wantWS: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			responses := []string{httpWSSessionFlowCompleted("resp_mode_ws", "[]")}
			if test.prewarm {
				responses = append([]string{httpWSSessionFlowCompleted("resp_mode_warmup", "[]")}, responses...)
			}
			conn := newHTTPWSSessionFlowConn(responses...)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			if test.wsOff {
				account.Extra["openai_oauth_responses_websockets_v2_mode"] = domain.OpenAIWSIngressModeOff
				account.Extra["openai_oauth_responses_websockets_v2_enabled"] = false
			}
			if test.mode == "" {
				delete(account.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
			} else {
				account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = test.mode
			}
			account.Extra[domain.OpenAIWSSSEAccelerationExtraKey] = test.legacy
			account.Extra[domain.CodexPrewarmContinuationExtraKey] = test.prewarm
			httpUpstream.Resp = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_mode_http", "[]") + "\n\n")),
			}
			c, _ := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, test.wantWS, result.OpenAIWSMode)
			if test.wantWS {
				require.Equal(t, 1, dialer.callCount())
				require.Empty(t, httpUpstream.Requests)
				if test.prewarm {
					payloads := conn.payloads()
					require.Len(t, payloads, 2)
					require.Equal(t, gjson.False, gjson.GetBytes(payloads[0], "generate").Type)
					require.Equal(t, "resp_mode_warmup", gjson.GetBytes(payloads[1], "previous_response_id").String())
				}
			} else {
				require.Zero(t, dialer.callCount())
				require.Len(t, httpUpstream.Requests, 1)
			}
		})
	}
}

func TestHTTPWSSessionFlowPrewarmFlagKeepsRealHistoryAndCheckpoint(t *testing.T) {
	for _, prewarm := range []bool{false, true} {
		t.Run(fmt.Sprint(prewarm), func(t *testing.T) {
			reasoning := `{"type":"reasoning","id":"rs_real_1","encrypted_content":"opaque-encrypted-reasoning","summary":[]}`
			answerOne := `{"type":"message","id":"msg_real_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":"first answer","annotations":[],"logprobs":[]}]}`
			answerTwo := `{"type":"message","id":"msg_real_2","status":"completed","role":"assistant","content":[{"type":"output_text","text":"second answer","annotations":[],"logprobs":[]}]}`
			responses := []string{
				httpWSSessionFlowCompleted("resp_prewarm_full_1", "["+reasoning+","+answerOne+"]"),
				httpWSSessionFlowCompleted("resp_prewarm_full_2", "["+answerTwo+"]"),
				httpWSSessionFlowCompleted("resp_prewarm_full_3", "[]"),
			}
			if prewarm {
				responses = append([]string{httpWSSessionFlowCompleted("resp_warm", "[]")}, responses...)
			}
			conn := newHTTPWSSessionFlowConn(responses...)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Extra[domain.CodexPrewarmContinuationExtraKey] = prewarm
			for _, input := range []string{
				"[" + httpWSSessionFlowUserOne + "]",
				"[" + httpWSSessionFlowUserOne + "," + reasoning + "," + answerOne + "," + httpWSSessionFlowUserTwo + "]",
				"[" + httpWSSessionFlowUserOne + "," + reasoning + "," + answerOne + "," + httpWSSessionFlowUserTwo + "," + answerTwo + "," + httpWSSessionFlowUserThree + "]",
			} {
				forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, ""))
			}
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
			payloads := conn.payloads()
			if prewarm {
				require.Len(t, payloads, 4)
				require.Equal(t, gjson.False, gjson.GetBytes(payloads[0], "generate").Type)
				require.JSONEq(t, "[]", gjson.GetBytes(payloads[0], "input").Raw)
				require.Equal(t, "resp_warm", gjson.GetBytes(payloads[1], "previous_response_id").String())
				payloads = payloads[1:]
			}
			require.Len(t, payloads, 3)
			for _, payload := range payloads {
				require.NotEqual(t, gjson.False, gjson.GetBytes(payload, "generate").Type)
			}
			for index, previous := range []string{"resp_prewarm_full_1", "resp_prewarm_full_2"} {
				require.Equal(t, previous, gjson.GetBytes(payloads[index+1], "previous_response_id").String())
				require.Len(t, gjson.GetBytes(payloads[index+1], "input").Array(), 1, "real response metadata and encrypted reasoning must not break an exact history prefix")
			}
		})
	}
}

func TestHTTPWSSessionFlowExplicitPreviousNeverSilentlyFallsBackToHTTP(t *testing.T) {
	for _, reason := range []string{"fallback_cooling", "global_ws_disabled"} {
		t.Run(reason, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_transport_full_1", "["+httpWSSessionFlowAnswerOne+"]"))
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			httpUpstream.Resp = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_wrong_transport", "[]") + "\n\n")),
			}
			if reason == "fallback_cooling" {
				svc.cfg.Gateway.OpenAIWS.FallbackCooldownSeconds = 60
				svc.markOpenAIWSFallbackCooling(account.ID, "fixture")
				require.True(t, svc.isOpenAIWSFallbackCooling(account.ID))
			} else {
				svc.cfg.Gateway.OpenAIWS.Enabled = false
			}
			c, _ := newHTTPWSSessionFlowContext()
			_, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_transport_full_1"`))
			require.Error(t, err)
			require.Empty(t, httpUpstream.Requests, "an upstream WS response anchor cannot be silently stripped by the HTTP request preparer")
			require.Equal(t, 1, dialer.callCount())
			require.Len(t, conn.payloads(), 1)
		})
	}
}

func TestHTTPWSSessionFlowConcurrentBranchesRecheckCheckpointUnderLease(t *testing.T) {
	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	defer release()
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_branch_root", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_branch_first", "["+httpWSSessionFlowAnswerTwo+"]"),
		httpWSSessionFlowCompleted("resp_branch_second", "[]"),
	)
	conn.gates = []<-chan struct{}{nil, gate, nil}
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	svc.cfg.Gateway.OpenAIWS.QueueLimitPerConn = 4
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	type outcome struct {
		result *domain.OpenAIForwardResult
		err    error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for _, tail := range []string{httpWSSessionFlowUserTwo, httpWSSessionFlowUserThree} {
		input := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + tail + "]"
		go func() {
			<-start
			c, _ := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest(input, ""))
			results <- outcome{result: result, err: err}
		}()
	}
	close(start)
	require.Eventually(t, func() bool {
		return svc.openaiWSPool.SnapshotMetrics().AcquireQueueWaitTotal > 0
	}, time.Second, time.Millisecond, "the second HTTP branch must wait for the socket's exclusive lease")
	release()
	for range 2 {
		select {
		case result := <-results:
			require.NoError(t, result.err)
			require.NotNil(t, result.result)
			require.True(t, result.result.OpenAIWSMode)
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent HTTP branch did not finish")
		}
	}
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 3)
	require.Equal(t, "resp_branch_root", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
	require.False(t, gjson.GetBytes(payloads[2], "previous_response_id").Exists(), "the later sibling must not reuse the root's stale delta anchor")
	require.Len(t, gjson.GetBytes(payloads[2], "input").Array(), 3, "the later sibling must replay its full independent history over WS")
}

func TestHTTPWSSessionFlowNonStreamingHTTPUsesWSAndReturnsJSON(t *testing.T) {
	for _, streamField := range []string{`,"stream":false`, ""} {
		name := "omitted_stream"
		if streamField != "" {
			name = "stream_false"
		}
		t.Run(name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_json_full_1", "["+httpWSSessionFlowAnswerOne+"]"),
				httpWSSessionFlowCompleted("resp_json_full_2", "["+httpWSSessionFlowAnswerTwo+"]"),
			)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			for index, input := range []string{
				"[" + httpWSSessionFlowUserOne + "]",
				"[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]",
			} {
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.6","store":false,"input":%s%s}`, input, streamField))
				c, recorder := newHTTPWSSessionFlowContext()
				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.True(t, result.OpenAIWSMode)
				require.False(t, result.Stream)
				require.Equal(t, http.StatusOK, recorder.Code)
				require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
				require.True(t, gjson.ValidBytes(recorder.Body.Bytes()))
				require.Equal(t, fmt.Sprintf("resp_json_full_%d", index+1), gjson.GetBytes(recorder.Body.Bytes(), "id").String())
				require.Len(t, gjson.GetBytes(recorder.Body.Bytes(), "output").Array(), 1)
				require.Equal(t, int64(4), gjson.GetBytes(recorder.Body.Bytes(), "usage.input_tokens").Int())
			}
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
			payloads := conn.payloads()
			require.Len(t, payloads, 2)
			require.Equal(t, "resp_json_full_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
			require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
			require.JSONEq(t, httpWSSessionFlowUserTwo, gjson.GetBytes(payloads[1], "input.0").Raw)
		})
	}
}

func TestHTTPWSSessionFlowFirstTurnNonStreamingKeepsHTTP(t *testing.T) {
	for _, streamField := range []string{`,"stream":false`, ""} {
		t.Run(fmt.Sprintf("field_%q", streamField), func(t *testing.T) {
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t)
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeFirstTurn
			httpUpstream.Resp = &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_first_turn_http", "[]") + "\n\n")),
			}
			c, recorder := newHTTPWSSessionFlowContext()
			body := []byte(fmt.Sprintf(`{"model":"gpt-5.6","store":false,"input":[%s]%s}`, httpWSSessionFlowUserOne, streamField))
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.False(t, result.OpenAIWSMode)
			require.False(t, result.Stream)
			require.Zero(t, dialer.callCount())
			require.Len(t, httpUpstream.Requests, 1)
			require.Equal(t, "resp_first_turn_http", gjson.GetBytes(recorder.Body.Bytes(), "id").String())
		})
	}
}

func TestHTTPWSSessionFlowResponseDoneCompatibilityKeepsCheckpoint(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream_%t", stream), func(t *testing.T) {
			done := func(id, output string) string {
				return fmt.Sprintf(`{"type":"response.done","response":{"id":%q,"model":"gpt-5.6","status":"done","output":%s,"usage":{"input_tokens":4,"output_tokens":2}}}`, id, output)
			}
			conn := newHTTPWSSessionFlowConn(
				done("resp_done_full_1", "["+httpWSSessionFlowAnswerOne+"]"),
				done("resp_done_full_2", "["+httpWSSessionFlowAnswerTwo+"]"),
			)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			for _, input := range []string{
				"[" + httpWSSessionFlowUserOne + "]",
				"[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]",
			} {
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"store":false,"input":%s}`, stream, input))
				c, recorder := newHTTPWSSessionFlowContext()
				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.True(t, result.OpenAIWSMode)
				require.Equal(t, "response.done", result.UpstreamTerminalEvent)
				require.Equal(t, 4, result.Usage.InputTokens)
				if stream {
					require.Contains(t, recorder.Body.String(), "response.done")
				} else {
					require.True(t, gjson.ValidBytes(recorder.Body.Bytes()))
					require.Equal(t, "done", gjson.GetBytes(recorder.Body.Bytes(), "status").String())
				}
			}
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
			payloads := conn.payloads()
			require.Len(t, payloads, 2)
			require.Equal(t, "resp_done_full_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
			require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
		})
	}
}

func TestHTTPWSSessionFlowUnavailableExplicitAnchorReturnsJSON400(t *testing.T) {
	for _, reason := range []string{"unknown", "lost_socket", "foreign_scope"} {
		t.Run(reason, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_error_full_1", "["+httpWSSessionFlowAnswerOne+"]"))
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			if reason != "unknown" {
				ownerCtx, _ := newHTTPWSSessionFlowContext()
				ownerCtx.Set("api_key", &domain.APIKey{ID: 71})
				_, err := svc.Forward(context.Background(), ownerCtx, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
				require.NoError(t, err)
				if reason == "lost_socket" {
					connID, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_error_full_1")
					require.True(t, ok)
					svc.openaiWSPool.EvictConn(account.ID, connID)
				}
			}
			c, recorder := newHTTPWSSessionFlowContext()
			c.Set("api_key", &domain.APIKey{ID: 71})
			if reason == "foreign_scope" {
				c.Set("api_key", &domain.APIKey{ID: 72})
			}
			_, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_error_full_1"`))
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.NotEmpty(t, recorder.Body.Bytes())
			require.True(t, gjson.ValidBytes(recorder.Body.Bytes()))
			require.Equal(t, "invalid_request_error", gjson.GetBytes(recorder.Body.Bytes(), "error.type").String())
			require.NotEmpty(t, gjson.GetBytes(recorder.Body.Bytes(), "error.message").String())
			require.Empty(t, httpUpstream.Requests)
			if reason == "unknown" {
				require.Zero(t, dialer.callCount())
			} else {
				require.Equal(t, 1, dialer.callCount())
				require.Len(t, conn.payloads(), 1)
			}
		})
	}
}

func TestHTTPWSSessionFlowTurningModeOffPreservesKnownAnchorBoundary(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_mode_off_parent", "["+httpWSSessionFlowAnswerOne+"]"))
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = domain.OpenAIHTTPWSSessionModeOff

	incrementalCtx, incrementalRecorder := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(context.Background(), incrementalCtx, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_mode_off_parent"`))
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, incrementalRecorder.Code)
	require.Equal(t, "invalid_request_error", gjson.GetBytes(incrementalRecorder.Body.Bytes(), "error.type").String())
	require.Empty(t, httpUpstream.Requests, "disabling the feature cannot silently drop an already-issued WS continuation anchor")
	require.Equal(t, 1, dialer.callCount())

	httpUpstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_mode_off_http", "[]") + "\n\n")),
	}
	fullInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	fullCtx, fullRecorder := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(context.Background(), fullCtx, account, httpWSSessionFlowRequest(fullInput, ""))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.OpenAIWSMode)
	require.Contains(t, fullRecorder.Body.String(), "resp_mode_off_http")
	require.Len(t, httpUpstream.Requests, 1, "a complete independent request can use HTTP after the feature is disabled")
	require.Equal(t, 1, dialer.callCount())
}

func TestHTTPWSSessionFlowAnonymousTurnsDoNotInferParentFromHistory(t *testing.T) {
	conns := []*httpWSSessionFlowConn{
		newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_content_full_1", "["+httpWSSessionFlowAnswerOne+"]")),
		newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_content_full_2", "["+httpWSSessionFlowAnswerTwo+"]")),
		newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_content_full_3", "[]")),
	}
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conns[0], conns[1], conns[2])
	for i, input := range []string{
		"[" + httpWSSessionFlowUserOne + "]",
		"[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]",
		"[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "," + httpWSSessionFlowAnswerTwo + "," + httpWSSessionFlowUserThree + "]",
	} {
		c, _ := newHTTPWSSessionFlowContext()
		c.Request.Header.Del("session_id")
		c.Set("api_key", &domain.APIKey{ID: 91})
		result, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest(input, `,"prompt_cache_key":"shared"`))
		require.NoError(t, err)
		require.NotNil(t, result)
		require.True(t, result.OpenAIWSMode)
		frames := conns[i].payloads()
		require.Len(t, frames, 1)
		require.Empty(t, gjson.GetBytes(frames[0], "previous_response_id").String())
		require.Len(t, gjson.GetBytes(frames[0], "input").Array(), 2*i+1)
	}
	require.Equal(t, len(conns), dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
}

func TestHTTPWSSessionFlowHostedToolOutputKeepsExplicitAnchor(t *testing.T) {
	hostedOutput := `{"type":"web_search_call","id":"ws_hosted_1","status":"completed","action":{"type":"search","query":"fixture"}}`
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_hosted_parent", "["+hostedOutput+","+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_hosted_next", "["+httpWSSessionFlowAnswerTwo+"]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	tools := `,"tools":[{"type":"web_search"}]`
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tools))
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", tools+`,"previous_response_id":"resp_hosted_parent"`))

	require.Equal(t, 1, dialer.callCount(), "unsupported delta-baseline items must not lose the socket's successful response anchor")
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 2)
	require.Equal(t, "resp_hosted_parent", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
	require.JSONEq(t, httpWSSessionFlowUserTwo, gjson.GetBytes(payloads[1], "input.0").Raw)
}

func TestHTTPWSSessionFlowExplicitAnchorSurvivesRequestShapeChange(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_shape_parent", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_shape_changed", "["+httpWSSessionFlowAnswerTwo+"]"),
		httpWSSessionFlowCompleted("resp_shape_next", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	initialShape := `,"instructions":"initial instructions","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	changedShape := `,"instructions":"updated instructions","tools":[{"type":"function","name":"lookup_other","parameters":{"type":"object","properties":{"value":{"type":"string"}}}}]`
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", initialShape))
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", changedShape+`,"previous_response_id":"resp_shape_parent"`))
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserThree+"]", changedShape+`,"previous_response_id":"resp_shape_changed"`))

	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 3)
	for index, previous := range []string{"resp_shape_parent", "resp_shape_changed"} {
		require.Equal(t, previous, gjson.GetBytes(payloads[index+1], "previous_response_id").String())
		require.Len(t, gjson.GetBytes(payloads[index+1], "input").Array(), 1)
		require.Contains(t, gjson.GetBytes(payloads[index+1], "instructions").String(), "updated instructions")
		require.Equal(t, "lookup_other", gjson.GetBytes(payloads[index+1], "tools.0.name").String())
	}
}

func TestHTTPWSHandshakeCooldown(t *testing.T) {
	for _, tc := range []struct {
		mode            string
		status, seconds int
		wantDials       int
	}{
		{domain.OpenAIHTTPWSSessionModeFirstTurn, 503, 30, 1},
		{domain.OpenAIHTTPWSSessionModeFullSession, 426, 30, 1},
		{domain.OpenAIHTTPWSSessionModeFullSession, 426, 0, 2},
	} {
		t.Run(fmt.Sprintf("%s/%ds", tc.mode, tc.seconds), func(t *testing.T) {
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t)
			account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey] = tc.mode
			svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = tc.mode == domain.OpenAIHTTPWSSessionModeFullSession
			svc.cfg.Gateway.OpenAIWS.FallbackCooldownSeconds = tc.seconds
			dialer.results = []accelerationDialResult{{status: tc.status, err: errors.New("handshake rejected")}}
			for i, key := range []int64{8, 8, 9} {
				c, _ := newHTTPWSSessionFlowContext()
				c.Request.Header.Del("session_id")
				c.Set("api_key", &domain.APIKey{ID: key})
				upstream.Resp = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_http", "[]") + "\n\n"))}
				res, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
				require.NoError(t, err)
				require.False(t, res.OpenAIWSMode)
				if i == 1 {
					require.Equal(t, tc.wantDials, dialer.callCount())
				}
			}
			require.Equal(t, tc.wantDials+1, dialer.callCount())
			require.Len(t, upstream.Requests, 3)
		})
	}
}
