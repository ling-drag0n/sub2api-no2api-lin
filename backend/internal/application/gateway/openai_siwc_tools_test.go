package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCToolsMaterializesCurrentDeclarations(t *testing.T) {
	const body = `{
		"tools":[
			{"type":"tool_search","execution":"server"},
			{"type":"function","name":"lookup","defer_loading":true,"parameters":{"type":"object","properties":{"defer_loading":{"type":"boolean"}},"maximum":9007199254740993}},
			{"type":"custom","name":"edit","format":{"type":"text"}},
			{"type":"namespace","name":"team","defer_loading":true,"tools":[{"type":"function","name":"list","defer_loading":true}]},
			{"type":"web_search"}
		],
		"tool_choice":{"type":"function","name":"lookup"},
		"input":[
			{"type":"message","role":"user","content":"test"},
			{"type":"additional_tools","role":"developer","id":"at_existing","tools":[
				{"type":"tool_search"},{"type":"custom","name":"edit","defer_loading":false,"format":{"type":"text"}}
			]},
			{"type":"function_call","name":"lookup","call_id":"call_1","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"ok"}
		]
	}`
	var request map[string]any
	require.NoError(t, decodeOpenAIJSONUseNumber([]byte(body), &request))
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsRewritten, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `[
		{"type":"namespace","name":"team","tools":[{"type":"function","name":"list"}]},
		{"type":"web_search"}
	]`, gjson.GetBytes(out, "tools").Raw)
	require.JSONEq(t, `{"type":"additional_tools","role":"developer","id":"at_existing","tools":[
		{"type":"custom","name":"edit","format":{"type":"text"}},
		{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"defer_loading":{"type":"boolean"}},"maximum":9007199254740993}}
	]}`, gjson.GetBytes(out, "input.1").Raw)
	require.Equal(t, "9007199254740993", gjson.GetBytes(out, "input.1.tools.1.parameters.maximum").Raw)
	require.Equal(t, int64(4), gjson.GetBytes(out, "input.#").Int())
	for _, path := range []string{"input.0", "input.2", "input.3", "tool_choice"} {
		require.JSONEq(t, gjson.Get(body, path).Raw, gjson.GetBytes(out, path).Raw, path)
	}
	change, err = normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsUnchanged, change)
	again, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, string(out), string(again))
}

func TestSIWCToolsPreservesUserFunctionNamedToolSearch(t *testing.T) {
	const body = `{"tools":[{"type":"function","name":"tool_search"}],"input":"hello","tool_choice":{"type":"function","name":"tool_search"}}`
	var request map[string]any
	require.NoError(t, decodeOpenAIJSONUseNumber([]byte(body), &request))
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsAppended, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "tools").Exists())
	require.Equal(t, "hello", gjson.GetBytes(out, "input.0.content").Str)
	require.JSONEq(t, gjson.Get(body, "tools").Raw, gjson.GetBytes(out, "input.1.tools").Raw)
	require.JSONEq(t, gjson.Get(body, "tool_choice").Raw, gjson.GetBytes(out, "tool_choice").Raw)
}

func TestSIWCToolsPrefixGeneratedGroupForTextInput(t *testing.T) {
	const body = `{"tools":[{"type":"function","name":"lookup"}],"input":"hello"}`
	plan, err := prepareSIWCRequestPlan([]byte(body), siwcTransportWebSocket, false, nil)
	require.NoError(t, err)
	require.JSONEq(t, `[
		{"type":"additional_tools","role":"developer","tools":[{"type":"function","name":"lookup"}]},
		{"type":"message","role":"user","content":"hello"}
	]`, gjson.GetBytes(plan.body, "input").Raw)
	delta, err := prepareSIWCRequestPlan([]byte(body), siwcTransportWebSocket, true, nil)
	require.NoError(t, err)
	require.Equal(t, "additional_tools", gjson.GetBytes(delta.body, "input.1.type").Str)
}

func TestSIWCStaticToolsPreserveInstructionPrefixAcrossTurns(t *testing.T) {
	const request = `{"tools":[{"type":"function","name":"lookup"}],"input":[{"role":"system","content":"sys"},{"type":"message","role":"developer","content":"dev"},{"role":"user","content":"hello"}`
	first, err := prepareSIWCRequestPlan([]byte(request+`]}`), siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	next, err := prepareSIWCRequestPlan([]byte(request+`,{"role":"assistant","content":"ok"},{"role":"user","content":"again"}]}`), siwcTransportWebSocket, false, nil)
	require.NoError(t, err)
	prefix := gjson.GetBytes(first.body, "input").Raw
	require.Equal(t, "additional_tools", gjson.Get(prefix, "2.type").Str)
	require.Equal(t, "hello", gjson.Get(prefix, "3.content").Str)
	require.True(t, strings.HasPrefix(gjson.GetBytes(next.body, "input").Raw, strings.TrimSuffix(prefix, "]")+","))

	// configuration_update 最终提升到顶层，不能切断两条指令之间的前缀。
	withConfig := strings.Replace(request, `{"type":"message"`, `{"type":"configuration_update","reasoning":{"effort":"high"}},{"type":"message"`, 1) + `]}`
	configured, err := prepareSIWCRequestPlan([]byte(withConfig), siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	require.Equal(t, "high", gjson.GetBytes(configured.body, "reasoning.effort").Str)
	require.Equal(t, prefix, gjson.GetBytes(configured.body, "input").Raw)
}

func TestSIWCToolsMergesBeforeRemovingUnreferencedSearchGroups(t *testing.T) {
	const body = `{
		"tools":[{"type":"function","name":"lookup","defer_loading":true}],
		"input":[
			{"type":"additional_tools","id":"at_keep","tools":[{"type":"tool_search"}]},
			{"type":"additional_tools","role":"developer","tools":[{"type":"tool_search"}]},
			{"role":"user","content":"first"},
			{"type":"additional_tools","tools":[{"type":"tool_search"}]},
			{"role":"user","content":"next"}
		]
	}`
	var request map[string]any
	require.NoError(t, decodeOpenAIJSONUseNumber([]byte(body), &request))
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsRewritten, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `{"input":[
		{"type":"additional_tools","id":"at_keep","tools":[{"type":"function","name":"lookup"}]},
		{"role":"user","content":"first"},
		{"role":"user","content":"next"}
	]}`, string(out))
}

func TestSIWCToolsRejectsUnresolvedDiscoveryAndConflicts(t *testing.T) {
	for _, tc := range []struct {
		name, body, param, want string
	}{
		{"no explicit declarations", `{"tools":[{"type":"tool_search"},{"type":"web_search"}]}`, "tools", "tool_search"},
		{"client search", `{"tools":[{"type":"tool_search","execution":"client"},{"type":"function","name":"private"}]}`, "tools[0]", "tool_search"},
		{"unknown dependency", `{"tools":[{"type":"tool_search","parameters":{"description":"private"}}]}`, "tools[0]", "discovery"},
		{"forced", `{"tool_choice":{"type":"tool_search"}}`, "tool_choice", "tool_search"},
		{"forced string", `{"tool_choice":"tool_search"}`, "tool_choice", "tool_search"},
		{"allow list", `{"tool_choice":{"type":"allowed_tools","tools":[{"type":"tool_search"}]}}`, "tool_choice", "tool_search"},
		{"string allow list", `{"tool_choice":{"type":"allowed_tools","tools":["tool_search"]}}`, "tool_choice", "tool_search"},
		{"nested search", `{"tools":[{"type":"namespace","name":"private","tools":[{"type":"tool_search"}]}]}`, "tools[0]", "tool_search"},
		{"nested namespace", `{"tools":[{"type":"namespace","name":"private","tools":[{"type":"namespace","name":"private","tools":[]}]}]}`, "tools[0]", "namespace"},
		{"missing namespace members", `{"tools":[{"type":"namespace","name":"private","defer_loading":true}]}`, "tools[0]", "namespace"},
		{"carrier", `{"input":[{"type":"additional_tools","tools":[{"type":"tool_search","execution":"client"}]}]}`, "input[0].tools[0]", "tool_search"},
		{"missing carrier declarations", `{"input":[{"type":"additional_tools"}]}`, "input[0].tools", "array"},
		{"null carrier declarations", `{"input":[{"type":"additional_tools","tools":null}]}`, "input[0].tools", "array"},
		{"malformed carrier declarations", `{"input":[{"type":"additional_tools","tools":{"name":"private"}}]}`, "input[0].tools", "array"},
		{"referenced carrier", `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]},{"type":"additional_tools","id":"private","tools":[{"type":"tool_search"}]}]}`, "input[1]", "referenced"},
		{"opaque carrier", `{"input":[{"type":"additional_tools","tools":[{"type":"custom","name":"lookup"}]},{"type":"additional_tools","opaque":"private","tools":[{"type":"tool_search"}]}]}`, "input[1]", "referenced"},
		{"nondeveloper carrier", `{"input":[{"type":"additional_tools","tools":[{"type":"custom","name":"lookup"}]},{"type":"additional_tools","role":"private","tools":[{"type":"tool_search"}]}]}`, "input[1]", "referenced"},
		{"bad flag", `{"tools":[{"type":"function","name":"private","defer_loading":"true"}]}`, "tools[0]", "defer_loading"},
		{"conflict", `{"tools":[{"type":"function","name":"private","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}],"input":[{"type":"additional_tools","tools":[{"type":"function","name":"private","parameters":{"type":"object","properties":{"q":{"type":"integer"}}}}]}]}`, "tools", "conflicting"},
		{"existing conflict", `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"private","parameters":{"type":"object","properties":{"q":{"type":"string"}}}},{"type":"function","name":"private","parameters":{"type":"object","properties":{"q":{"type":"integer"}}}}]}]}`, "tools", "conflicting"},
		{"malformed tools", `{"tools":{"name":"private"}}`, "tools", "array"},
		{"unsupported hosted tool", `{"tools":[{"type":"image_generation","name":"private"}]}`, "tools[0]", "unsupported"},
		{"missing name", `{"tools":[{"type":"function","name":"  "}]}`, "tools[0]", "name"},
		{"atomic after removable carrier", `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]},{"type":"additional_tools","tools":[{"type":"tool_search"}]},{"role":"user","content":"private"},{"type":"additional_tools","id":"private","tools":[{"type":"tool_search"}]}]}`, "input[3]", "referenced"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var request map[string]any
			require.NoError(t, decodeOpenAIJSONUseNumber([]byte(tc.body), &request))
			change, err := normalizeSIWCTools(request)
			require.Equal(t, siwcToolsUnchanged, change)
			require.ErrorContains(t, err, tc.want)
			var issue *siwcInputError
			require.ErrorAs(t, err, &issue)
			require.Equal(t, tc.param, issue.param)
			require.Equal(t, "invalid_tools", issue.code)
			require.NotContains(t, strings.ToLower(err.Error()), "siwc")
			require.NotContains(t, err.Error(), "private")
			require.LessOrEqual(t, len(err.Error()), 120)
			after, err := json.Marshal(request)
			require.NoError(t, err)
			require.JSONEq(t, tc.body, string(after))
		})
	}
}

func TestSIWCToolsReportsOnlySemanticChanges(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"tools":null,"input":"hello"}`,
		`{"tools":[],"input":[]}`,
		`{"tools":[{"type":"web_search","filters":{"allowed_domains":["example.com"]}},{"type":"web_search_preview"}]}`,
		`{"tools":[{"type":"namespace","name":"team","tools":[{"type":"function","name":"list"},{"type":"custom","name":"edit","format":{"type":"text"}}]}]}`,
		`{"input":[{"type":"additional_tools","id":"at_keep","tools":[{"type":"function","name":"lookup"}]}]}`,
	} {
		t.Run(body, func(t *testing.T) {
			var request map[string]any
			require.NoError(t, decodeOpenAIJSONUseNumber([]byte(body), &request))
			change, err := normalizeSIWCTools(request)
			require.NoError(t, err)
			require.Equal(t, siwcToolsUnchanged, change)
			after, err := json.Marshal(request)
			require.NoError(t, err)
			require.JSONEq(t, body, string(after))
		})
	}
}

func TestSIWCToolsAcceptsAlreadyLoweredClientSearch(t *testing.T) {
	request := decodeSIWCSearchFixture(t, `{"tools":[`+siwcSearchTestDeclaration+`],"tool_choice":{"type":"tool_search"},"input":[{"role":"user","content":"find tools"},`+siwcSearchTestCall+`,`+siwcSearchTestOutput+`]}`)
	changed, err := lowerSIWCClientSearch(request, nil)
	require.NoError(t, err)
	require.True(t, changed)
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsAppended, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(out, "tools").Exists())
	require.Equal(t, "function", gjson.GetBytes(out, "input.3.tools.0.type").Str)
	require.Equal(t, "tool_search", gjson.GetBytes(out, "input.3.tools.0.name").Str)
	require.Equal(t, "list_issues", gjson.GetBytes(out, "input.3.tools.1.name").Str)
	require.JSONEq(t, `{"type":"function","name":"tool_search"}`, gjson.GetBytes(out, "tool_choice").Raw)
}
