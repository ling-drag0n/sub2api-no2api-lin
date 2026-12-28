package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Scripted connections let a turn emit a visible semantic event before its
// terminal failure. That boundary must disable replay because the client may
// already have consumed part of the response.
type httpWSSessionRecoveryScriptedConn struct {
	mu     sync.Mutex
	writes [][]byte
	turns  [][]string
	events chan []byte
	closed chan struct{}
	once   sync.Once
}

func newHTTPWSSessionRecoveryScriptedConn(turns ...[]string) *httpWSSessionRecoveryScriptedConn {
	count := 1
	for _, turn := range turns {
		count += len(turn)
	}
	return &httpWSSessionRecoveryScriptedConn{
		turns:  turns,
		events: make(chan []byte, count),
		closed: make(chan struct{}),
	}
}

func (c *httpWSSessionRecoveryScriptedConn) WriteJSON(ctx context.Context, value any) error {
	wire, err := json.Marshal(value)
	if err != nil {
		return err
	}
	c.mu.Lock()
	index := len(c.writes)
	c.writes = append(c.writes, append([]byte(nil), wire...))
	var turn []string
	if index < len(c.turns) {
		turn = c.turns[index]
	}
	c.mu.Unlock()
	for _, event := range turn {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.closed:
			return openaiws.ErrOpenAIWSConnClosed
		case c.events <- []byte(event):
		}
	}
	return nil
}

func (c *httpWSSessionRecoveryScriptedConn) ReadMessage(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, openaiws.ErrOpenAIWSConnClosed
	case event := <-c.events:
		return event, nil
	}
}

func (c *httpWSSessionRecoveryScriptedConn) Ping(context.Context) error {
	select {
	case <-c.closed:
		return openaiws.ErrOpenAIWSConnClosed
	default:
		return nil
	}
}

func (c *httpWSSessionRecoveryScriptedConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *httpWSSessionRecoveryScriptedConn) payloads() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([][]byte, len(c.writes))
	for i, payload := range c.writes {
		out[i] = append([]byte(nil), payload...)
	}
	return out
}

func TestHTTPWSSessionConfirmedParentMissReplaysCompleteHistoryOnce(t *testing.T) {
	for _, failure := range []struct {
		name  string
		event string
	}{
		{
			name:  "error_event",
			event: `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"previous response not found"}}`,
		},
		{
			name:  "failed_event",
			event: `{"type":"response.failed","response":{"id":"resp_rejected","status":"failed","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"previous response not found"},"usage":{"input_tokens":0,"output_tokens":0}}}`,
		},
	} {
		t.Run(failure.name, func(t *testing.T) {
			firstConn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_recovery_root", "["+httpWSSessionFlowAnswerOne+"]"),
				failure.event,
			)
			recoveryConn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_recovery_full", "[]"),
			)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
			forwardHTTPWSSessionFlowTurn(t, svc, account,
				httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

			fullInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
			c, recorder := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(context.Background(), c, account,
				httpWSSessionFlowRequest(fullInput, ""))
			require.NoError(t, err,
				"a confirmed pre-execution parent miss is recoverable with complete history")
			require.NotNil(t, result)
			require.True(t, result.OpenAIWSMode)
			require.Equal(t, 2, dialer.callCount(), "recovery must use one fresh WS attempt")
			require.Empty(t, httpUpstream.Requests, "recovery remains on WS")
			require.Contains(t, recorder.Body.String(), "resp_recovery_full")

			firstPayloads := firstConn.payloads()
			require.Len(t, firstPayloads, 2, "the first socket receives the initial turn and one rejected delta")
			require.Equal(t, "resp_recovery_root", gjson.GetBytes(firstPayloads[1], "previous_response_id").String())
			require.Len(t, gjson.GetBytes(firstPayloads[1], "input").Array(), 1)

			recoveryPayloads := recoveryConn.payloads()
			require.Len(t, recoveryPayloads, 1)
			require.False(t, gjson.GetBytes(recoveryPayloads[0], "previous_response_id").Exists(),
				"fresh recovery must not reuse the rejected parent")
			require.JSONEq(t, fullInput, gjson.GetBytes(recoveryPayloads[0], "input").Raw)
			require.Equal(t, 4, result.Usage.InputTokens,
				"only the successful recovery turn contributes its usage")
			require.Contains(t, recorder.Body.String(), "resp_recovery_full")
		})
	}
}

func TestHTTPWSSessionFallbackKeepsExistingTransportPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, failure string
		distillation  bool
	}{
		{"ordinary_handshake", "handshake", false},
		{"distillation_handshake", "handshake", true},
		{"distillation_frame_size", "size", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_policy_unused", "[]"))
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
			if tc.failure == "handshake" {
				dialer.results[0] = accelerationDialResult{status: http.StatusServiceUnavailable, err: errors.New("fixture handshake unavailable")}
			} else {
				header := http.Header{}
				header.Set(openaiws.OpenAIWSMaxMessageBytesHeader, strconv.Itoa(1024))
				dialer.results[0].headers = header
				t.Cleanup(func() { openaiws.RecordOpenAIWSUpstreamMessageLimit(account.ID, nil) })
			}
			httpUpstream.Resp = &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_policy_http", "[]") + "\n\n"))}
			c, _ := newHTTPWSSessionFlowContext()
			if tc.distillation {
				group := &domain.Group{ID: 7, Platform: domain.PlatformOpenAI, IsDistillationGroup: true}
				c.Set("api_key", &domain.APIKey{ID: 9, GroupID: &group.ID, Group: group})
			}
			result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			if tc.distillation {
				require.Error(t, err)
				require.Empty(t, httpUpstream.Requests, "full-session must retain the existing transport restriction")
				require.Empty(t, conn.payloads())
			} else {
				require.NoError(t, err)
				require.NotNil(t, result)
				require.False(t, result.OpenAIWSMode)
				require.Len(t, httpUpstream.Requests, 1)
			}
		})
	}
}

func TestHTTPWSSessionParentMissWithOnlyDeltaDoesNotReplay(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_delta_root", "["+httpWSSessionFlowAnswerOne+"]"),
		`{"type":"response.failed","response":{"id":"resp_delta_rejected","status":"failed","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"previous response not found"}}}`,
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

	c, recorder := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserTwo+"]", `,"previous_response_id":"resp_delta_root"`))
	// The upstream failure is returned to the client; the important boundary is
	// that an explicit delta-only request is never replayed as a guessed full turn.
	_ = err
	require.Equal(t, 1, dialer.callCount(), "delta-only input cannot be safely rebuilt on a new socket")
	require.Empty(t, httpUpstream.Requests)
	require.Contains(t, recorder.Body.String(), "previous response not found")
}

func TestHTTPWSSessionParentMissRecoveryIsSingleShot(t *testing.T) {
	firstConn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_single_root", "["+httpWSSessionFlowAnswerOne+"]"),
		`{"type":"response.failed","response":{"id":"resp_single_rejected","status":"failed","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"previous response not found"}}}`,
	)
	secondConn := newHTTPWSSessionFlowConn(
		`{"type":"response.failed","response":{"id":"resp_single_rejected_again","status":"failed","error":{"type":"invalid_request_error","code":"previous_response_not_found","message":"previous response not found"}}}`,
	)
	thirdConn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_should_not_exist", "[]"))
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, secondConn, thirdConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

	fullInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	c, _ := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest(fullInput, ""))
	_ = err
	require.Equal(t, 2, dialer.callCount(), "the recovery budget is one fresh WS attempt")
	require.Empty(t, httpUpstream.Requests)
	require.Len(t, secondConn.payloads(), 1)
	require.False(t, gjson.GetBytes(secondConn.payloads()[0], "previous_response_id").Exists())
	require.Empty(t, thirdConn.payloads(), "a second parent miss must not trigger an unbounded replay loop")
}

func TestHTTPWSSessionParentMissAfterPartialOutputDoesNotReplay(t *testing.T) {
	for _, test := range []struct {
		name   string
		stream bool
	}{
		{name: "stream", stream: true},
		{name: "non_stream", stream: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			firstConn := newHTTPWSSessionRecoveryScriptedConn(
				[]string{httpWSSessionFlowCompleted("resp_partial_root", "["+httpWSSessionFlowAnswerOne+"]")},
				[]string{
					`{"type":"response.output_text.delta","response_id":"resp_partial_rejected","delta":"already visible"}`,
					`{"type":"response.failed","response":{"id":"resp_partial_rejected","status":"failed","error":{"code":"previous_response_not_found","message":"previous response not found"},"usage":{"input_tokens":9,"output_tokens":2}}}`,
				},
			)
			recoveryConn := newHTTPWSSessionFlowRecoverySuccessConn("resp_should_not_replay")
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
			firstCtx, _ := newHTTPWSSessionFlowContext()
			firstResult, firstErr := svc.Forward(context.Background(), firstCtx, account,
				httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			require.NoError(t, firstErr)
			require.NotNil(t, firstResult)
			require.True(t, firstResult.OpenAIWSMode)

			fullInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
			c, recorder := newHTTPWSSessionFlowContext()
			_, err := svc.Forward(context.Background(), c, account,
				httpWSSessionFlowRequestWithStream(fullInput, "", test.stream))
			_ = err
			require.Equal(t, 1, dialer.callCount(), "semantic output makes the request non-replayable even before non-stream JSON is committed")
			require.Empty(t, recoveryConn.payloads())
			require.Empty(t, httpUpstream.Requests)
			if test.stream {
				require.Contains(t, recorder.Body.String(), "already visible")
			}
		})
	}
}

func TestHTTPWSSessionMissingToolResponseFailedReplaysCompleteToolHistory(t *testing.T) {
	call := `{"type":"function_call","id":"fc_missing_tool","call_id":"call_missing_tool","name":"lookup","arguments":"{}"}`
	toolOutput := `{"type":"function_call_output","id":"fco_missing_tool","call_id":"call_missing_tool","output":"result"}`
	tools := `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}],"include":["reasoning.encrypted_content"],"reasoning":{"effort":"xhigh"}`
	firstConn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_missing_tool_root", "["+call+"]"),
		`{"type":"response.failed","response":{"id":"resp_missing_tool_rejected","status":"failed","error":{"type":"invalid_request_error","message":"No tool output found for function call call_missing_tool"}}}`,
	)
	recoveryConn := newHTTPWSSessionFlowRecoverySuccessConn("resp_missing_tool_recovered")
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tools))

	fullInput := "[" + httpWSSessionFlowUserOne + "," + call + "," + toolOutput + "," + httpWSSessionFlowUserTwo + "]"
	c, _ := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest(fullInput, tools))
	_ = err
	require.Equal(t, 2, dialer.callCount(), "response.failed missing-tool recovery is one bounded replay")
	require.Empty(t, httpUpstream.Requests)
	recoveryPayloads := recoveryConn.payloads()
	require.Len(t, recoveryPayloads, 1)
	require.False(t, gjson.GetBytes(recoveryPayloads[0], "previous_response_id").Exists())
	require.JSONEq(t, fullInput, gjson.GetBytes(recoveryPayloads[0], "input").Raw)
	require.JSONEq(t, `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`, gjson.GetBytes(recoveryPayloads[0], "tools").Raw)
	require.JSONEq(t, `["reasoning.encrypted_content"]`, gjson.GetBytes(recoveryPayloads[0], "include").Raw)
	require.Equal(t, "xhigh", gjson.GetBytes(recoveryPayloads[0], "reasoning.effort").String())
	require.Equal(t, "call_missing_tool", gjson.GetBytes(recoveryPayloads[0], "input.1.call_id").String())
	require.Equal(t, "call_missing_tool", gjson.GetBytes(recoveryPayloads[0], "input.2.call_id").String())
}

func TestHTTPWSSessionMissingToolBareErrorDoesNotReplay(t *testing.T) {
	call := `{"type":"function_call","call_id":"call_bare_missing_tool","name":"lookup","arguments":"{}"}`
	toolOutput := `{"type":"function_call_output","call_id":"call_bare_missing_tool","output":"result"}`
	firstConn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_bare_missing_root", "["+call+"]"),
		`{"type":"error","error":{"type":"invalid_request_error","message":"No tool output found for function call call_bare_missing_tool"}}`,
	)
	recoveryConn := newHTTPWSSessionFlowRecoverySuccessConn("resp_bare_should_not_replay")
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

	fullInput := "[" + httpWSSessionFlowUserOne + "," + call + "," + toolOutput + "," + httpWSSessionFlowUserTwo + "]"
	c, _ := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest(fullInput, ""))
	_ = err
	require.Equal(t, 1, dialer.callCount(), "bare error without a terminal response.failed cannot authorize replay")
	require.Empty(t, recoveryConn.payloads())
	require.Empty(t, httpUpstream.Requests)
}

func TestHTTPWSSessionMissingToolBareErrorThenResponseFailedZeroUsageReplays(t *testing.T) {
	call := `{"type":"function_call","call_id":"call_pending_missing_tool","name":"lookup","arguments":"{}"}`
	toolOutput := `{"type":"function_call_output","call_id":"call_pending_missing_tool","output":"result"}`
	firstConn := newHTTPWSSessionRecoveryScriptedConn(
		[]string{httpWSSessionFlowCompleted("resp_pending_missing_root", "["+call+"]")},
		[]string{
			`{"type":"error","error":{"type":"invalid_request_error","message":"No tool output found for function call call_pending_missing_tool"}}`,
			`{"type":"response.failed","response":{"id":"resp_pending_missing_rejected","status":"failed","error":{"type":"invalid_request_error","message":"No tool output found for function call call_pending_missing_tool"},"usage":{"input_tokens":0,"output_tokens":0}}}`,
		},
	)
	recoveryConn := newHTTPWSSessionFlowRecoverySuccessConn("resp_pending_missing_recovered")
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

	fullInput := "[" + httpWSSessionFlowUserOne + "," + call + "," + toolOutput + "," + httpWSSessionFlowUserTwo + "]"
	c, recorder := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest(fullInput, ""))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 2, dialer.callCount(), "zero-usage bare error is recoverable only after the authoritative failed terminal")
	require.Empty(t, httpUpstream.Requests)
	recoveryPayloads := recoveryConn.payloads()
	require.Len(t, recoveryPayloads, 1)
	require.False(t, gjson.GetBytes(recoveryPayloads[0], "previous_response_id").Exists())
	require.JSONEq(t, fullInput, gjson.GetBytes(recoveryPayloads[0], "input").Raw)
	require.Contains(t, recorder.Body.String(), "resp_pending_missing_recovered")
}

func TestHTTPWSSessionMissingToolBareErrorThenResponseFailedWithUsageDoesNotReplay(t *testing.T) {
	call := `{"type":"function_call","call_id":"call_metered_missing_tool","name":"lookup","arguments":"{}"}`
	toolOutput := `{"type":"function_call_output","call_id":"call_metered_missing_tool","output":"result"}`
	firstConn := newHTTPWSSessionRecoveryScriptedConn(
		[]string{httpWSSessionFlowCompleted("resp_metered_missing_root", "["+call+"]")},
		[]string{
			`{"type":"error","error":{"type":"invalid_request_error","message":"No tool output found for function call call_metered_missing_tool"}}`,
			`{"type":"response.failed","response":{"id":"resp_metered_missing_rejected","status":"failed","error":{"type":"invalid_request_error","message":"No tool output found for function call call_metered_missing_tool"},"usage":{"input_tokens":9,"output_tokens":2}}}`,
		},
	)
	recoveryConn := newHTTPWSSessionFlowRecoverySuccessConn("resp_metered_missing_should_not_replay")
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

	fullInput := "[" + httpWSSessionFlowUserOne + "," + call + "," + toolOutput + "," + httpWSSessionFlowUserTwo + "]"
	c, _ := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest(fullInput, ""))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, dialer.callCount(), "metered failed terminal cannot be replayed")
	require.Empty(t, recoveryConn.payloads())
	require.Empty(t, httpUpstream.Requests)
	require.Equal(t, "response.failed", result.UpstreamTerminalEvent)
	require.Equal(t, 9, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)
	require.False(t, result.SucceededForScheduling())
}

func TestHTTPWSSessionPriorUsagePreventsToolReplay(t *testing.T) {
	const call = `{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"}`
	const output = `{"type":"function_call_output","call_id":"call_lookup","output":"result"}`
	const tools = `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	for _, stream := range []bool{false, true} {
		t.Run("stream="+strconv.FormatBool(stream), func(t *testing.T) {
			first := newHTTPWSSessionRecoveryScriptedConn(
				[]string{httpWSSessionFlowCompleted("resp_root", "["+call+"]")},
				[]string{
					`{"type":"response.in_progress","response":{"id":"resp_failed","usage":{"input_tokens":9,"output_tokens":1}}}`,
					`{"type":"response.failed","response":{"id":"resp_failed","status":"failed","error":{"type":"invalid_request_error","param":"input","message":"No tool output found for function call call_lookup."},"usage":{"input_tokens":0,"output_tokens":0}}}`,
				},
			)
			retry := newHTTPWSSessionFlowRecoverySuccessConn("resp_should_not_replay")
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, retry)
			root, _ := newHTTPWSSessionFlowContext()
			_, err := svc.Forward(t.Context(), root, account, httpWSSessionFlowRequestWithStream("["+httpWSSessionFlowUserOne+"]", tools, stream))
			require.NoError(t, err)

			c, _ := newHTTPWSSessionFlowContext()
			full := "[" + httpWSSessionFlowUserOne + "," + call + "," + output + "]"
			result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequestWithStream(full, tools, stream))
			payloads := first.payloads()
			require.Len(t, payloads, 2)
			require.Equal(t, "resp_root", gjson.GetBytes(payloads[1], "previous_response_id").String())
			require.JSONEq(t, "["+output+"]", gjson.GetBytes(payloads[1], "input").Raw)
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, retry.payloads())
			require.Empty(t, upstream.Requests)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, "response.failed", result.UpstreamTerminalEvent)
			require.False(t, result.SucceededForScheduling())
			require.Equal(t, 9, result.Usage.InputTokens)
			require.Equal(t, 1, result.Usage.OutputTokens)
		})
	}
}

func TestHTTPWSRejectedUsageCannotReenterThroughPolicyMark(t *testing.T) {
	for _, usage := range []string{`"data":{"usage":{"input_tokens":12}}`, `"usage":{"input_tokens":true}`} {
		conn := newHTTPWSSessionFlowConn(`{"type":"error","error":{"code":"cyber_policy"},` + usage + `}`)
		svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
		c, _ := newHTTPWSSessionFlowContext()
		result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
		require.Error(t, err)
		require.False(t, result.HasMeteredWSUsage())
		mark := GetOpsCyberPolicy(c)
		require.NotNil(t, mark)
		require.Zero(t, mark.UpstreamInTok)
	}
}

func TestHTTPWSNonStreamingProgressBeforeEOFStopsReplay(t *testing.T) {
	const warm = `{"type":"response.completed","response":{"id":"resp_prewarm","usage":{"input_tokens":0,"output_tokens":0}}}`
	for _, legacy := range []bool{false, true} {
		for _, tc := range []struct{ name, event string }{
			{"text", `{"type":"response.output_text.delta","delta":"hello"}`},
			{"hosted_tool", `{"type":"response.web_search_call.completed","output_index":0,"item_id":"ws_1"}`},
			{"usage", `{"type":"response.in_progress","response":{"id":"resp_p","usage":{"input_tokens":11,"output_tokens":3}}}`},
		} {
			t.Run(tc.name+"/legacy="+strconv.FormatBool(legacy), func(t *testing.T) {
				// 事件耗尽后返回 EOF。非流式客户端尚未收到 JSON，但上游已经执行。
				first := &openAIWSCaptureConn{events: [][]byte{[]byte(tc.event)}}
				retry := newHTTPWSSessionFlowRecoverySuccessConn("resp_should_not_replay")
				svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, retry)
				c, _ := newHTTPWSSessionFlowContext()
				if legacy {
					delete(account.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
					account.Extra[domain.CodexPrewarmContinuationExtraKey] = true
					c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
					first.events = [][]byte{[]byte(warm), []byte(tc.event)}
				}
				result, err := svc.Forward(t.Context(), c, account, []byte(`{"model":"gpt-5.6","stream":false,"input":"hello"}`))
				require.Equal(t, 1, dialer.callCount())
				require.Empty(t, retry.payloads())
				require.Empty(t, upstream.Requests)
				require.Error(t, err)
				if legacy {
					require.Len(t, first.writes, 2)
					require.Equal(t, "resp_prewarm", first.writes[1]["previous_response_id"])
				} else {
					require.Len(t, first.writes, 1)
				}
				if tc.name == "usage" {
					require.NotNil(t, result)
					require.Equal(t, 11, result.Usage.InputTokens)
					require.Equal(t, 3, result.Usage.OutputTokens)
					require.False(t, result.SucceededForScheduling())
				}
			})
		}
	}
}

func TestHTTPWSSessionMeteredBareParentMissKeepsUsageAndBlocksScheduling(t *testing.T) {
	firstConn := newHTTPWSSessionRecoveryScriptedConn(
		[]string{httpWSSessionFlowCompleted("resp_metered_parent_root", "["+httpWSSessionFlowAnswerOne+"]")},
		[]string{
			`{"type":"error","error":{"code":"previous_response_not_found","message":"previous response not found"},"usage":{"input_tokens":11,"output_tokens":3}}`,
		},
	)
	recoveryConn := newHTTPWSSessionFlowRecoverySuccessConn("resp_metered_parent_should_not_replay")
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, recoveryConn)
	forwardHTTPWSSessionFlowTurn(t, svc, account,
		httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))

	fullInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	c, _ := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(context.Background(), c, account,
		httpWSSessionFlowRequest(fullInput, ""))
	require.Error(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, dialer.callCount(), "a metered parent miss must not be replayed")
	require.Empty(t, recoveryConn.payloads())
	require.Empty(t, httpUpstream.Requests)
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
	require.False(t, result.SucceededForScheduling())
}

func httpWSSessionFlowRequestWithStream(input, extra string, stream bool) []byte {
	body := httpWSSessionFlowRequest(input, extra)
	if stream {
		return body
	}
	return []byte(strings.Replace(string(body), `"stream":true`, `"stream":false`, 1))
}

func newHTTPWSSessionFlowRecoverySuccessConn(id string) *httpWSSessionFlowConn {
	return newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted(id, "[]"))
}
