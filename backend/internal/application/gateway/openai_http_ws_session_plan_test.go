package gateway

import (
	"encoding/json"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/stretchr/testify/require"
)

func PlanHTTPWSSessionTurn(body []byte, scope string, accountID int64, previous *openaiws.HTTPWSSessionCheckpoint) (HTTPWSSessionTurnPlan, error) {
	return planHTTPWSSessionTurn(body, scope, accountID, previous, false)
}

func sessionPlanCheckpoint(t *testing.T, body []byte, scope, responseID string) openaiws.HTTPWSSessionCheckpoint {
	t.Helper()
	plan, err := PlanHTTPWSSessionTurn(body, scope, 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(plan, responseID, json.RawMessage(`[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]`))
	require.NoError(t, err)
	require.True(t, ok)
	return checkpoint
}

func TestPlanHTTPWSSessionTurnInitialAndDelta(t *testing.T) {
	first := []byte(`{"model":"gpt-5","instructions":"stable","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	plan, err := PlanHTTPWSSessionTurn(first, "scope-a", 7, nil)
	require.NoError(t, err)
	require.Equal(t, "checkpoint_missing", plan.Reason)
	require.False(t, plan.Delta)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-1")

	next := []byte(`{"model":"gpt-5","instructions":"stable","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`)
	plan, err = PlanHTTPWSSessionTurn(next, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp-1", plan.PreviousResponseID)
	require.Equal(t, "resp-1", stringValue(t, plan.Payload, "previous_response_id"))
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plan.Payload, &payload))
	var items []json.RawMessage
	require.NoError(t, json.Unmarshal(payload["input"], &items))
	require.Len(t, items, 1)
}

func TestHTTPWSSessionPlannerKeepsRawDeltaAfterNormalizingHistory(t *testing.T) {
	first := []byte(`{"model":"gpt-5","input":[{"role":"user","content":"你好"}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope", "resp-1")
	const tail = `{"type":"reasoning","id":"rs_live","encrypted_content":"opaque","content":[]},{"role":"user","id":null,"content":"next","n":9007199254740993}`
	next := []byte(`{"model":"gpt-5","input":[{"role":"user","content":"你好"}, {"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}
		, ` + tail + `]}`)
	plan, err := PlanHTTPWSSessionTurn(next, "scope", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	var request map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plan.Payload, &request))
	require.Equal(t, "["+tail+"]", string(request["input"]))
}

func TestPlanHTTPWSSessionTurnEqualHistoryUsesEmptyDelta(t *testing.T) {
	first := []byte(`{"model":"gpt-5","instructions":"stable","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-1")
	history := []byte(`{"model":"gpt-5","instructions":"stable","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
	checkpoint.InputItemHashes = append([]string(nil), checkpoint.InputItemHashes...)

	plan, err := PlanHTTPWSSessionTurn(history, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "empty_history_delta", plan.Reason)
	require.Equal(t, "resp-1", plan.PreviousResponseID)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plan.Payload, &payload))
	require.Equal(t, "[]", string(payload["input"]))
	require.Equal(t, "\"resp-1\"", string(payload["previous_response_id"]))
}

func TestPlanHTTPWSSessionTurnEqualHistoryWithPendingToolDoesNotUseEmptyDelta(t *testing.T) {
	first := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hello"}]}`)
	plan, err := PlanHTTPWSSessionTurn(first, "scope-a", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(plan, "resp-1", json.RawMessage(`[{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]`))
	require.NoError(t, err)
	require.True(t, ok)
	history := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hello"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]}`)
	plan, err = PlanHTTPWSSessionTurn(history, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.Equal(t, "tool_output_provenance_missing", plan.Reason)
}

func TestPlanHTTPWSSessionTurnShapeOrScopeChangeKeepsFullHTTPBody(t *testing.T) {
	first := []byte(`{"model":"gpt-5","instructions":"stable","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-1")

	changed := []byte(`{"model":"gpt-5","instructions":"changed","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`)
	plan, err := PlanHTTPWSSessionTurn(changed, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.Equal(t, "request_shape_changed", plan.Reason)
	require.JSONEq(t, string(changed), string(plan.Payload))

	plan, err = PlanHTTPWSSessionTurn(changed, "scope-b", 7, &checkpoint)
	require.NoError(t, err)
	require.Equal(t, "scope_changed", plan.Reason)
	require.False(t, plan.Delta)
}

func TestPlanHTTPWSSessionTurnToolOutputRequiresProvenance(t *testing.T) {
	first := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"}]}`)
	initial, err := PlanHTTPWSSessionTurn(first, "scope-a", 7, nil)
	require.NoError(t, err)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(initial, "resp-1", json.RawMessage(`[{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]`))
	require.NoError(t, err)
	require.True(t, ok)
	withoutOutput := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"unknown","output":"bad"}]}`)
	plan, err := PlanHTTPWSSessionTurn(withoutOutput, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.Equal(t, "tool_output_provenance_missing", plan.Reason)

	withOutput := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hi"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call-1","output":"ok"}]}`)
	plan, err = PlanHTTPWSSessionTurn(withOutput, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
}

func TestPlanHTTPWSSessionTurnExplicitPreviousNeverDropsAnchor(t *testing.T) {
	first := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-1")
	request := []byte(`{"model":"gpt-5","previous_response_id":"resp-client","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`)
	plan, err := PlanHTTPWSSessionTurn(request, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.Equal(t, "explicit_previous_response", plan.Reason)
	require.False(t, plan.CheckpointReusable)
	require.Equal(t, "resp-client", stringValue(t, plan.Payload, "previous_response_id"))
}

func TestPlanHTTPWSSessionTurnThreeTurnToolContinuation(t *testing.T) {
	first := []byte(`{"model":"gpt-5","tools":[{"type":"function","name":"lookup"}],"input":[{"type":"message","role":"user","content":"hello"}]}`)
	plan, err := PlanHTTPWSSessionTurn(first, "scope-a", 7, nil)
	require.NoError(t, err)
	call := json.RawMessage(`[{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"}]`)
	checkpoint, ok, err := CompleteHTTPWSSessionTurn(plan, "resp-1", call)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, map[string]string{"call-1": "function_call_output"}, checkpoint.PendingToolCalls)

	second := []byte(`{"model":"gpt-5","tools":[{"type":"function","name":"lookup"}],"input":[{"type":"message","role":"user","content":"hello"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call-1","output":"result"}]}`)
	plan, err = PlanHTTPWSSessionTurn(second, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp-1", plan.PreviousResponseID)
	var payload map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(plan.Payload, &payload))
	var delta []json.RawMessage
	require.NoError(t, json.Unmarshal(payload["input"], &delta))
	require.Len(t, delta, 1)
	require.JSONEq(t, `{"type":"function_call_output","call_id":"call-1","output":"result"}`, string(delta[0]))

	answer := json.RawMessage(`[{"type":"message","role":"assistant","content":"answer"}]`)
	checkpoint, ok, err = CompleteHTTPWSSessionTurn(plan, "resp-2", answer)
	require.NoError(t, err)
	require.True(t, ok)
	third := []byte(`{"model":"gpt-5","tools":[{"type":"function","name":"lookup"}],"input":[{"type":"message","role":"user","content":"hello"},{"type":"function_call","call_id":"call-1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call-1","output":"result"},{"type":"message","role":"assistant","content":"answer"},{"type":"message","role":"user","content":"continue"}]}`)
	plan, err = PlanHTTPWSSessionTurn(third, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp-2", plan.PreviousResponseID)
}

func TestPlanHTTPWSSessionTurnExplicitDeltaAndNumberFidelity(t *testing.T) {
	first := []byte(`{"model":"gpt-5","input":[{"type":"message","role":"user","content":"hello","metadata":{"large":9007199254740993}}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-1")
	explicit := []byte(`{"model":"gpt-5","previous_response_id":"resp-1","input":[{"type":"message","role":"user","content":"next"}]}`)
	plan, err := PlanHTTPWSSessionTurn(explicit, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.False(t, plan.CheckpointReusable)
	require.Equal(t, string(explicit), string(plan.Payload))
	require.Empty(t, plan.NextCheckpoint.InputItemHashes)

	large, err := httpWSSessionDigest([]byte(`{"large":9007199254740993}`))
	require.NoError(t, err)
	other, err := httpWSSessionDigest([]byte(`{"large":9007199254740992}`))
	require.NoError(t, err)
	require.NotEqual(t, large, other)
}

func TestHTTPWSSessionItemDigestCanonicalReplayFields(t *testing.T) {
	for _, pair := range [][2]string{
		{`{"role":"user","content":"hello"}`, `{"type":"message","role":"user","content":"hello","id":null,"status":null}`},
		{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok","annotations":[]}]}`, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`},
		{`{"type":"function_call_output","call_id":"call-1","output":"ok","name":null,"namespace":null,"internal_chat_message_metadata_passthrough":{"turn_id":"one","create_time":1}}`, `{"type":"function_call_output","call_id":"call-1","output":"ok","internal_chat_message_metadata_passthrough":{"turn_id":"two","create_time":2}}`},
	} {
		left, leftEligible, err := httpWSSessionItemDigest(json.RawMessage(pair[0]))
		require.NoError(t, err)
		right, rightEligible, err := httpWSSessionItemDigest(json.RawMessage(pair[1]))
		require.NoError(t, err)
		require.True(t, leftEligible && rightEligible)
		require.Equal(t, left, right)
	}
	// Czc preserves actual item identity, text block kind, encrypted data and
	// late tool metadata. Keep those distinctions instead of guessing fidelity.
	for _, pair := range [][2]string{
		{`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`, `{"type":"message","role":"assistant","content":[{"type":"input_text","text":"ok"}]}`},
		{`{"type":"function_call_output","id":"one","call_id":"call-1","output":"ok"}`, `{"type":"function_call_output","id":"two","call_id":"call-1","output":"ok"}`},
		{`{"type":"function_call_output","call_id":"call-1","output":"ok"}`, `{"type":"function_call_output","call_id":"call-1","output":"ok","internal_chat_message_metadata_passthrough":{"executed_tool_calls":[{"name":"late"}]}}`},
		{`{"type":"compaction_summary","encrypted_content":"summary","opaque":{"kept":true}}`, `{"type":"compaction_summary","encrypted_content":"summary","opaque":{"kept":false}}`},
	} {
		left, _, err := httpWSSessionItemDigest(json.RawMessage(pair[0]))
		require.NoError(t, err)
		right, _, err := httpWSSessionItemDigest(json.RawMessage(pair[1]))
		require.NoError(t, err)
		require.NotEqual(t, left, right)
	}
}

func TestHTTPWSSessionPlannerBoundsAndReferences(t *testing.T) {
	for _, item := range []string{`{"type":"item_reference","id":"old"}`, `{"type":"compaction_trigger"}`, `{"type":"unknown","id":"old"}`} {
		body := []byte(`{"model":"gpt-5","input":[` + item + `]}`)
		plan, err := PlanHTTPWSSessionTurn(body, "scope-a", 7, nil)
		require.NoError(t, err)
		require.False(t, plan.Delta)
		require.False(t, plan.CheckpointReusable)
		require.Equal(t, "non_self_contained_input", plan.Reason)
		require.Empty(t, plan.NextCheckpoint.InputItemHashes)
		require.Empty(t, plan.NextCheckpoint.RequestFingerprint)
		require.Equal(t, body, plan.Payload)
	}
	items := make([]json.RawMessage, httpWSSessionMaxBaseline+1)
	for i := range items {
		items[i] = json.RawMessage(`{"type":"message","role":"user","content":"hello"}`)
	}
	body, err := json.Marshal(map[string]any{"model": "gpt-5", "input": items})
	require.NoError(t, err)
	plan, err := PlanHTTPWSSessionTurn(body, "scope-a", 7, nil)
	require.NoError(t, err)
	require.Equal(t, "baseline_too_large", plan.Reason)
	require.Nil(t, plan.NextCheckpoint.InputItemHashes)
	require.False(t, plan.CheckpointReusable)

	var payload map[string]any
	require.NoError(t, decodeOpenAIJSONUseNumber(body, &payload))
	attempt := openAIWSForwardAttempt{payload: payload, payloadJSON: body, sessionHash: "session", httpWSSessionScope: "scope-a"}
	lease := &openaiws.OpenAIWSConnLease{}
	require.NoError(t, attempt.prepareHTTPWSSessionTurn(lease))
	require.Equal(t, plan, *attempt.httpWSSessionPlan)
	attempt.previousResponseID = "resp_unverified"
	require.ErrorContains(t, attempt.prepareHTTPWSSessionTurn(lease), "continuation does not match")

	plan, err = PlanHTTPWSSessionTurn([]byte(`{"model":"gpt-5","input":[{"role":"user","content":"hello"}]}`), "", 7, nil)
	require.NoError(t, err)
	_, ok, err := CompleteHTTPWSSessionTurn(plan, "resp", json.RawMessage(`[]`))
	require.NoError(t, err)
	require.False(t, ok)
}

func TestHTTPWSSessionPlannerRecognizesDurableContinuationItems(t *testing.T) {
	items := []string{
		`{"type":"agent_message","author":"assistant","recipient":"user","content":[]}`,
		`{"type":"local_shell_call","call_id":"shell-1","action":{"type":"exec","command":["true"]}}`,
		`{"type":"tool_search_call","execution":"client","call_id":"search-1","arguments":{"query":"lookup"}}`,
		`{"type":"tool_search_output","execution":"client","call_id":"search-1","status":"completed","tools":[]}`,
		`{"type":"web_search_call","action":{"type":"search"}}`,
		`{"type":"image_generation_call","result":"img_1"}`,
		`{"type":"context_compaction","encrypted_content":"summary"}`,
		`{"type":"compaction_summary","encrypted_content":"summary"}`,
	}
	for _, item := range items {
		_, eligible, err := httpWSSessionItemDigest(json.RawMessage(item))
		require.NoError(t, err)
		require.True(t, eligible, item)
	}
	paired, err := httpWSSessionInputItems(json.RawMessage(`[{"type":"local_shell_call","call_id":"shell-1","action":{"type":"exec","command":["true"]}},{"type":"function_call_output","call_id":"shell-1","output":"done"}]`))
	require.NoError(t, err)
	require.True(t, httpWSSessionToolOutputsPaired(paired, nil))
}

func TestHTTPWSSessionToolPairTypeAndDuplicateValidation(t *testing.T) {
	pending := map[string]string{"call-1": "function_call_output"}
	for _, raw := range []string{
		`[{"type":"custom_tool_call_output","call_id":"call-1","output":"wrong type"}]`,
		`[{"type":"function_call_output","call_id":"call-1","output":null}]`,
		`[{"type":"function_call_output","call_id":"call-1","output":"one"},{"type":"function_call_output","call_id":"call-1","output":"two"}]`,
		`[{"type":"function_call","call_id":"call-1","arguments":"{}"}]`,
		`[{"type":"message","role":"user","content":"missing output"}]`,
	} {
		items, err := httpWSSessionInputItems(json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, httpWSSessionToolOutputsPaired(items, pending), raw)
	}
	items, err := httpWSSessionInputItems(json.RawMessage(`[{"type":"function_call_output","call_id":"call-1","output":"ok"}]`))
	require.NoError(t, err)
	require.True(t, httpWSSessionToolOutputsPaired(items, pending))
	initial, err := PlanHTTPWSSessionTurn([]byte(`{"model":"gpt-5","input":[]}`), "scope", 7, nil)
	require.NoError(t, err)
	require.True(t, initial.CheckpointReusable)
	_, valid, err := CompleteHTTPWSSessionTurn(initial, "resp-1", json.RawMessage(`[{"type":"function_call","call_id":"same"},{"type":"custom_tool_call","call_id":"same"}]`))
	require.NoError(t, err)
	require.False(t, valid)
}

func TestHTTPWSSessionToolPairExecNotificationsRequireNativeCall(t *testing.T) {
	for _, test := range []struct {
		name   string
		call   string
		output string
		paired bool
	}{
		{
			name:   "native functions exec notification",
			call:   `{"type":"custom_tool_call","call_id":"exec-1","name":"exec","namespace":"functions","input":"echo hi"}`,
			output: `{"type":"custom_tool_call_output","call_id":"exec-1","name":"exec","output":"progress"}`,
			paired: false,
		},
		{
			name:   "vendor exec remains ordinary output",
			call:   `{"type":"custom_tool_call","call_id":"exec-2","name":"exec","namespace":"vendor","input":"echo hi"}`,
			output: `{"type":"custom_tool_call_output","call_id":"exec-2","name":"exec","namespace":"vendor","output":"done"}`,
			paired: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			items, err := httpWSSessionInputItems(json.RawMessage(`[` + test.call + `,` + test.output + `]`))
			require.NoError(t, err)
			require.Equal(t, test.paired, httpWSSessionToolOutputsPaired(items, nil))
		})
	}
}

func TestHTTPWSSessionToolSearchPairingUsesExactOutputType(t *testing.T) {
	clientItems, err := httpWSSessionInputItems(json.RawMessage(`[{"type":"tool_search_call","execution":"client","call_id":"search-1","arguments":{"query":"lookup"}},{"type":"tool_search_output","execution":"client","call_id":"search-1","status":"completed","tools":[]}]`))
	require.NoError(t, err)
	require.True(t, httpWSSessionToolOutputsPaired(clientItems, nil))
	initial, err := PlanHTTPWSSessionTurn([]byte(`{"model":"gpt-5","input":[]}`), "scope", 7, nil)
	require.NoError(t, err)
	checkpoint, valid, err := CompleteHTTPWSSessionTurn(initial, "resp-1", clientItems[0])
	require.NoError(t, err)
	require.True(t, valid)
	require.Equal(t, map[string]string{"search-1": "tool_search_output"}, checkpoint.PendingToolCalls)

	serverItems, err := httpWSSessionInputItems(json.RawMessage(`[{"type":"tool_search_call","execution":"server","arguments":null}]`))
	require.NoError(t, err)
	require.True(t, httpWSSessionToolOutputsPaired(serverItems, nil))
}

func stringValue(t *testing.T, payload []byte, key string) string {
	t.Helper()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &object))
	var value string
	require.NoError(t, json.Unmarshal(object[key], &value))
	return value
}
