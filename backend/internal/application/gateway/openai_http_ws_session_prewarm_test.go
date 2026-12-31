package gateway

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPWSSessionPrewarmGlobalFlagUsesEmptyInputAndAnchorsBusinessTurn(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_session_warm", "[]"),
		httpWSSessionFlowCompleted("resp_session_business", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	svc.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
	account.ID = time.Now().UnixNano()

	c, recorder := newHTTPWSSessionFlowContext()
	result, err := svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.True(t, result.OpenAIWSMode)
	require.Equal(t, "resp_session_business", result.ResponseID)
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	require.Contains(t, recorder.Body.String(), "resp_session_business")

	payloads := conn.payloads()
	require.Len(t, payloads, 2)
	require.Equal(t, gjson.False, gjson.GetBytes(payloads[0], "generate").Type)
	require.JSONEq(t, "[]", gjson.GetBytes(payloads[0], "input").Raw)
	require.Equal(t, "resp_session_warm", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.Equal(t, "prewarm", currentHTTPWSSession(c).firstFrame.Parent)
	require.JSONEq(t, httpWSSessionFlowUserOne, gjson.GetBytes(payloads[1], "input.0").Raw)
	require.False(t, gjson.GetBytes(payloads[1], "generate").Exists())
	require.Equal(t, usagestats.AccountTransportStats{WSTurns: 1}, usagestats.SnapshotAccountTransport(account.ID, time.Now()))
}

func TestOpenAIWSJSONObjectSkipsEmptyPrewarm(t *testing.T) {
	const input = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"Return JSON only."}]}]`
	const extra = `,"text":{"format":{"type":"json_object"}}`
	for _, tc := range []struct {
		name   string
		codex  bool
		stream bool
	}{
		{"full_session_sse", false, true},
		{"full_session_json", false, false},
		{"codex_sse", true, true},
		{"codex_json", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_first", "[]"),
				httpWSSessionFlowCompleted("resp_unexpected", "[]"),
			)
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
			if tc.codex {
				delete(account.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
				account.Extra[domain.CodexPrewarmContinuationExtraKey] = true
			} else {
				svc.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
			}
			c, recorder := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequestWithStream(input, extra, tc.stream))
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.OpenAIWSMode)
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, upstream.Requests)
			frames := conn.payloads()
			require.Len(t, frames, 1, "JSON 模式应直接发送业务帧")
			require.Equal(t, "json_object", gjson.GetBytes(frames[0], "text.format.type").Str)
			require.Equal(t, "Return JSON only.", gjson.GetBytes(frames[0], "input.0.content.0.text").Str)
			require.False(t, gjson.GetBytes(frames[0], "previous_response_id").Exists())
			require.False(t, gjson.GetBytes(frames[0], "generate").Exists())
			require.Contains(t, recorder.Body.String(), "resp_first")
		})
	}
}

func TestHTTPWSSessionJSONSchemaKeepsEmptyPrewarm(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_warm", "[]"),
		httpWSSessionFlowCompleted("resp_business", "[]"),
	)
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
	svc.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
	const extra = `,"text":{"format":{"type":"json_schema","name":"result","schema":{"type":"object","properties":{}}}}`
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", extra))
	frames := conn.payloads()
	require.Len(t, frames, 2)
	require.Equal(t, gjson.False, gjson.GetBytes(frames[0], "generate").Type)
	require.JSONEq(t, "[]", gjson.GetBytes(frames[0], "input").Raw)
	require.Equal(t, "json_schema", gjson.GetBytes(frames[1], "text.format.type").Str)
	require.Equal(t, "resp_warm", gjson.GetBytes(frames[1], "previous_response_id").Str)
}

func TestHTTPWSSessionRespectsClientPrewarm(t *testing.T) {
	for _, tc := range []struct{ agent, extra string }{
		{"codex_cli_rs/0.120.0", ""},
		{"fixture", `,"generate":true`},
	} {
		conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_client", "[]"))
		svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
		svc.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
		c, _ := newHTTPWSSessionFlowContext()
		c.Request.Header.Set("User-Agent", tc.agent)
		_, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tc.extra))
		require.NoError(t, err)
		require.Len(t, conn.payloads(), 1)
		require.Equal(t, "first", gjson.GetBytes(conn.payloads()[0], "input.0.content.0.text").Str)
	}
}

func TestHTTPWSSessionPrewarmDisconnectOrMissingPrivateParentRetriesWithoutPrewarm(t *testing.T) {
	for _, turns := range [][]string{
		{"eof"},
		{httpWSSessionFlowCompleted("resp_warm", "[]"), "eof"},
		{httpWSSessionFlowCompleted("resp_warm", "[]"), `{"type":"error","error":{"code":"previous_response_not_found","message":"previous response not found"}}`},
	} {
		first := &httpWSSessionDropConn{newHTTPWSSessionFlowConn(turns...)}
		second := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_retry", "[]"))
		svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, second)
		svc.cfg.Gateway.OpenAIWS.PrewarmGenerateEnabled = true
		forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
		require.Equal(t, 2, dialer.callCount())
		require.Empty(t, upstream.Requests)
		require.Len(t, second.payloads(), 1)
		frame := second.payloads()[0]
		require.JSONEq(t, httpWSSessionFlowUserOne, gjson.GetBytes(frame, "input.0").Raw)
		require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
		require.False(t, gjson.GetBytes(frame, "generate").Exists())
	}
}
