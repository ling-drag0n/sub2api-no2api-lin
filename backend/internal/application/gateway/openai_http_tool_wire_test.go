//go:build unit

package gateway

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func withHTTPToolWireGuard(ids []string, restored bool) context.Context {
	return context.WithValue(context.Background(), httpToolWireKey{}, &httpToolWireGuard{
		ids:      ids,
		restored: restored,
	})
}

func requireContinuationStatus(t *testing.T, err error, status int) {
	t.Helper()
	require.Error(t, err)
	var terminal *CodexContinuationTerminalError
	require.ErrorAs(t, err, &terminal)
	require.Equal(t, status, terminal.HTTPStatus)
}

func TestPrepareInlineHTTPToolInputRepeatedHistory(t *testing.T) {
	const pair = `{"type":"function_call","call_id":"call_a","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_a","output":{"count":9007199254740993}}`
	body := []byte(`{"input":[` + pair + "," + pair + `]}`)
	out, ids, problem := prepareInlineHTTPToolInput(body)
	require.Empty(t, problem)
	require.Equal(t, []string{"call_a"}, ids)
	require.Equal(t, "["+pair+"]", gjson.GetBytes(out, "input").Raw)
}

func TestPrepareInlineHTTPToolInputReplayContent(t *testing.T) {
	const call = `{"type":"function_call","call_id":"call_x","name":"lookup","arguments":"{}"}`
	const out = `{"type":"function_call_output","call_id":"call_x","output":{"n":9007199254740993,"list":["a","b"]}}`
	request := func(replay string) []byte {
		return []byte(`{"input":[` + call + "," + out + "," + replay + `]}`)
	}
	alias := `{"role":"tool","tool_call_id":"call_x","content":{"list":["\u0061", "b"], "n":9007199254740993}}`
	prepared, ids, problem := prepareInlineHTTPToolInput(request(alias))
	require.Empty(t, problem)
	require.Equal(t, []string{"call_x"}, ids)
	require.Equal(t, `{"input":[`+call+","+out+`]}`, string(prepared))
	for name, replay := range map[string]string{
		"large integer": `{"n":9007199254740992,"list":["a","b"]}`,
		"array order":   `{"n":9007199254740993,"list":["b","a"]}`,
		"duplicate key": `{"n":1,"n":9007199254740993,"list":["a","b"]}`,
		"extra field":   `{"n":9007199254740993,"list":["a","b"],"extra":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := request(`{"type":"function_call_output","call_id":"call_x","output":` + replay + `}`)
			original, _, problem := prepareInlineHTTPToolInput(body)
			require.Equal(t, httpToolBadPair, problem)
			require.Equal(t, body, original)
		})
	}
}

func TestPrepareInlineHTTPToolInputChatCompatibility(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantIDs  []string
		problem  HTTPToolInputProblem
		wantType string
	}{
		{
			name:     "chat call and object result become native items",
			body:     `{"input":[{"role":"assistant","tool_calls":[{"type":"function","id":"call_lookup","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_lookup","content":{"ok":true}}]}`,
			wantIDs:  []string{"call_lookup"},
			wantType: "function_call_output",
		},
		{
			name:     "blank name may be supplied by a matching alias",
			body:     `{"input":[{"type":"function_call","call_id":"call_lookup","name":"  ","tool_name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":{"ok":true}}]}`,
			wantIDs:  []string{"call_lookup"},
			wantType: "function_call_output",
		},
		{
			name:    "blank arguments cannot be overwritten by an alias",
			body:    `{"input":[{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"","function":{"arguments":"{}"}},{"type":"function_call_output","call_id":"call_lookup","output":"ok"}]}`,
			problem: httpToolAmbiguous,
		},
		{
			name:    "missing function alias is rejected",
			body:    `{"input":[{"role":"assistant","tool_calls":[{"type":"function","id":"call_lookup","function":{"arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_lookup","content":"ok"}]}`,
			problem: httpToolAmbiguous,
		},
		{
			name:    "conflicting function aliases are rejected",
			body:    `{"input":[{"type":"function_call","call_id":"call_lookup","name":"lookup","tool_name":"other","arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":"ok"}]}`,
			problem: httpToolAmbiguous,
		},
		{
			name:    "conflicting arguments must not be guessed",
			body:    `{"input":[{"type":"function_call","call_id":"call_lookup","function":{"name":"lookup","arguments":"[1]"},"arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":"ok"}]}`,
			problem: httpToolAmbiguous,
		},
		{
			name:    "alias with additional metadata must not be silently dropped",
			body:    `{"input":[{"type":"function_call","call_id":"call_lookup","function":{"name":"lookup","extra":"keep"},"arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":"ok"}]}`,
			problem: httpToolAmbiguous,
		},
		{
			name:    "incomplete native result is rejected",
			body:    `{"input":[{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","status":"incomplete","output":"partial"}]}`,
			problem: httpToolBadPair,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ids, problem := prepareInlineHTTPToolInput([]byte(tt.body))
			require.Equal(t, tt.wantIDs, ids)
			require.Equal(t, tt.problem, problem)
			if tt.problem != "" {
				return
			}
			input := gjson.GetBytes(got, "input")
			require.Equal(t, "function_call", input.Get("0.type").String())
			require.Equal(t, "call_lookup", input.Get("0.call_id").String())
			require.Equal(t, "lookup", input.Get("0.name").Str)
			require.Equal(t, "{}", input.Get("0.arguments").Str)
			require.Equal(t, tt.wantType, input.Get("1.type").String())
			require.Equal(t, `{"ok":true}`, input.Get("1.output").Raw)
		})
	}
}

func TestValidateHTTPToolWirePreservesChatAndNativeBoundaries(t *testing.T) {
	chatBody := []byte(`{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"call_lookup","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_lookup","content":"{\"ok\":true}"}]}`)
	nativeBody := []byte(`{"input":[{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":{"ok":true}}]}`)

	require.NoError(t, validateHTTPToolWire(withHTTPToolWireGuard([]string{"call_lookup"}, false), chatBody, true))
	requireContinuationStatus(t, validateHTTPToolWire(withHTTPToolWireGuard([]string{"call_lookup"}, false), nativeBody, false), http.StatusBadRequest)
}

func TestValidateHTTPToolWireRejectsLostDuplicateAndRewrittenResults(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{
			name: "lost result",
			body: `{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"call_lookup","function":{"name":"lookup","arguments":"{}"}}]}]}`,
		},
		{
			name: "duplicate result",
			body: `{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"call_lookup","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_lookup","content":"ok"},{"role":"tool","tool_call_id":"call_lookup","content":"again"}]}`,
		},
		{
			name: "rewritten result id",
			body: `{"messages":[{"role":"assistant","tool_calls":[{"type":"function","id":"call_lookup","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_other","content":"ok"}]}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requireContinuationStatus(t, validateHTTPToolWire(withHTTPToolWireGuard([]string{"call_lookup"}, false), []byte(tt.body), true), http.StatusBadRequest)
		})
	}
}

func TestValidateHTTPToolWireRestoredGuardIsSingleUse(t *testing.T) {
	body := []byte(`{"input":[{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":"ok"}]}`)
	ctx := withHTTPToolWireGuard([]string{"call_lookup"}, true)

	require.NoError(t, validateHTTPToolWire(ctx, body, false))
	requireContinuationStatus(t, validateHTTPToolWire(ctx, body, false), http.StatusConflict)
}

func TestNativeInlineToolResultStillSupportsExistingRetry(t *testing.T) {
	body := []byte(`{"input":[{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"call_lookup","output":"ok"}]}`)

	prepared, ids, problem := prepareInlineHTTPToolInput(body)
	require.Empty(t, problem)
	require.Equal(t, []string{"call_lookup"}, ids)
	require.True(t, openAICompleteToolResultRequest(prepared))
	ctx := withHTTPToolWireGuard(ids, false)
	require.NoError(t, validateHTTPToolWire(ctx, prepared, false))
	require.NoError(t, validateHTTPToolWire(ctx, prepared, false))
}

func TestHTTPToolInputScopeAndReferences(t *testing.T) {
	for _, raw := range []string{
		`{"input":"ordinary message","extra":1,"extra":2}`,
		`{"input":{"role":"user","content":"ordinary message"},"extra":1,"extra":2}`,
		`{"input":[{"role":"user","content":"function_call_output"}],"store":true,"store":false}`,
	} {
		body := []byte(raw)
		got, ids, problem := prepareInlineHTTPToolInput(body)
		require.Empty(t, problem)
		require.Empty(t, ids)
		require.True(t, sameOpenAIRequestBody(got, body))
		require.False(t, canStoreHTTPToolHistory(gjson.Parse(raw)))
	}
	for _, raw := range []string{
		`{"input":[],"input":[` + historyOutA + `]}`,
		`{"input":[],"input":` + historyOutA + `}`,
		`{"input":[` + historyOutA + `],"input":[]}`,
		`{"input":[` + historyCallA + `,` + historyOutA + `,{"type":"item_reference","id":"fc_other","call_id":"foreign"}]}`,
		`{"input":[{"type":"item_reference","id":" "},` + historyCallA + `,` + historyOutA + `]}`,
		`{"input":[{"type":"item_reference","id":"msg_a"},{"id":"msg_a"},` + historyCallA + `,` + historyOutA + `]}`,
	} {
		_, _, problem := prepareInlineHTTPToolInput([]byte(raw))
		require.Equal(t, httpToolAmbiguous, problem, raw)
	}
}

func TestHTTPToolSingleResultCannotSkipPairing(t *testing.T) {
	for _, raw := range []string{
		`{"input":` + historyOutA + `}`,
		`{"input":{"role":"tool","tool_call_id":"call_A","content":"ok"}}`,
	} {
		body := []byte(raw)
		got, ids, problem := prepareInlineHTTPToolInput(body)
		require.Equal(t, httpToolNoHistory, problem)
		require.Equal(t, []string{"call_A"}, ids)
		require.Equal(t, "function_call_output", gjson.GetBytes(got, "input.0.type").Str)
		require.Equal(t, raw, string(body))
	}
}

func TestHTTPToolShadowRecordsOnlyClassification(t *testing.T) {
	for _, tc := range []struct{ input, outcome string }{
		{`{"role":"user","content":"private"}`, ""},
		{historyCallA + `,` + historyOutA, "paired"},
		{`{"type":"function_call","call_id":"call_A","tool_name":"private","arguments":"{}"},` + historyOutA, "normalized"},
		{historyOutA, string(httpToolNoHistory)},
		{`{"type":"item_reference","id":"fc_123"},` + historyOutA, string(httpToolUnknownRef)},
		{historyOutA + `,` + historyOutA, string(httpToolBadPair)},
	} {
		body := []byte(`{"input":[` + tc.input + `]}`)
		prepared, ids, problem := prepareInlineHTTPToolInput(body)
		core, logs := observer.New(zap.InfoLevel)
		logHTTPToolShadow(zap.New(core), len(ids), !sameOpenAIRequestBody(prepared, body), problem)
		if tc.outcome == "" {
			require.Zero(t, logs.Len())
			continue
		}
		require.Equal(t, 1, logs.Len())
		entry := logs.All()[0]
		require.Equal(t, "openai.http_tool_compat.shadow", entry.Message)
		require.Equal(t, map[string]any{"outcome": tc.outcome}, entry.ContextMap())
	}
}

func TestHTTPToolWireRejectsMergedCallIDs(t *testing.T) {
	const call = `{"type":"function_call","call_id":"fc_x","name":"read","arguments":"{}"}`
	const out = `{"type":"function_call_output","call_id":"fc_x","output":"value"}`
	for _, input := range []string{call + `,` + call + `,` + out + `,` + out, call + `,` + out + `,` + call + `,` + out, call + `,` + out} {
		ctx := withHTTPToolWireGuard([]string{"call_x", "fc_x"}, false)
		requireContinuationStatus(t, validateHTTPToolWire(ctx, []byte(`{"input":[`+input+`]}`), false), http.StatusBadRequest)
	}
}
