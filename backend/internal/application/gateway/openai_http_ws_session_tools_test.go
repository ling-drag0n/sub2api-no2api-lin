package gateway

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPWSSessionDurableToolsContinueThroughRealForward(t *testing.T) {
	for _, tc := range []struct {
		name, output, tail, extra string
	}{
		{
			name:   "local_shell",
			output: `{"type":"local_shell_call","id":"lsc_tool","call_id":"shell_tool","status":"completed","action":{"type":"exec","command":["pwd"]}}`,
			tail:   `{"type":"function_call_output","call_id":"shell_tool","output":"fixture-directory"}`,
		},
		{
			name:   "client_tool_search",
			output: `{"type":"tool_search_call","id":"tsc_client","call_id":"search_tool","execution":"client","status":"completed","arguments":{"query":"lookup"}}`,
			tail:   `{"type":"tool_search_output","call_id":"search_tool","execution":"client","status":"completed","tools":[]}`,
		},
		{
			name:   "server_tool_search",
			output: `{"type":"tool_search_call","id":"tsc_server","execution":"server","status":"completed","arguments":null},{"type":"tool_search_output","id":"tso_server","execution":"server","status":"completed","tools":[]}`,
			tail:   httpWSSessionFlowUserTwo,
		},
		{
			name:   "hosted_web_search",
			output: `{"type":"web_search_call","id":"ws_tool","status":"completed","action":{"type":"search","query":"fixture"}}`,
			tail:   httpWSSessionFlowUserTwo,
			extra:  `,"tools":[{"type":"web_search"}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(
				httpWSSessionFlowCompleted("resp_durable_1", "["+tc.output+"]"),
				httpWSSessionFlowCompleted("resp_durable_2", "[]"),
			)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", tc.extra))
			input := "[" + httpWSSessionFlowUserOne + "," + tc.output + "," + tc.tail + "]"
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, tc.extra))
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
			payload := conn.payloads()[1]
			require.Equal(t, "resp_durable_1", gjson.GetBytes(payload, "previous_response_id").Str)
			require.JSONEq(t, "["+tc.tail+"]", gjson.GetBytes(payload, "input").Raw)
		})
	}
}

func TestHTTPWSSessionExecProgressRetainsFullInputOnWS(t *testing.T) {
	call := `{"type":"custom_tool_call","id":"ctc_exec","call_id":"call_exec","name":"exec","namespace":"functions","input":"fixture","status":"completed"}`
	notice := `{"type":"custom_tool_call_output","call_id":"call_exec","name":"exec","output":"progress one"}`
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_exec_progress_1", "["+call+"]"),
		httpWSSessionFlowCompleted("resp_exec_progress_2", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	input := "[" + httpWSSessionFlowUserOne + "," + call + "," + notice + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, ""))
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payload := conn.payloads()[1]
	require.False(t, gjson.GetBytes(payload, "previous_response_id").Exists())
	require.JSONEq(t, input, gjson.GetBytes(payload, "input").Raw)
}
