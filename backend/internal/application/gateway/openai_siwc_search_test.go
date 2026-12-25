package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const siwcSearchTestDeclaration = `{"type":"tool_search","execution":"client","description":"Find a tool","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}`
const siwcSearchTestCall = `{"type":"tool_search_call","id":"tsc_search","execution":"client","call_id":"call_s","status":"completed","arguments":{"query":"git","number":9007199254740993}}`
const siwcSearchTestTool = `{"type":"function","name":"list_issues","defer_loading":true,"parameters":{"type":"object","properties":{}}}`
const siwcSearchTestOutput = `{"type":"tool_search_output","id":"tso_1","execution":"client","call_id":"call_s","status":"completed","tools":[` + siwcSearchTestTool + `]}`

func decodeSIWCSearchFixture(t *testing.T, raw string) map[string]any {
	t.Helper()
	var request map[string]any
	require.NoError(t, decodeOpenAIJSONUseNumber([]byte(raw), &request))
	return request
}

func TestSIWCClientSearchLowersOnlySearchAndPromotesCurrentDiscoveries(t *testing.T) {
	const custom = `{"type":"custom","name":"patch","format":{"type":"text"}}`
	const namespace = `{"type":"namespace","name":"team","tools":[{"type":"function","name":"status","parameters":{"type":"object"}}]}`
	request := decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`,`+custom+`,`+namespace+`],"tool_choice":{"type":"tool_search"},"input":[{"role":"user","content":"find issues"},`+siwcSearchTestCall+`,`+siwcSearchTestOutput+`]}`)
	changed, err := lowerSIWCClientSearch(request, nil)
	require.NoError(t, err)
	require.True(t, changed)
	raw, err := json.Marshal(request)
	require.NoError(t, err)
	require.Equal(t, "function", gjson.GetBytes(raw, "tools.0.type").Str)
	require.Equal(t, "tool_search", gjson.GetBytes(raw, "tools.0.name").Str)
	require.JSONEq(t, custom, gjson.GetBytes(raw, "tools.1").Raw)
	require.JSONEq(t, namespace, gjson.GetBytes(raw, "tools.2").Raw)
	require.Equal(t, "list_issues", gjson.GetBytes(raw, "tools.3.name").Str)
	require.False(t, gjson.GetBytes(raw, "tools.3.defer_loading").Exists())
	require.Equal(t, "function_call", gjson.GetBytes(raw, "input.1.type").Str)
	require.Equal(t, "fc_search", gjson.GetBytes(raw, "input.1.id").Str)
	require.Equal(t, "call_s", gjson.GetBytes(raw, "input.1.call_id").Str)
	require.Equal(t, "9007199254740993", gjson.Get(gjson.GetBytes(raw, "input.1.arguments").Str, "number").Raw)
	require.JSONEq(t, `[`+siwcSearchTestTool+`]`, gjson.GetBytes(raw, "input.2.output").Str)
	require.False(t, gjson.GetBytes(raw, "input.2.execution").Exists())
	require.JSONEq(t, `{"type":"function","name":"tool_search"}`, gjson.GetBytes(raw, "tool_choice").Raw)
}

func TestSIWCClientSearchRejectsAmbiguousHistory(t *testing.T) {
	for name, input := range map[string]string{
		"missing call":      siwcSearchTestOutput,
		"no result":         siwcSearchTestCall,
		"duplicate":         siwcSearchTestCall + `,` + siwcSearchTestOutput + `,` + siwcSearchTestOutput,
		"wrong ID":          siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, "call_s", "other", 1),
		"null status":       siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, `"completed"`, `null`, 1),
		"wrong execution":   siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, "client", "server", 1),
		"hosted discovery":  siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, siwcSearchTestTool, `{"type":"web_search"}`, 1),
		"malformed schema":  siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, `{"type":"object","properties":{}}`, `"private_value"`, 1),
		"unknown field":     siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, `"tools":`, `"encrypted_content":"private_value","tools":`, 1),
		"referenced search": siwcSearchTestCall + `,` + siwcSearchTestOutput + `,{"type":"item_reference","id":"tsc_search"}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`],"input":[{"role":"user","content":"find"},`+input+`]}`)
			_, err := lowerSIWCClientSearch(request, nil)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private_value")
		})
	}
}

func TestSIWCClientSearchRequiresUnambiguousDeclaration(t *testing.T) {
	for name, tools := range map[string]string{
		"duplicate client":   siwcSearchTestDeclaration + `,` + siwcSearchTestDeclaration,
		"mixed server":       siwcSearchTestDeclaration + `,{"type":"tool_search","execution":"server"}`,
		"function conflict":  siwcSearchTestDeclaration + `,{"type":"function","name":"tool_search"}`,
		"namespace conflict": siwcSearchTestDeclaration + `,{"type":"namespace","name":"team","tools":[{"type":"function","name":"tool_search"}]}`,
		"invalid flag":       strings.TrimSuffix(siwcSearchTestDeclaration, "}") + `,"unknown":"private_value"}`,
	} {
		t.Run(name, func(t *testing.T) {
			request := decodeSIWCSearchFixture(t, `{"tools":[`+tools+`],"input":[]}`)
			_, err := lowerSIWCClientSearch(request, nil)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "private_value")
		})
	}
	request := decodeSIWCSearchFixture(t, `{"tools":[{"type":"function","name":"tool_search"}],"input":[]}`)
	changed, err := lowerSIWCClientSearch(request, nil)
	require.NoError(t, err)
	require.False(t, changed, "a user function with this name is not an implicit client search declaration")
}

func TestSIWCClientSearchDoesNotPromoteStaleOrCompactedDiscovery(t *testing.T) {
	for name, input := range map[string]string{
		"without user":           siwcSearchTestCall + `,` + siwcSearchTestOutput,
		"previous task":          `{"role":"user","content":"old"},` + siwcSearchTestCall + `,` + siwcSearchTestOutput + `,{"role":"user","content":"new"}`,
		"compacted continuation": `{"type":"compaction_summary"},` + siwcSearchTestOutput,
	} {
		t.Run(name, func(t *testing.T) {
			request := decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`],"input":[`+input+`]}`)
			var prior siwcSearchCalls
			if name == "compacted continuation" {
				prior = siwcSearchCalls{"call_s": true}
			}
			_, err := lowerSIWCClientSearch(request, prior)
			require.NoError(t, err)
			require.Len(t, request["tools"], 1)
		})
	}
}

func TestSIWCClientSearchUsesOnlyVerifiedPriorCalls(t *testing.T) {
	request := decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`],"input":[`+siwcSearchTestOutput+`]}`)
	_, err := lowerSIWCClientSearch(request, siwcSearchCalls{"call_s": true})
	require.NoError(t, err)
	require.Len(t, request["tools"], 2)
	for _, input := range []string{
		`{"type":"function_call_output","call_id":"call_s","output":"ordinary"}`,
		siwcSearchTestCall + `,` + siwcSearchTestOutput,
		siwcSearchTestOutput + `,` + siwcSearchTestOutput,
	} {
		request = decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`],"input":[`+input+`]}`)
		_, err = lowerSIWCClientSearch(request, siwcSearchCalls{"call_s": true})
		require.Error(t, err)
	}
}

func TestSIWCClientSearchTerminalProof(t *testing.T) {
	terminal := `{"type":"response.completed","response":{"id":"resp_1","output":[{"type":"function_call","id":"fc_1","call_id":"call_s","name":"tool_search","status":"completed","arguments":"{}"}]}}`
	require.Equal(t, siwcSearchCalls{"call_s": true}, siwcTerminalSearchCalls([]byte(terminal)))
	for _, raw := range []string{
		strings.Replace(terminal, "response.completed", "response.failed", 1),
		strings.Replace(terminal, `"status":"completed"`, `"status":"in_progress"`, 1),
		strings.Replace(terminal, `"name":"tool_search"`, `"name":"tool_search","namespace":"team"`, 1),
		strings.Replace(terminal, `"call_id":"call_s"`, `"call_id":"call_s","call_id":"other"`, 1),
		strings.Replace(terminal, `"call_id":"call_s"`, `"call_id":" call_s"`, 1),
	} {
		require.Empty(t, siwcTerminalSearchCalls([]byte(raw)))
	}
}

func TestSIWCClientSearchMappingRestoresJSONAndStream(t *testing.T) {
	mapping := apicompat.ResponsesClientToolMapping{ToolSearch: true}
	payload := []byte(`{"id":"resp_1","output":[{"type":"function_call","id":"fc_s","call_id":"call_s","name":"tool_search","arguments":"{\"query\":\"git\"}"},{"type":"custom_tool_call","name":"patch","input":"native"}]}`)
	restored, changed, err := apicompat.RestoreResponsesClientToolPayload(payload, mapping)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "tool_search_call", gjson.GetBytes(restored, "output.0.type").Str)
	require.Equal(t, "client", gjson.GetBytes(restored, "output.0.execution").Str)
	require.Equal(t, "custom_tool_call", gjson.GetBytes(restored, "output.1.type").Str)
	restorer := apicompat.NewResponsesClientToolStreamRestorer(mapping)
	_, _, err = restorer.RestoreEvent([]byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc_s","name":"tool_search","call_id":"call_s","arguments":""}}`))
	require.NoError(t, err)
	frames, _, err := restorer.RestoreEvent([]byte(`{"type":"response.function_call_arguments.delta","sequence_number":2,"item_id":"fc_s","delta":"{\"query\":\"git\"}"}`))
	require.NoError(t, err)
	require.Empty(t, frames)
	frames, _, err = restorer.RestoreEvent([]byte(`{"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"type":"function_call","id":"fc_s","name":"tool_search","call_id":"call_s","arguments":"{\"query\":\"git\"}"}}`))
	require.NoError(t, err)
	require.Len(t, frames, 1)
	require.Equal(t, "tool_search_call", gjson.GetBytes(frames[0], "item.type").Str)
	require.Equal(t, "git", gjson.GetBytes(frames[0], "item.arguments.query").Str)
}

func TestSIWCClientSearchAdditionalToolsAndNamespaceDiscoveries(t *testing.T) {
	const first = `{"type":"namespace","name":"team","tools":[{"type":"function","name":"lookup","strict":false}]}`
	const second = `{"type":"namespace","name":"team","tools":[{"type":"function","name":"lookup","strict":false},{"type":"custom","name":"patch","format":{"type":"text"}}]}`
	output := func(id, tool string) string {
		return strings.NewReplacer("call_s", id, "tsc_search", "tsc_"+id, "tso_1", "tso_"+id).Replace(siwcSearchTestCall + `,` + strings.Replace(siwcSearchTestOutput, siwcSearchTestTool, tool, 1))
	}
	request := decodeSIWCSearchFixture(t, `{"input":[{"type":"additional_tools","role":"developer","tools":[`+siwcSearchTestDeclaration+`]},`+
		`{"role":"user","content":"find"},`+output("call_a", first)+`,`+output("call_b", second)+`]}`)
	_, err := lowerSIWCClientSearch(request, nil)
	require.NoError(t, err)
	raw, err := json.Marshal(request)
	require.NoError(t, err)
	require.Equal(t, "function", gjson.GetBytes(raw, "input.0.tools.0.type").Str)
	require.Len(t, gjson.GetBytes(raw, "tools.0.tools").Array(), 2)
	require.JSONEq(t, `[`+first+`]`, gjson.GetBytes(raw, "input.3.output").Str)
	require.JSONEq(t, `[`+second+`]`, gjson.GetBytes(raw, "input.5.output").Str)
	for _, conflicting := range []string{
		strings.Replace(second, `"strict":false`, `"strict":true`, 1),
		strings.Replace(second, `"name":"team"`, `"name":"team","description":"different"`, 1),
	} {
		request = decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`],"input":[{"role":"user","content":"find"},`+output("call_a", first)+`,`+output("call_b", conflicting)+`]}`)
		_, err = lowerSIWCClientSearch(request, nil)
		require.Error(t, err)
	}
}
