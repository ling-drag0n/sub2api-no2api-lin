package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func siwcForwardFixture(passthrough bool) (*OpenAIGatewayService, *domain.Account, *testutil.HttpUpstreamRecorder) {
	const sse = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_siwc\",\"object\":\"response\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":16}}}\n\n"
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(sse)),
	}}
	account := &domain.Account{
		ID: 5151, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"auth_mode": "siwc", "access_token": "fixture-token"},
		Extra:       map[string]any{"openai_passthrough": passthrough},
	}
	return newOpenAIImageGenerationControlTestService(upstream), account, upstream
}

const siwcReplayItems = `[
	{"type":"message","id":"msg_client","role":"user","content":"hello"},
	{"type":"function_call","id":"fc_item","call_id":"call_x","name":"lookup","arguments":{"n":9007199254740993}},
	{"type":"function_call","call_id":"fc_x","name":"other","arguments":"{}"},
	{"type":"function_call_output","id":"fco_client","call_id":"fc_x","output":"two"},
	{"type":"function_call_output","call_id":"call_x","output":"one"},
	{"type":"input_image","image_url":"data:image/png;base64,fixture","detail":"high"},
	{"type":"reasoning","id":"rs_old","encrypted_content":"opaque","summary":[]}
]`

func requireSIWCReplay(t *testing.T, body []byte) {
	t.Helper()
	for _, path := range []string{"input.0.id", "input.1.id", "input.3.id", "input.6.id", "prompt_cache_options"} {
		require.False(t, gjson.GetBytes(body, path).Exists(), path)
	}
	require.Equal(t, `{"n":9007199254740993}`, gjson.GetBytes(body, "input.1.arguments").Str)
	for i, id := range []string{"call_x", "fc_x", "fc_x", "call_x"} {
		require.Equal(t, id, gjson.GetBytes(body, fmt.Sprintf("input.%d.call_id", i+1)).Str)
	}
	require.Equal(t, "user", gjson.GetBytes(body, "input.5.role").Str)
	require.Equal(t, "data:image/png;base64,fixture", gjson.GetBytes(body, "input.5.content.0.image_url").Str)
	require.Equal(t, "high", gjson.GetBytes(body, "input.5.content.0.detail").Str)
	require.Equal(t, "opaque", gjson.GetBytes(body, "input.6.encrypted_content").Str)
}

func TestSIWCReplayHTTP(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%v/stream=%v", passthrough, stream), func(t *testing.T) {
				svc, account, upstream := siwcForwardFixture(passthrough)
				svc.cfg.Gateway.CodexImageGenerationBridgeEnabled = true
				c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","instructions":"fixture","prompt_cache_options":{},"stream":%v,"input":%s}`, stream, siwcReplayItems))
				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.Equal(t, stream, result.Stream)
				require.Equal(t, 5, result.Usage.InputTokens)
				requireSIWCReplay(t, upstream.LastBody)
				require.False(t, gjson.GetBytes(upstream.LastBody, `tools.#(type=="image_generation")`).Exists())
				require.False(t, gjson.GetBytes(upstream.LastBody, "tool_choice").Exists())
				require.NotContains(t, gjson.GetBytes(upstream.LastBody, "instructions").Str, "image_generation")
			})
		}
	}
}

func TestSIWCReplayWS(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	session := &openAIWSIngressSession{ctx: context.Background(), c: c, account: account, service: svc, originalModel: "gpt-5.4"}
	frame := []byte(`{"type":"response.create","model":"gpt-5.4","prompt_cache_options":{},"input":` + siwcReplayItems + `}`)
	parsed, err := session.parseClientPayload(1, frame)
	require.NoError(t, err)
	requireSIWCReplay(t, parsed.payloadRaw)
	first, _, err := preparePassthroughFirstFrame(c, account, frame, nil)
	require.NoError(t, err)
	requireSIWCReplay(t, first)

	require.NoError(t, session.siwcSearch.write([]byte(`{"type":"response.completed","response":{"id":"resp_previous","status":"completed","output":[]}}`), func([]byte) error { return nil }))
	delta := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_previous","input":[{"type":"function_call_output","call_id":"call_remote","output":"ok"},{"type":"item_reference","id":"msg_remote"}]}`)
	parsed, err = session.parseClientPayload(2, delta)
	require.NoError(t, err)
	require.Equal(t, "resp_previous", gjson.GetBytes(parsed.payloadRaw, "previous_response_id").Str)
	require.Equal(t, "msg_remote", gjson.GetBytes(parsed.payloadRaw, "input.1.id").Str)
	require.Equal(t, "call_remote", gjson.GetBytes(parsed.payloadRaw, "input.0.call_id").Str)
}

func TestSIWCWSContinuationNeedsAnchor(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	session := &openAIWSIngressSession{ctx: context.Background(), c: c, account: account, service: svc, storeDisabled: true}
	frame := []byte(`{"type":"response.create","model":"gpt-5.4","input":[{"type":"function_call_output","call_id":"call_a","output":"ok"}]}`)
	_, _, err := preparePassthroughFirstFrame(c, account, frame, nil)
	require.ErrorContains(t, err, "input[0].call_id")
	_, err = session.parseClientPayload(2, append([]byte(`{"previous_response_id":123,`), frame[1:]...))
	require.ErrorContains(t, err, "previous_response_id")
	_, err = session.parseClientPayload(2, frame)
	require.ErrorContains(t, err, "input[0].call_id", "turn index alone is not proof of a completed response")
	require.NoError(t, session.siwcSearch.write([]byte(`{"type":"response.completed","response":{"id":"resp_prev","status":"completed","output":[]}}`), func([]byte) error { return nil }))
	parsed, err := session.parseClientPayload(2, frame)
	require.NoError(t, err, "a delivered terminal allows the pool to infer its own previous ID")
	pooled := &openAIWSIngressPooledSession{openAIWSIngressSession: session, current: parsed, turn: 2}
	_, err = pooled.prepareTurn()
	require.ErrorContains(t, err, "input[0].call_id")
	pooled.previous = openAIWSIngressCompletedTurn{responseID: "resp_prev", payload: []byte(`{"model":"gpt-5.4"}`)}
	turn, err := pooled.prepareTurn()
	require.NoError(t, err)
	require.Equal(t, "resp_prev", turn.previousResponseID)
}

func TestSIWCInvalidHistoryStopsBeforeDispatch(t *testing.T) {
	const call = `{"type":"function_call","name":"inspect","call_id":"private_id","arguments":"{}"}`
	const result = `{"type":"function_call_output","call_id":"private_id","output":"private_result"}`
	for _, tt := range []struct{ name, input, param string }{
		{"orphan", result, "input[0].call_id"},
		{"wrong family", call + `,{"type":"custom_tool_call_output","call_id":"private_id","output":"private_result"}`, "input[1].call_id"},
		{"duplicate call", call + "," + call, "input[1].call_id"},
		{"conflicting output", call + "," + result + "," + strings.Replace(result, "private_result", "private_other", 1), "input[2].call_id"},
		{"conflict after Chat expansion and replay", `{"role":"assistant","content":"checking","tool_calls":[{"type":"function","id":"private_id","function":{"name":"inspect","arguments":"{}"}}]},` +
			result + "," + result + "," + strings.Replace(result, "private_result", "private_other", 1), "input[3].call_id"},
		{"orphan after parallel Chat calls", `{"role":"user","content":"check"},{"role":"assistant","tool_calls":[
			{"type":"function","id":"call_a","function":{"name":"a","arguments":"{}"}},
			{"type":"function","id":"call_b","function":{"name":"b","arguments":"{}"}}]},` + result, "input[2].call_id"},
		{"missing ID", `{"type":"function_call","id":"fc_private_id","name":"a","arguments":"{}"}`, "input[0].call_id"},
		{"legacy tool ID", `{"type":"tool_call","id":"fc_private_id","name":"a","arguments":"{}"}`, "input[0].type"},
		{"local shell ID", `{"type":"local_shell_call","id":"fc_private_id","action":{"type":"exec","command":["pwd"]}}`, "input[0].type"},
		{"MCP call ID", `{"type":"mcp_tool_call","id":"fc_private_id","name":"inspect"}`, "input[0].type"},
		{"MCP result ID", `{"type":"mcp_tool_call_output","id":"fc_private_id","output":"private_result"}`, "input[0].type"},
		{"duplicate key", `{"type":"function_call","call_id":"x","call_id":"private_id"}`, "input"},
		{"invalid item type", `{"id":"msg_x","role":"user","content":"ok"},{"id":"msg_x","type":42}`, "input[1].type"},
		{"missing MCP result", `{"type":"mcp_tool_call","call_id":"a","name":"lookup","arguments":"{}"},{"type":"mcp_tool_call_output","call_id":"a"}`, "input[0].type"},
		{"missing search result", `{"type":"tool_search_call","execution":"client","call_id":"a"},{"type":"tool_search_output","call_id":"a"}`, "input[1].tools"},
		{"missing function name", `{"type":"function_call","call_id":"private_id","arguments":"{}"}`, "input[0].name"},
		{"missing arguments", `{"type":"function_call","call_id":"private_id","name":"lookup"}`, "input[0].arguments"},
		{"missing output", call + `,{"type":"function_call_output","call_id":"private_id"}`, "input[1].output"},
		{"conflicting alias", call + `,{"type":"function_call_output","call_id":"private_id","tool_call_id":"other","output":"ok"}`, "input[1].call_id"},
		{"ambiguous reference", `{"role":"user","id":"msg_x","content":"a"},{"role":"user","id":"msg_x","content":"b"},{"id":"msg_x"}`, "input[2].id"},
		{"removed reference", `{"type":"configuration_update","id":"cfg_1"},{"id":"cfg_1"}`, "input[1].id"},
		{"alias without ID", `{"type":"function_call_output","name":"lookup","tool_call_id":"private_id","output":"ok"}`, "input[0].call_id"},
		{"search mismatch", `{"type":"tool_search_call","execution":"client","call_id":"a"},{"type":"tool_search_output","execution":"client","call_id":"b","tools":[]}`, "input[1].call_id"},
		{"unknown reference", `{"type":"item_reference","id":"msg_private_id"}`, "input[0].id"},
		{"invalid content text", `{"role":"user","content":[{"type":"input_text","text":42}]}`, "input[0].content[0]"},
		{"opaque agent content", `{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"private_blob"}]}`, "input[0]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","instructions":"fixture","input":[` + tt.input + `]}`)
			_, wsAccount, _ := siwcForwardFixture(false)
			_, wsErr := prepareSIWCWSInput(wsAccount, body, false)
			require.ErrorContains(t, wsErr, tt.param)
			require.NotContains(t, wsErr.Error(), "private_")
			for _, passthrough := range []bool{false, true} {
				svc, account, upstream := siwcForwardFixture(passthrough)
				c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				_, err := svc.Forward(context.Background(), c, account, body)
				require.Error(t, err)
				require.Nil(t, upstream.LastReq)
				require.Equal(t, http.StatusBadRequest, recorder.Code)
				require.Equal(t, "invalid_request_error", gjson.GetBytes(recorder.Body.Bytes(), "error.type").Str)
				require.Equal(t, tt.param, gjson.GetBytes(recorder.Body.Bytes(), "error.param").Str)
				require.NotEmpty(t, gjson.GetBytes(recorder.Body.Bytes(), "error.code").Str)
				require.True(t, ops.IsClientRequestError(c))
				require.NotContains(t, recorder.Body.String()+err.Error(), "private_")
			}
		})
	}
}

func TestSIWCReplayWSRejectsDuplicateResults(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	session := &openAIWSIngressSession{ctx: context.Background(), c: c, account: account, service: svc, originalModel: "gpt-5.4"}
	require.NoError(t, session.siwcSearch.write([]byte(`{"type":"response.completed","response":{"id":"resp_prev","status":"completed","output":[]}}`), func([]byte) error { return nil }))
	frame := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_prev","input":[{"type":"custom_tool_call_output","call_id":"private_id","output":"a"},{"type":"custom_tool_call_output","call_id":"private_id","output":"b"}]}`)
	_, err := session.parseClientPayload(2, frame)
	var closeErr *openaiws.OpenAIWSClientCloseError
	require.ErrorAs(t, err, &closeErr)
	require.Contains(t, closeErr.Reason(), "input[1].call_id")
	require.NotContains(t, closeErr.Error(), "private_id")
}

func TestSIWCContinuationRejectsAmbiguousLocalItems(t *testing.T) {
	for _, tc := range []struct{ body, param string }{
		{`{"input":[],"input":"hello"}`, "input"},
		{`{"input":false}`, "input"},
		{`{"input":[{"role":"user","id":"msg_a","content":"a"},{"role":"assistant","id":"msg_a","content":"b"},{"id":"msg_a"}]}`, "input[2].id"},
		{`{"input":[{"type":"item_reference","id":"msg_a"},{"type":"message","role":"user","id":"msg_a","content":"b"}]}`, "input[1].id"},
	} {
		_, issue := prepareSIWCInput([]byte(tc.body), true)
		require.NotNil(t, issue)
		require.Equal(t, tc.param, issue.param)
	}
}

func TestSIWCIndependentNotificationAndIDCollision(t *testing.T) {
	notification := []byte(`{"input":[{"type":"function_call_output","name":"create_thread","output":"task"}]}`)
	prepared, issue := prepareSIWCInput(notification, false)
	require.Nil(t, issue)
	require.Equal(t, notification, prepared)

	id := "call_" + strings.Repeat("x", openAIResponsesIDMaxLength)
	short := sanitizeOpenAIResponsesCallID(id)
	body := []byte(fmt.Sprintf(`{"input":[
		{"type":"function_call","call_id":%q,"name":"first","arguments":"{}"},
		{"type":"function_call","call_id":%q,"name":"second","arguments":"{}"}]}`, id, short))
	_, issue = prepareSIWCInput(body, false)
	require.NotNil(t, issue)
	require.Equal(t, "input[1].call_id", issue.param)
}

func TestSIWCLongToolReferenceSurvivesPreflightForSharedSanitizer(t *testing.T) {
	longID := "srvtoolu_" + strings.Repeat("x", 69)
	body := []byte(fmt.Sprintf(`{"input":[{"type":"function_call","id":%q,"call_id":%q,"name":"lookup","arguments":"{}"},{"type":"item_reference","id":%q}]}`, longID, longID, longID))
	prepared, issue := prepareSIWCInput(body, false)
	require.Nil(t, issue)
	// The preflight must not reject this pair before the common deterministic
	// ID sanitizer gets a chance to compact both sides.
	sanitized, _, err := sanitizeOpenAIResponsesInputIDs(prepared, true)
	require.NoError(t, err)
	require.Equal(t, sanitizeOpenAIResponsesCallID(longID), gjson.GetBytes(sanitized, `input.0.call_id`).String())
	require.Equal(t, sanitizeOpenAIResponsesCallID(longID), gjson.GetBytes(sanitized, `input.1.id`).String())
}

func TestSIWCCompactRejectedBeforeDispatch(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%v", passthrough), func(t *testing.T) {
			svc, account, upstream := siwcForwardFixture(passthrough)
			c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			c.Request.URL.Path = "/v1/responses/compact"
			body := []byte(`{"model":"gpt-5.4","input":"summarize"}`)
			_, err := svc.Forward(context.Background(), c, account, body)
			var problem *siwcInputError
			require.ErrorAs(t, err, &problem)
			require.Equal(t, "unsupported_endpoint", problem.code)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Empty(t, upstream.Requests)
		})
	}
}

func TestSIWCChatKeepsDistinctParallelIDs(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","messages":[
		{"role":"user","content":"lookup"},
		{"role":"assistant","tool_calls":[
			{"type":"function","id":"call_x","function":{"name":"lookup","arguments":"{}"}},
			{"type":"function","id":"fc_x","function":{"name":"other","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"fc_x","content":"second"},
		{"role":"tool","tool_call_id":"call_x","content":"first"}]}`)
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	c.Request.URL.Path = "/v1/chat/completions"
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.JSONEq(t, `["call_x","fc_x","fc_x","call_x"]`, gjson.GetBytes(upstream.LastBody, "input.#.call_id").Raw)
}

func TestSIWCReplayDuplicateAtInput45(t *testing.T) {
	const call = `{"type":"function_call","call_id":"call_a","name":"lookup","arguments":"{}"}`
	const out = `{"type":"function_call_output","call_id":"call_a","output":"ok"}`
	prefix := strings.Repeat(`{"type":"message","role":"user","content":"hello"},`, 43)
	input := prefix + call + "," + out + "," + out
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			svc, account, upstream := siwcForwardFixture(passthrough)
			c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%t,"input":[%s]}`, stream, input))
			result, err := svc.Forward(t.Context(), c, account, body)
			require.NoError(t, err)
			require.Equal(t, stream, result.Stream)
			require.Len(t, upstream.Requests, 1)
			require.Len(t, gjson.GetBytes(upstream.LastBody, "input").Array(), 45)
			require.JSONEq(t, `["function_call","function_call_output"]`, gjson.GetBytes(upstream.LastBody, `input.#(call_id=="call_a")#.type`).Raw)
		}
	}

	_, account, _ := siwcForwardFixture(false)
	frame := []byte(`{"type":"response.create","model":"gpt-5.4","input":[` + input + `]}`)
	got, err := prepareSIWCWSInput(account, frame, false)
	require.NoError(t, err)
	require.Len(t, gjson.GetBytes(got, "input").Array(), 45)
	require.JSONEq(t, `["call_a","call_a"]`, gjson.GetBytes(got, "input.#.call_id").Raw)
}

func TestSIWCReplayKeepsCustomCallReferencesAndLaterErrors(t *testing.T) {
	const call = `{"type":"custom_tool_call","id":"fc_item","call_id":"call_x","name":"edit","input":"patch"}`
	const ref = `{"type":"item_reference","id":"fc_item"}`
	const out = `{"type":"custom_tool_call_output","call_id":"call_x","output":"done"}`
	const msg = `{"type":"message","role":"user","content":"next"}`
	history := strings.Join([]string{call, ref, call, out, out, msg}, ",")
	prepared, issue := prepareSIWCInput([]byte(`{"input":[`+history+`]}`), false)
	require.Nil(t, issue)
	require.Equal(t, `{"input":[`+strings.Join([]string{call, ref, out, msg}, ",")+`]}`, string(prepared))

	_, issue = prepareSIWCInput([]byte(`{"input":[`+history+`,{"type":"function_call_output","call_id":"lost","output":"x"}]}`), false)
	require.NotNil(t, issue)
	require.Equal(t, "input[6].call_id", issue.param)
}

func TestSIWCReplayReportsFirstConflictingItem(t *testing.T) {
	const call = `{"type":"function_call","call_id":"private_x","name":"read","arguments":"{}"}`
	const out = `{"type":"function_call_output","call_id":"private_x","output":"private_a"}`
	conflict := strings.Replace(out, "private_a", "private_b", 1)
	other := strings.Replace(call, "read", "write", 1)
	for _, tc := range []struct {
		name   string
		items  []string
		index  int
		reason string
	}{
		{"after equal output", []string{call, out, out, conflict}, 3, "repeated tool result"},
		{"after equal call", []string{call, out, call, conflict}, 3, "repeated tool result"},
		{"changed call", []string{call, out, out, other, out}, 3, "repeated tool call"},
		{"trailing call", []string{call, out, call, out, call}, 4, "repeated tool call"},
		{"missing output", []string{call, out, out, call, call}, 3, "repeated tool call"},
		{"parallel", []string{call, strings.Replace(call, "_x", "_y", 1), out, call,
			strings.Replace(out, "_x", "_y", 1), conflict}, 5, "repeated tool result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"input":[` + strings.Join(tc.items, ",") + `]}`)
			_, issue := prepareSIWCInput(body, false)
			require.NotNil(t, issue)
			require.Equal(t, "invalid_tool_pair", issue.code)
			require.Equal(t, fmt.Sprintf("input[%d].call_id", tc.index), issue.param)
			require.Contains(t, issue.hint, tc.reason)
			require.NotContains(t, issue.Error(), "private_")
		})
	}
}

func TestSIWCEquivalentHistoricalToolPairDedup(t *testing.T) {
	call := `{"type":"function_call","call_id":"call_dup","name":"lookup","arguments":"{}"}`
	out := `{"type":"function_call_output","call_id":"call_dup","output":"ok"}`
	for name, items := range map[string][]string{
		"full pair":        {call, out, call, out},
		"repeated call":    {call, call, out},
		"interleaved":      {call, call, out, out},
		"repeated result":  {call, out, out},
		"multiple calls":   {call, call, call, out, out, call, call, out},
		"reordered fields": {call, out, `{"arguments":"{}", "name":"lookup","type":"function_call","call_id":"call_dup"}`, `{"call_id":"call_dup","output":"ok","type":"function_call_output"}`},
	} {
		t.Run(name, func(t *testing.T) {
			body := []byte(`{"input":[` + strings.Join(items, ",") + `]}`)
			prepared, issue := prepareSIWCInput(body, false)
			require.Nil(t, issue)
			require.Equal(t, `{"input":[`+call+","+out+`]}`, string(prepared))
		})
	}

	for _, invalid := range []struct {
		name string
		body []byte
	}{
		{"output_before_call", []byte(`{"input":[` + out + `,` + call + `,` + out + `]}`)},
		{"incomplete_result", []byte(`{"input":[` + call + `,` + call + `,{"type":"function_call_output","call_id":"call_dup","status":"incomplete","output":"partial"}]}`)},
		{"different_result", []byte(`{"input":[` + call + `,` + out + `,` + call + `,` + strings.Replace(out, "ok", "changed", 1) + `]}`)},
		{"unmatched_repeat", []byte(`{"input":[` + call + `,` + out + `,` + call + `,` + out + `,` + call + `]}`)},
		{"different_family", []byte(`{"input":[` + call + `,` + out + `,` + strings.ReplaceAll(call+","+out, "function_call", "custom_tool_call") + `]}`)},
		{"different_call_body", []byte(`{"input":[` + call + `,` + out + `,{"type":"function_call","call_id":"call_dup","name":"other","arguments":"{}"},` + out + `]}`)},
		{"result_only_continuation", []byte(`{"input":[` + out + `,` + out + `]}`)},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			_, issue := prepareSIWCInput(invalid.body, true)
			require.NotNil(t, issue)
			require.Equal(t, "invalid_tool_pair", issue.code)
		})
	}
}

func TestSIWCEquivalentHistoricalToolPairDedupPreservesParallelOrderAndLongIDs(t *testing.T) {
	longID := "call_" + strings.Repeat("x", 82)
	callA := `{"type":"function_call","call_id":"call_a","name":"a","arguments":"{}"}`
	callB := fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":"b","arguments":"{}"}`, longID)
	outA := `{"type":"function_call_output","call_id":"call_a","output":"a"}`
	outB := fmt.Sprintf(`{"type":"function_call_output","call_id":%q,"output":"b"}`, longID)
	body := []byte(`{"input":[` + callA + `,` + callB + `,` + outB + `,` + outA + `,` + callA + `,` + outA + `,` + callB + `,` + outB + `]}`)
	prepared, issue := prepareSIWCInput(body, false)
	require.Nil(t, issue)
	require.Len(t, gjson.GetBytes(prepared, "input").Array(), 4)
	require.Equal(t, "call_a", gjson.GetBytes(prepared, "input.0.call_id").String())
	require.Equal(t, longID, gjson.GetBytes(prepared, "input.1.call_id").String())
	require.Equal(t, longID, gjson.GetBytes(prepared, "input.2.call_id").String())
	require.Equal(t, "call_a", gjson.GetBytes(prepared, "input.3.call_id").String())
}

func TestSIWCEquivalentHistoricalToolPairDedupHTTPAndWS(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":[` +
		strings.Repeat(`{"type":"message","role":"user","content":"hello"},`, 275) +
		`{"type":"function_call","call_id":"call_http","name":"lookup","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_http","output":"ok"},` +
		`{"type":"function_call","call_id":"call_http","name":"lookup","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_http","output":"ok"}]}`)
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	_, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.Len(t, upstream.Requests, 1)
	require.Len(t, gjson.GetBytes(upstream.LastBody, "input").Array(), 277)
	require.JSONEq(t, `["call_http","call_http"]`, gjson.GetBytes(upstream.LastBody, "input.#.call_id").Raw)

	wsPrepared, wsErr := prepareSIWCWSInput(account, append([]byte(`{"type":"response.create",`), body[1:]...), false)
	require.NoError(t, wsErr)
	require.Len(t, gjson.GetBytes(wsPrepared, "input").Array(), 277)
}

func TestSIWCChatCompactsOverlongToolCallIDsAndPreservesShortIDs(t *testing.T) {
	longID := "call_" + strings.Repeat("x", 82)
	expectedLongID := sanitizeOpenAIResponsesCallID(longID)
	require.Len(t, expectedLongID, openAIResponsesIDMaxLength)
	body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","messages":[
		{"role":"user","content":"lookup"},
		{"role":"assistant","tool_calls":[
			{"type":"function","id":%q,"function":{"name":"lookup","arguments":"{}"}},
			{"type":"function","id":"call_short","function":{"name":"other","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"call_short","content":"second"},
		{"role":"tool","tool_call_id":%q,"content":"first"}]}`, longID, longID))
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	c.Request.URL.Path = "/v1/chat/completions"
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.JSONEq(t, fmt.Sprintf(`[%q,%q,%q,%q]`, expectedLongID, "call_short", "call_short", expectedLongID), gjson.GetBytes(upstream.LastBody, "input.#.call_id").Raw)
}

func TestSIWCResponsesCompactsToolPairWithoutChangingItemReference(t *testing.T) {
	id := "call_" + strings.Repeat("x", 82)
	body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","input":[
		{"type":"function_call","id":"fc_item","call_id":%q,"name":"lookup","arguments":"{}"},
		{"type":"item_reference","id":"fc_item"},
		{"type":"function_call_output","call_id":%q,"output":"done"}]}`, id, id))
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	_, err := svc.Forward(t.Context(), c, account, body)
	require.NoError(t, err)
	for _, path := range []string{"input.0.call_id", "input.2.call_id"} {
		require.Equal(t, sanitizeOpenAIResponsesCallID(id), gjson.GetBytes(upstream.LastBody, path).Str)
	}
	require.JSONEq(t, `["fc_item","fc_item"]`, gjson.GetBytes(upstream.LastBody, "input.#.id").Raw)
}

func TestSIWCChatResponsesShapePreflight(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	c.Request.URL.Path = "/v1/chat/completions"
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account,
		[]byte(`{"model":"gpt-5.4","input":[{"type":"function_call_output","call_id":"orphan","output":"ok"}]}`), "", "")
	require.ErrorContains(t, err, "input[0].call_id")
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Empty(t, upstream.Requests)
	require.True(t, ops.IsClientRequestError(c))
}

func TestSIWCLocalReferenceAndToolSearch(t *testing.T) {
	for _, input := range []string{
		`[{"type":"message","role":"user","id":"msg_x","content":"hello"},{"id":"msg_x"}]`,
		`[{"type":"tool_search_call","execution":"client","call_id":"call_1","arguments":{}},{"type":"tool_search_output","execution":"client","call_id":"call_1","tools":[]}]`,
		`[{"type":"tool_search_call","execution":"client","call_id":"call_1","arguments":{}},{"type":"tool_search_output","call_id":"call_1","output":{"groups":[]}}]`,
		`[{"type":"tool_search_call","execution":"server","arguments":{}},{"type":"tool_search_output","execution":"server","tools":[]}]`,
	} {
		for _, passthrough := range []bool{false, true} {
			svc, account, upstream := siwcForwardFixture(passthrough)
			c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":`+input+`}`))
			require.NoError(t, err)
			sent := gjson.GetBytes(upstream.LastBody, "input")
			if sent.Get("0.type").Str == "message" {
				require.Equal(t, "msg_x", sent.Get("0.id").Str)
				require.Equal(t, "msg_x", sent.Get("1.id").Str)
				require.Equal(t, "item_reference", sent.Get("1.type").Str)
			} else {
				require.JSONEq(t, input, sent.Raw)
			}
		}
	}
}

func TestSIWCNativeHistoryPreservesOriginalFields(t *testing.T) {
	const body = `{"input":[
		{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}],"n":9007199254740993},
		{"type":"web_search_call","id":"ws_native","action":{"type":"search","query":"fixture"}},
		{"type":"programmatic_tool_call","id":"pc_native","content":[{"type":"native_only"}]},
		{"type":"programmatic_tool_call_output","output":{"n":9007199254740993}},
		{"type":"reasoning","encrypted_content":"opaque","content":[{"type":"native_only"}]},
		{"type":"compaction","encrypted_content":"opaque"},
		{"type":"compaction_summary","encrypted_content":"opaque"}
	],"extension":{"n":9007199254740993}}`
	input := []byte(body)
	prepared, issue := prepareSIWCInput(input, false)
	require.Nil(t, issue)
	require.Equal(t, body, string(prepared))
}

func TestSIWCMessageContentNormalization(t *testing.T) {
	const body = `{"input":[
		{"role":"system","content":[{"type":"text","text":"rules","n":9007199254740993}]},
		{"role":"user","content":[{"type":"text","text":"hello"},{"type":"input_image","image_url":"data:fixture","detail":"high"}]},
		{"role":"assistant","content":[{"type":"text","text":"answer"},{"type":"refusal","refusal":"fixture"}]},
		{"type":"function_call","call_id":"call_x","name":"lookup","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_x","output":[{"type":"text","text":"result"}]}
	],"extension":{"n":9007199254740993}}`
	input := []byte(body)
	prepared, issue := prepareSIWCInput(input, false)
	require.Nil(t, issue)
	require.Equal(t, "developer", gjson.GetBytes(prepared, "input.0.role").Str)
	require.Equal(t, "input_text", gjson.GetBytes(prepared, "input.0.content.0.type").Str)
	require.Equal(t, "9007199254740993", gjson.GetBytes(prepared, "input.0.content.0.n").Raw)
	require.Equal(t, "input_text", gjson.GetBytes(prepared, "input.1.content.0.type").Str)
	require.Equal(t, "high", gjson.GetBytes(prepared, "input.1.content.1.detail").Str)
	require.Equal(t, "output_text", gjson.GetBytes(prepared, "input.2.content.0.type").Str)
	require.Equal(t, "refusal", gjson.GetBytes(prepared, "input.2.content.1.type").Str)
	require.Equal(t, "input_text", gjson.GetBytes(prepared, "input.4.output.0.type").Str)
	require.Equal(t, "9007199254740993", gjson.GetBytes(prepared, "extension.n").Raw)
	require.Equal(t, body, string(input))
}

func TestSIWCMessageContentRejectsInvalidStructure(t *testing.T) {
	for _, tt := range []struct{ name, item, param, code string }{
		{"missing role", `{"type":"message","content":"fixture"}`, "input[0].role", "invalid_message"},
		{"invalid role", `{"role":42,"content":"fixture"}`, "input[0].role", "invalid_message"},
		{"missing content", `{"role":"user"}`, "input[0].content", "invalid_content"},
		{"object content", `{"role":"user","content":{"type":"text","text":"fixture"}}`, "input[0].content", "invalid_content"},
		{"scalar part", `{"role":"user","content":["private_text"]}`, "input[0].content[0]", "invalid_content"},
		{"missing text", `{"role":"user","content":[{"type":"input_text"}]}`, "input[0].content[0]", "invalid_content"},
		{"numeric text", `{"type":"output_text","text":42}`, "input[0]", "invalid_content"},
		{"user refusal", `{"role":"user","content":[{"type":"refusal","refusal":"private_text"}]}`, "input[0].content[0]", "invalid_content"},
		{"encrypted content", `{"role":"user","content":[{"type":"encrypted_content","encrypted_content":"private_blob"}]}`, "input[0].content[0]", "opaque_history"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, issue := prepareSIWCInput([]byte(`{"input":[`+tt.item+`]}`), false)
			require.NotNil(t, issue)
			require.Equal(t, tt.param, issue.param)
			require.Equal(t, tt.code, issue.code)
			require.NotContains(t, issue.Error(), "private_")
		})
	}
}
