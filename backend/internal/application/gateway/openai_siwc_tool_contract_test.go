package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCToolContractEquivalentDeclarations(t *testing.T) {
	const schema = `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`
	fields := []string{"parameters", "inputSchema", "input_schema"}
	for _, top := range fields {
		for _, carrier := range fields {
			t.Run(top+"/"+carrier, func(t *testing.T) {
				body := `{"tools":[{"type":"function","name":"lookup","description":"current","defer_loading":false,"` + top + `":` + schema + `}],
					"input":[{"type":"additional_tools","id":"at_keep","tools":[{"type":"function","name":"lookup","description":"old","defer_loading":true,"` + carrier + `":` + schema + `}]}]}`
				request := decodeSIWCSearchFixture(t, body)
				change, err := normalizeSIWCTools(request)
				require.NoError(t, err)
				require.Equal(t, siwcToolsRewritten, change)
				out, err := json.Marshal(request)
				require.NoError(t, err)
				require.JSONEq(t, `{"input":[{"type":"additional_tools","id":"at_keep","tools":[{"type":"function","name":"lookup","description":"current","parameters":`+schema+`}]}]}`, string(out))
				change, err = normalizeSIWCTools(request)
				require.NoError(t, err)
				require.Equal(t, siwcToolsUnchanged, change)
			})
		}
	}
}

func TestSIWCToolContractMultipleGroups(t *testing.T) {
	const body = `{"input":[
		{"role":"user","content":"first"},
		{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"one"}]},
		{"role":"user","content":"next"},
		{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"two"}]},
		{"type":"additional_tools","id":"at_keep","tools":[{"type":"function","name":"lookup"},{"type":"custom","name":"edit"}]}
	]}`
	request := decodeSIWCSearchFixture(t, body)
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsRewritten, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `{"input":[
		{"role":"user","content":"first"},
		{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"one"}]},
		{"role":"user","content":"next"},
		{"type":"additional_tools","id":"at_keep","tools":[{"type":"custom","name":"edit"}]}
	]}`, string(out))
}

func TestSIWCToolContractDeduplicatesTopLevelAcrossCarriers(t *testing.T) {
	const body = `{"tools":[{"type":"function","name":"lookup","description":"current","parameters":{"type":"object"}}],"input":[
		{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"old","parameters":{"type":"object"}}]},
		{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"older","parameters":{"type":"object"}}]}
	]}`
	request := decodeSIWCSearchFixture(t, body)
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsRewritten, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"current","parameters":{"type":"object"}}]}]}`, string(out))
}

func TestSIWCToolContractNamespace(t *testing.T) {
	const current = `{"type":"namespace","name":"team","description":"current","tools":[{"type":"function","name":"read","parameters":{"type":"object"}},{"type":"custom","name":"write"}]}`
	const old = `{"type":"namespace","name":"team","description":"old","tools":[{"type":"custom","name":"write"},{"type":"function","name":"read","description":"old","input_schema":{"type":"object"}}]}`
	request := decodeSIWCSearchFixture(t, `{"tools":[`+current+`],"input":[{"type":"additional_tools","tools":[`+old+`]}]}`)
	change, err := normalizeSIWCTools(request)
	require.NoError(t, err)
	require.Equal(t, siwcToolsRewritten, change)
	out, err := json.Marshal(request)
	require.NoError(t, err)
	require.JSONEq(t, `{"tools":[`+current+`],"input":[]}`, string(out))

	found := decodeSIWCSearchFixture(t, old)
	requestTools, ok := request["tools"].([]any)
	require.True(t, ok)
	added, err := siwcMergeSearchTools([][]any{requestTools}, []any{found})
	require.NoError(t, err)
	require.Empty(t, added)
	added, err = siwcMergeSearchTools(nil, []any{found, decodeSIWCSearchFixture(t, current)})
	require.NoError(t, err)
	require.Len(t, added, 1)
	conflict := decodeSIWCSearchFixture(t, strings.Replace(old, `"type":"object"`, `"type":"object","required":["id"]`, 1))
	_, err = siwcMergeSearchTools([][]any{requestTools}, []any{conflict})
	require.ErrorContains(t, err, "conflicting")
}

func TestSIWCToolContractDiscoveredNamespaceMembers(t *testing.T) {
	const group = `{"type":"namespace","name":"team","tools":[
		{"type":"function","name":"read","parameters":{"type":"object"},"strict":true},
		{"type":"function","name":"read","input_schema":{"type":"object"},"strict":true}
	]}`
	found := decodeSIWCSearchFixture(t, group)
	added, err := siwcMergeSearchTools(nil, []any{found})
	require.NoError(t, err)
	require.Len(t, added, 1)
	namespace, ok := added[0].(map[string]any)
	require.True(t, ok)
	require.Len(t, namespace["tools"], 1)
	require.Len(t, found["tools"], 2)
	conflict := decodeSIWCSearchFixture(t, strings.Replace(group, `"strict":true`, `"strict":false`, 1))
	_, err = siwcMergeSearchTools(nil, []any{conflict})
	require.ErrorContains(t, err, "conflicting")
}

func TestSIWCToolContractRejectsConflictsAtomically(t *testing.T) {
	for name, tools := range map[string]string{
		"type":               `{"type":"function","name":"private"},{"type":"custom","name":"private"}`,
		"format":             `{"type":"custom","name":"private","format":{"type":"text"}},{"type":"custom","name":"private","format":{"type":"grammar"}}`,
		"strict":             `{"type":"function","name":"private","strict":true},{"type":"function","name":"private","strict":false}`,
		"aliases":            `{"type":"function","name":"private","input_schema":{"type":"object"},"inputSchema":{"type":"string"}}`,
		"nested description": `{"type":"function","name":"private","parameters":{"description":"a"}},{"type":"function","name":"private","input_schema":{"description":"b"}}`,
		"namespace":          `{"type":"namespace","name":"team","tools":[{"type":"function","name":"private"},{"type":"custom","name":"private"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"tools":[{"type":"function","name":"valid","defer_loading":true}],"input":[{"type":"additional_tools","tools":[` + tools + `]}]}`
			request := decodeSIWCSearchFixture(t, body)
			change, err := normalizeSIWCTools(request)
			require.ErrorContains(t, err, "conflicting")
			require.NotContains(t, err.Error(), "private")
			require.Equal(t, siwcToolsUnchanged, change)
			out, err := json.Marshal(request)
			require.NoError(t, err)
			require.JSONEq(t, body, string(out))
		})
	}
}

func TestSIWCToolContractDiscoveryKeepsHistory(t *testing.T) {
	const found = `{"type":"function","name":"list_issues","description":"found","inputSchema":{"type":"object","properties":{}}}`
	output := strings.Replace(siwcSearchTestOutput, siwcSearchTestTool, found, 1)
	body := `{"tools":[` + siwcSearchTestDeclaration + `,` + siwcSearchTestTool + `],"input":[{"role":"user","content":"find"},` + siwcSearchTestCall + `,` + output + `]}`
	plan, err := prepareSIWCRequestPlan([]byte(body), siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	// 搜索返回了已经声明的同一个工具，声明仍是静态前缀，回执保留原文。
	require.JSONEq(t, "["+found+"]", gjson.GetBytes(plan.body, "input.3.output").Str)
	require.Len(t, gjson.GetBytes(plan.body, "input.0.tools").Array(), 2)
	require.Equal(t, "list_issues", gjson.GetBytes(plan.body, "input.0.tools.1.name").Str)

	// 从顶层去掉该声明后，这个工具直到搜索完成才可用。
	plan, err = prepareSIWCRequestPlan([]byte(strings.Replace(body, ","+siwcSearchTestTool, "", 1)), siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	require.JSONEq(t, "["+found+"]", gjson.GetBytes(plan.body, "input.2.output").Str)
	require.Len(t, gjson.GetBytes(plan.body, "input.3.tools").Array(), 2)
	require.Equal(t, "list_issues", gjson.GetBytes(plan.body, "input.3.tools.1.name").Str)
}

func TestSIWCToolContractDispatch(t *testing.T) {
	const body = `{"model":"gpt-6.2-sol","stream":true,"tools":[{"type":"function","name":"private","description":"current","strict":true}],"input":[{"role":"user","content":"hi"},{"type":"additional_tools","tools":[{"type":"function","name":"private","description":"old","strict":true}]}]}`
	for _, passthrough := range []bool{false, true} {
		svc, account, upstream := siwcForwardFixture(passthrough)
		c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
		_, err := svc.Forward(context.Background(), c, account, []byte(body))
		require.NoError(t, err)
		require.Len(t, upstream.Requests, 1)
		ws, err := prepareSIWCWSInput(account, []byte(body), false)
		require.NoError(t, err)
		for _, wire := range [][]byte{upstream.LastBody, ws} {
			require.False(t, gjson.GetBytes(wire, "tools").Exists())
			require.JSONEq(t, gjson.Get(body, "tools").Raw, gjson.GetBytes(wire, "input.1.tools").Raw)
		}

		conflict := []byte(strings.Replace(body, `"strict":true`, `"strict":false`, 1))
		_, err = prepareSIWCWSInput(account, conflict, false)
		require.ErrorContains(t, err, "conflicting")
		for _, started := range []bool{false, true} {
			svc, account, upstream := siwcForwardFixture(passthrough)
			c, rec := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
			if started {
				c.Header("Content-Type", "text/event-stream")
				c.Writer.Flush()
			}
			_, err := svc.Forward(context.Background(), c, account, conflict)
			require.ErrorContains(t, err, "conflicting")
			require.Empty(t, upstream.Requests)
			require.True(t, ops.IsClientRequestError(c))
			require.NotContains(t, rec.Body.String(), "private")
			outcome, marked := ops.GetOpsStreamError(c)
			require.Equal(t, started, marked)
			if started {
				require.True(t, outcome.RequestScoped)
				require.Equal(t, "invalid_request_error", outcome.ErrType)
				require.Equal(t, "invalid_tools", outcome.Code)
				require.Equal(t, http.StatusBadRequest, outcome.IntendedStatus)
				require.Contains(t, rec.Body.String(), "conflicting")
			} else {
				require.Equal(t, http.StatusBadRequest, rec.Code)
				require.Equal(t, "invalid_tools", gjson.GetBytes(rec.Body.Bytes(), "error.code").Str)
			}
		}
	}
}
