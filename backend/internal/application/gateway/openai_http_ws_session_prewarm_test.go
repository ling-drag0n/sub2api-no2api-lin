package gateway

import (
	"context"
	"testing"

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
