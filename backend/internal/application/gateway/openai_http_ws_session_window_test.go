package gateway

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// A context-window rollover is a new full WS turn. The next request in the
// new window may establish a fresh checkpoint and then resume delta mode.
func TestHTTPWSSessionWindowRolloverRebuildsCheckpoint(t *testing.T) {
	first := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"client_metadata":{"x-codex-window-id":"window-one"}`)
	plan, err := PlanHTTPWSSessionTurn(first, "scope-window", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(plan, "resp_window_one", json.RawMessage("["+httpWSSessionFlowAnswerOne+"]"))
	require.NoError(t, err)
	require.True(t, ok)

	secondInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	second := httpWSSessionFlowRequest(secondInput, `,"client_metadata":{"x-codex-window-id":"window-two"}`)
	plan, err = PlanHTTPWSSessionTurn(second, "scope-window", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.Equal(t, "window_changed", plan.Reason)
	require.JSONEq(t, string(second), string(plan.Payload))
	checkpoint, ok, err = CompleteHTTPWSSessionTurn(plan, "resp_window_two", json.RawMessage("["+httpWSSessionFlowAnswerTwo+"]"))
	require.NoError(t, err)
	require.True(t, ok)

	thirdInput := secondInput[:len(secondInput)-1] + "," + httpWSSessionFlowAnswerTwo + "," + httpWSSessionFlowUserThree + "]"
	third := httpWSSessionFlowRequest(thirdInput, `,"client_metadata":{"x-codex-window-id":"window-two"}`)
	plan, err = PlanHTTPWSSessionTurn(third, "scope-window", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp_window_two", plan.PreviousResponseID)
	require.JSONEq(t, "["+httpWSSessionFlowUserThree+"]", gjson.GetBytes(plan.Payload, "input").Raw)
}

// 客户端元数据仍遵循现有 OAuth 身份投影；不能为切断增量链而透传
// 原本会被删除的 window ID。规划器比较的是实际投影后的窗口。
func TestHTTPWSSessionClientWindowKeepsOAuthProjection(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_window_one", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_window_two", "["+httpWSSessionFlowAnswerTwo+"]"),
		httpWSSessionFlowCompleted("resp_window_three", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)

	first := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"client_metadata":{"x-codex-window-id":"window-one"}`)
	forwardHTTPWSSessionFlowTurn(t, svc, account, first)

	secondInput := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + "," + httpWSSessionFlowUserTwo + "]"
	second := httpWSSessionFlowRequest(secondInput, `,"client_metadata":{"x-codex-window-id":"window-two"}`)
	forwardHTTPWSSessionFlowTurn(t, svc, account, second)

	thirdInput := secondInput[:len(secondInput)-1] + "," + httpWSSessionFlowAnswerTwo + "," + httpWSSessionFlowUserThree + "]"
	third := httpWSSessionFlowRequest(thirdInput, `,"client_metadata":{"x-codex-window-id":"window-two"}`)
	forwardHTTPWSSessionFlowTurn(t, svc, account, third)

	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 3)
	require.False(t, gjson.GetBytes(payloads[0], "previous_response_id").Exists())
	for _, payload := range payloads {
		require.False(t, gjson.GetBytes(payload, "client_metadata.x-codex-window-id").Exists())
	}
	require.Equal(t, "resp_window_one", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
	require.Equal(t, "resp_window_two", gjson.GetBytes(payloads[2], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[2], "input").Array(), 1)
	require.JSONEq(t, httpWSSessionFlowUserThree, gjson.GetBytes(payloads[2], "input.0").Raw)
}

// A compacted encrypted summary is a self-contained replacement context. It
// starts a new baseline instead of being treated as an opaque unknown item.
func TestHTTPWSSessionCompactionSummaryRebuildsCheckpoint(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_compact_one", "["+httpWSSessionFlowAnswerOne+"]"),
		httpWSSessionFlowCompleted("resp_compact_two", "["+httpWSSessionFlowAnswerTwo+"]"),
		httpWSSessionFlowCompleted("resp_compact_three", "[]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)

	first := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"client_metadata":{"x-codex-window-id":"window-one"}`)
	forwardHTTPWSSessionFlowTurn(t, svc, account, first)

	compact := `{"type":"compaction_summary","id":"cmp_window_two","encrypted_content":"opaque-summary-window-two"}`
	secondInput := "[" + compact + "," + httpWSSessionFlowUserTwo + "]"
	second := httpWSSessionFlowRequest(secondInput, `,"client_metadata":{"x-codex-window-id":"window-two"}`)
	forwardHTTPWSSessionFlowTurn(t, svc, account, second)

	thirdInput := "[" + compact + "," + httpWSSessionFlowUserTwo + "," + httpWSSessionFlowAnswerTwo + "," + httpWSSessionFlowUserThree + "]"
	third := httpWSSessionFlowRequest(thirdInput, `,"client_metadata":{"x-codex-window-id":"window-two"}`)
	forwardHTTPWSSessionFlowTurn(t, svc, account, third)

	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := conn.payloads()
	require.Len(t, payloads, 3)
	require.False(t, gjson.GetBytes(payloads[1], "previous_response_id").Exists())
	require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 2)
	require.Equal(t, "resp_compact_two", gjson.GetBytes(payloads[2], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[2], "input").Array(), 1)
	require.JSONEq(t, httpWSSessionFlowUserThree, gjson.GetBytes(payloads[2], "input.0").Raw)
}

func TestHTTPWSSessionLostSocketWithPendingToolReplaysFullHistory(t *testing.T) {
	call := `{"type":"function_call","id":"fc_lost_tool","status":"completed","call_id":"call_lost_tool","name":"lookup","arguments":"{}"}`
	output := `{"type":"function_call_output","call_id":"call_lost_tool","output":"tool result"}`
	firstConn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_tool_lost_one", "["+call+"]"),
	)
	secondConn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_tool_lost_two", "["+httpWSSessionFlowAnswerTwo+"]"),
	)
	svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, firstConn, secondConn)
	tools := `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	firstInput := "[" + httpWSSessionFlowUserOne + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(firstInput, tools))

	connID, ok := svc.getOpenAIWSStateStore().GetResponseConn("resp_tool_lost_one")
	require.True(t, ok)
	svc.openaiWSPool.EvictConn(account.ID, connID)

	fullInput := "[" + httpWSSessionFlowUserOne + "," + call + "," + output + "," + httpWSSessionFlowUserTwo + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(fullInput, tools))

	require.Equal(t, 2, dialer.callCount())
	require.Empty(t, httpUpstream.Requests)
	payloads := secondConn.payloads()
	require.Len(t, payloads, 1)
	require.False(t, gjson.GetBytes(payloads[0], "previous_response_id").Exists())
	require.Len(t, gjson.GetBytes(payloads[0], "input").Array(), 4)
	require.JSONEq(t, output, gjson.GetBytes(payloads[0], "input.2").Raw)
}
