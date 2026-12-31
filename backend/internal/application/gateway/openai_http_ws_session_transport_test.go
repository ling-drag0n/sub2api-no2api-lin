package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPWSSessionHandshakeRecovery(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		status                       int
		body                         string
		advice                       string
		wantFallback, cool, failover bool
	}{
		{"unknown_403", 403, "", "", true, false, false},
		{"edge_403", 403, "<html>Just a moment...</html>", "", true, false, false},
		{"account_403", 403, `{"error":{"code":"account_deactivated"}}`, "", false, false, true},
		{"permission_403", 403, `{"error":{"type":"permission_error"}}`, "", false, false, true},
		{"model_403", 403, `{"error":{"type":"permission_error","code":"model_access_denied"}}`, "", false, false, false},
		{"unsupported", 426, "", "", true, true, false},
		{"server_error", 503, "", "", true, true, false},
		{"long_advice", 503, "", "480", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_ok", "[]")))
			settings := &svc.cfg.Gateway.OpenAIWS
			settings.HTTPBridgeEnabled = true
			settings.FallbackCooldownSeconds = 300
			settings.RetryTotalBudgetMS = 5
			settings.RetryBackoffInitialMS = 100
			headers := http.Header{}
			if tc.advice != "" {
				headers.Set("Retry-After", tc.advice)
			}
			dialer.results = append([]accelerationDialResult{{status: tc.status, body: []byte(tc.body), headers: headers, err: errors.New("handshake rejected")}}, dialer.results...)
			body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", "")
			for i := 0; i < 2; i++ {
				c, rec := newHTTPWSSessionFlowContext()
				upstream.Resp = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_http", "[]") + "\n\n"))}
				res, err := svc.Forward(t.Context(), c, account, body)
				if i == 0 && !tc.wantFallback {
					require.Error(t, err)
					require.Empty(t, upstream.Requests)
					if tc.failover {
						var failure *domain.UpstreamFailoverError
						require.ErrorAs(t, err, &failure)
						require.Equal(t, tc.status, failure.StatusCode)
						return
					}
					require.Equal(t, tc.status, rec.Code)
					require.Equal(t, tc.advice, rec.Header().Get("Retry-After"))
					continue
				}
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, i > 0 && !tc.cool, res.OpenAIWSMode)
			}
			if tc.cool {
				require.Equal(t, 1, dialer.callCount())
				c, _ := newHTTPWSSessionFlowContext()
				c.Request.Header.Set("session_id", "unrelated")
				result, err := svc.Forward(t.Context(), c, account, body)
				require.NoError(t, err)
				require.True(t, result.OpenAIWSMode)
			}
			require.Equal(t, 2, dialer.callCount())
		})
	}
}

type httpWSSessionDropConn struct{ *httpWSSessionFlowConn }

func (c *httpWSSessionDropConn) ReadMessage(ctx context.Context) ([]byte, error) {
	raw, err := c.httpWSSessionFlowConn.ReadMessage(ctx)
	if string(raw) == "eof" {
		return nil, io.EOF
	}
	return raw, err
}

type httpWSSessionClosingConn struct {
	*httpWSSessionRecoveryScriptedConn
}

func (c *httpWSSessionClosingConn) ReadMessage(ctx context.Context) ([]byte, error) {
	raw, err := c.httpWSSessionRecoveryScriptedConn.ReadMessage(ctx)
	if string(raw) == "close" {
		return nil, coderws.CloseError{Code: coderws.StatusNormalClosure}
	}
	return raw, err
}

func TestHTTPWSSessionEmptyParentDoesNotBlockRecovery(t *testing.T) {
	for _, parent := range []string{`null`, `""`} {
		t.Run(parent, func(t *testing.T) {
			first := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn([]string{
				`{"type":"codex.rate_limits"}`, `{"type":"codex.response.metadata"}`, "close",
			})}
			fresh := newHTTPWSSessionFlowRecoverySuccessConn("resp_recovered")
			svc, account, _, upstream := newHTTPWSSessionFlowFixture(t, first, fresh)
			svc.cfg.Gateway.OpenAIWS.RetryBackoffInitialMS = 1
			body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"previous_response_id":`+parent)
			forwardHTTPWSSessionFlowTurn(t, svc, account, body)
			require.Len(t, first.payloads(), 1)
			require.Len(t, fresh.payloads(), 1)
			require.Empty(t, upstream.Requests)
		})
	}
}

func TestHTTPWSSessionSecondCloseKeepsFirstRetryDecision(t *testing.T) {
	closed := []string{`{"type":"codex.rate_limits"}`, `{"type":"codex.response.metadata"}`, "close"}
	first := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn(closed)}
	second := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn(closed)}
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, second)
	svc.cfg.Gateway.OpenAIWS.RetryBackoffInitialMS = 1
	c, rec := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.ErrorContains(t, err, openAIHTTPWSDeltaDisconnect)
	require.Equal(t, 2, dialer.callCount())
	require.Empty(t, upstream.Requests)
	require.Equal(t, "retry_ws", currentHTTPWSSession(c).firstFrame.Disconnect)
	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
	require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.Get(rec.Body.String(), "error.code").Str)
	require.NotContains(t, rec.Body.String(), "codex.")
}

func TestHTTPWSSessionTruncatedAfterKeepalive(t *testing.T) {
	c, rec := newHTTPWSSessionFlowContext()
	c.Header("Content-Type", "text/event-stream")
	_, err := c.Writer.WriteString(": heartbeat\n\n")
	require.NoError(t, err)
	ops.InternalSetOpsUpstreamError(c, http.StatusTooManyRequests, "previous attempt", "")
	svc := &OpenAIGatewayService{}
	account := &domain.Account{ID: 19, Platform: domain.PlatformOpenAI}
	require.True(t, svc.writeOpenAIWSFallbackErrorResponse(c, account, ErrOpenAIUpstreamStreamTruncated))
	require.False(t, svc.writeOpenAIWSFallbackErrorResponse(c, account, ErrOpenAIUpstreamStreamTruncated))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Zero(t, c.GetInt(ops.OpsUpstreamStatusCodeKey))
	require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.failed"`))
}

func TestHTTPWSSessionMalformedEventAfterOutput(t *testing.T) {
	conn := newHTTPWSSessionRecoveryScriptedConn([]string{
		`{"type":"response.output_text.delta","response_id":"resp_partial","sequence_number":6,"delta":"hello"}`,
		`{"type":"response.completed"`,
	})
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
	c, rec := newHTTPWSSessionFlowContext()
	_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.ErrorIs(t, err, ErrOpenAIUpstreamStreamTruncated)
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, upstream.Requests)
	_, terminal, ok := strings.Cut(rec.Body.String(), "event: response.failed\ndata: ")
	require.True(t, ok && gjson.Valid(terminal))
	require.Equal(t, "resp_partial", gjson.Get(terminal, "response.id").Str)
	require.Equal(t, int64(7), gjson.Get(terminal, "sequence_number").Int())
}

func TestHTTPWSSessionTruncatedMeteredTurn(t *testing.T) {
	for _, mode := range []string{"stream", "json"} {
		t.Run(mode, func(t *testing.T) {
			conn := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn([]string{
				`{"type":"codex.rate_limits","id":"evt_not_a_response"}`,
				`{"type":"response.in_progress","sequence_number":11,"response":{"id":"resp_partial","usage":{"input_tokens":9,"output_tokens":2}}}`,
				`{"type":"response.output_text.delta","sequence_number":12,"delta":"partial answer"}`,
				"close",
			})}
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
			c, rec := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequestWithStream("["+httpWSSessionFlowUserOne+"]", "", mode == "stream"))
			require.Error(t, err)
			require.NotNil(t, result)
			require.False(t, result.SucceededForScheduling())
			require.Equal(t, 9, result.Usage.InputTokens)
			require.Equal(t, 2, result.Usage.OutputTokens)
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, upstream.Requests)
			require.True(t, ops.IsResponseCommitted(c))
			wire := rec.Body.String()
			if mode == "json" {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.True(t, gjson.Valid(wire))
				require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.Get(wire, "error.code").Str)
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, wire, "partial answer")
			require.Equal(t, 1, strings.Count(wire, `"type":"response.failed"`))
			_, terminal, ok := strings.Cut(wire, "event: response.failed\ndata: ")
			require.True(t, ok)
			require.Equal(t, "resp_partial", gjson.Get(terminal, "response.id").Str)
			require.Equal(t, int64(13), gjson.Get(terminal, "sequence_number").Int())
			require.Equal(t, OpenAIUpstreamStreamTruncatedCode, gjson.Get(terminal, "response.error.code").Str)
			failure, ok := ops.GetOpsStreamError(c)
			require.True(t, ok && failure.CountTowardsSLA)
			require.Equal(t, http.StatusBadGateway, failure.IntendedStatus)
		})
	}
}

func TestHTTPWSSessionNormalClosureBeforeGeneration(t *testing.T) {
	const limits = `{"type":"codex.rate_limits","rate_limits":{"allowed":true}}`
	const metadata = `{"type":"codex.response.metadata","headers":{"x-codex-turn-state":"test"}}`
	for _, tc := range []struct {
		name         string
		events       []string
		delta, retry bool
	}{
		{"empty", nil, false, true},
		{"metadata", []string{metadata}, false, true},
		{"delta", []string{limits, metadata}, true, true},
		{"created", []string{`{"type":"response.created","response":{"id":"resp_started"}}`, limits}, true, false},
		{"unknown", []string{`{"type":"upstream.future_notice"}`}, false, false},
		{"usage", []string{`{"type":"codex.rate_limits","usage":{"input_tokens":7}}`}, true, false},
		{"metadata_output", []string{`{"type":"codex.response.metadata","response":{"output_text":"started"}}`}, true, false},
		{"tool", []string{`{"type":"response.output_item.done","item":{"type":"function_call","name":"lookup","call_id":"call1","arguments":"{}"}}`}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			full := "[" + httpWSSessionFlowUserOne + "]"
			turns := [][]string{append(tc.events, "close")}
			if tc.delta {
				turns = append([][]string{{httpWSSessionFlowCompleted("resp_first", "["+httpWSSessionFlowAnswerOne+"]")}}, turns...)
			}
			first := &httpWSSessionClosingConn{newHTTPWSSessionRecoveryScriptedConn(turns...)}
			fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_rebuilt", "[]"))
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, first, fresh)
			svc.cfg.Gateway.OpenAIWS.RetryBackoffInitialMS = 1
			if tc.delta {
				forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(full, ""))
				full = "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
			}
			c, rec := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest(full, ""))
			require.Empty(t, httpUpstream.Requests)
			if tc.delta {
				require.Len(t, first.payloads(), 2)
				require.Equal(t, "resp_first", gjson.GetBytes(first.payloads()[1], "previous_response_id").Str)
				frame := currentHTTPWSSession(c).firstFrame
				require.True(t, frame.Reused)
				require.True(t, frame.PreferredHit)
				require.Equal(t, "delta", frame.Parent)
			}
			if !tc.retry {
				require.Equal(t, 1, dialer.callCount())
				require.Empty(t, fresh.payloads())
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.OpenAIWSMode)
			require.Equal(t, 2, dialer.callCount())
			require.Len(t, fresh.payloads(), 1)
			require.JSONEq(t, full, gjson.GetBytes(fresh.payloads()[0], "input").Raw)
			require.False(t, gjson.GetBytes(fresh.payloads()[0], "previous_response_id").Exists())
			require.NotContains(t, rec.Body.String(), "codex.response.metadata")
		})
	}
}

func TestHTTPWSSessionLostDeltaRebuildsFullHistory(t *testing.T) {
	for _, hosted := range []bool{false, true} {
		first := &httpWSSessionDropConn{newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_first", "["+httpWSSessionFlowAnswerOne+"]"), "eof")}
		fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_rebuilt", "[]"))
		svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, first, fresh)
		svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
		svc.cfg.Gateway.OpenAIWS.RetryBackoffInitialMS = 1
		extra := ""
		if hosted {
			extra = `,"tools":[{"type":"web_search"}]`
		}
		forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", extra))
		full := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
		c, _ := newHTTPWSSessionFlowContext()
		result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest(full, extra))
		require.Empty(t, httpUpstream.Requests)
		require.Len(t, first.payloads(), 2)
		require.Equal(t, "resp_first", gjson.GetBytes(first.payloads()[1], "previous_response_id").String())
		if hosted {
			require.Error(t, err)
			require.Empty(t, fresh.payloads())
			continue
		}
		require.NoError(t, err)
		require.True(t, result.OpenAIWSMode)
		require.Equal(t, 2, dialer.callCount())
		require.Len(t, fresh.payloads(), 1)
		require.JSONEq(t, full, gjson.GetBytes(fresh.payloads()[0], "input").Raw)
		require.False(t, gjson.GetBytes(fresh.payloads()[0], "previous_response_id").Exists())
	}
}

func TestHTTPWSSessionClientToolDisconnectRebuildsPairedHistory(t *testing.T) {
	const call = `{"type":"function_call","call_id":"call_weather","name":"weather","arguments":"{}"}`
	const output = `{"type":"function_call_output","call_id":"call_weather","output":"sunny"}`
	const tools = `,"tools":[{"type":"function","name":"weather","parameters":{"type":"object","properties":{}}}]`
	first := &httpWSSessionDropConn{newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_call", "["+call+"]"), "eof")}
	fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_final", "[]"))
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, first, fresh)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tools))
	input := "[" + httpWSSessionFlowUserOne + "," + call + "," + output + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, tools))
	require.Equal(t, 2, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	require.Equal(t, "resp_call", gjson.GetBytes(first.payloads()[1], "previous_response_id").Str)
	require.Len(t, fresh.payloads(), 1)
	require.JSONEq(t, input, gjson.GetBytes(fresh.payloads()[0], "input").Raw)
	require.False(t, gjson.GetBytes(fresh.payloads()[0], "previous_response_id").Exists())
}

func TestHTTPWSSessionHandshakeTemporaryRetry(t *testing.T) {
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_ok", "[]")))
	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	svc.cfg.Gateway.OpenAIWS.RetryTotalBudgetMS = 500
	svc.cfg.Gateway.OpenAIWS.RetryBackoffInitialMS = 1
	upstream.Resp = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_http", "[]") + "\n\n"))}
	dialer.results = append([]accelerationDialResult{{status: 503, headers: http.Header{"Retry-After-Ms": {"20"}}, err: errors.New("busy")}}, dialer.results...)
	start := time.Now()
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.GreaterOrEqual(t, time.Since(start), 20*time.Millisecond)
	require.Equal(t, 2, dialer.callCount())
	require.Empty(t, upstream.Requests)
}

func TestHTTPWSSessionRecoveryDeadlineAndStaleDial(t *testing.T) {
	var routes httpWSSessionRoutes
	now := time.Now()
	routes.disable("s", "upstream_5xx", now, now, 8*time.Minute)
	reason, resume := routes.lookup("s", now.Add(7*time.Minute))
	require.Equal(t, "upstream_5xx", reason)
	require.False(t, resume)
	recovery := now.Add(8 * time.Minute)
	reason, resume = routes.lookup("s", recovery)
	require.Empty(t, reason)
	require.True(t, resume)
	routes.disable("s", "dial_failed", now, recovery.Add(time.Second), 0)
	reason, resume = routes.lookup("s", recovery.Add(2*time.Second))
	require.Empty(t, reason)
	require.False(t, resume)
	routes.disable("s", "upgrade_required", now, recovery.Add(3*time.Second), 0)
	reason, _ = routes.lookup("s", recovery.Add(25*time.Hour))
	require.Equal(t, "upgrade_required", reason)
}

func TestHTTPWSSessionEdgeBackoffOnlySuppressesFreshDialsForSameKey(t *testing.T) {
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_other", "[]")))
	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	challenge := accelerationDialResult{status: 403, headers: http.Header{"Cf-Mitigated": {"challenge"}}, body: []byte("<html>Just a moment...</html>"), err: errors.New("rejected")}
	dialer.results = append([]accelerationDialResult{challenge, challenge}, dialer.results...)
	for i, key := range []int64{8, 8, 8, 9} {
		c, _ := newHTTPWSSessionFlowContext()
		c.Set("api_key", &domain.APIKey{ID: key})
		upstream.Resp = &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + httpWSSessionFlowCompleted("resp_http", "[]") + "\n\n"))}
		res, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
		require.NoError(t, err)
		require.Equal(t, i == 3, res.OpenAIWSMode)
		if i == 2 {
			require.Equal(t, 2, dialer.callCount())
		}
	}
	require.Equal(t, 3, dialer.callCount())
	require.Len(t, upstream.Requests, 3)
}
