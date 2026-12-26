package gateway

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/codexsimulation"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCForwardPreservesInstructionsAndOmitsUnsupportedOutputBudget(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, instructions := range []string{``, `,"instructions":"caller instructions"`} {
			t.Run(fmt.Sprintf("passthrough=%v/instructions=%v", passthrough, instructions != ""), func(t *testing.T) {
				svc, account, upstream := siwcForwardFixture(passthrough)
				c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				body := []byte(`{"model":"gpt-5.4","max_output_tokens":128,"max_tokens":128,"max_completion_tokens":128,"stream":false,"input":[{"role":"developer","content":"developer prefix"},{"role":"user","content":"hello"}],"opaque_counter":9007199254740993` + instructions + `}`)
				_, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				for _, field := range []string{"max_output_tokens", "max_tokens", "max_completion_tokens"} {
					require.False(t, gjson.GetBytes(upstream.LastBody, field).Exists(), field)
				}
				require.Equal(t, "9007199254740993", gjson.GetBytes(upstream.LastBody, "opaque_counter").Raw)
				require.Equal(t, "developer prefix", gjson.GetBytes(upstream.LastBody, "input.0.content").Str)
				if instructions == "" {
					require.False(t, gjson.GetBytes(upstream.LastBody, "instructions").Exists(), "SIWC must not synthesize the Codex base prompt")
				} else {
					require.Equal(t, "caller instructions", gjson.GetBytes(upstream.LastBody, "instructions").Str)
				}
				require.True(t, gjson.GetBytes(upstream.LastBody, "stream").Bool(), "upstream uses SSE even for collected JSON")
				require.False(t, gjson.GetBytes(upstream.LastBody, "store").Bool())
			})
		}
	}
}

func TestSIWCContractDoesNotDiscardUnresolvedRequestReferences(t *testing.T) {
	for _, field := range []string{
		`"previous_response_id":"resp_old"`,
		`"conversation":"conv_old"`,
		`"prompt":{"id":"prompt_old"}`,
		`"background":true`,
	} {
		t.Run(field, func(t *testing.T) {
			svc, account, upstream := siwcForwardFixture(false)
			c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hello",`+field+`}`))
			require.Error(t, err)
			require.Empty(t, upstream.Requests)
			require.Equal(t, 400, recorder.Code)
		})
	}
}

func TestSIWCHTTPIsolatedFromCodexPrewarmContinuation(t *testing.T) {
	codexsimulation.SetPrewarmContinuationEnabled(true)
	t.Cleanup(func() { codexsimulation.SetPrewarmContinuationEnabled(false) })
	for _, passthrough := range []bool{false, true} {
		svc, account, upstream := siwcForwardFixture(passthrough)
		account.Extra[domain.CodexPrewarmContinuationExtraKey] = true
		require.False(t, account.IsCodexPrewarmContinuationEnabled())
		c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
		_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","previous_response_id":"resp_foreign","input":[{"type":"function_call_output","call_id":"call_1","output":"ok"}]}`))
		require.Error(t, err)
		require.Equal(t, 400, recorder.Code)
		require.Empty(t, upstream.Requests, "unproven HTTP history must not be bridged to a Codex upstream WebSocket")
		c, _ = newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
		result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hello"}`))
		require.NoError(t, err)
		require.False(t, result.OpenAIWSMode)
		require.Len(t, upstream.Requests, 1)
	}
}

func TestSIWCPlanKeepsNativeToolsAndSchemaNumbers(t *testing.T) {
	plan, err := prepareSIWCRequestPlan([]byte(`{
		"model":"gpt-5.4","tools":[
			{"type":"namespace","name":"team","tools":[{"type":"custom","name":"patch","format":{"type":"text"}}]},
			{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"n":{"type":"integer","maximum":9007199254740993}}}}
		],"input":{"role":"user","content":"hello"}
	}`), siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	require.False(t, plan.mapping.ToolSearch)
	require.Equal(t, "namespace", gjson.GetBytes(plan.body, "tools.0.type").Str)
	require.Equal(t, "custom", gjson.GetBytes(plan.body, "tools.0.tools.0.type").Str)
	require.Equal(t, "9007199254740993", gjson.GetBytes(plan.body, `input.#(type=="additional_tools").tools.0.parameters.properties.n.maximum`).Raw)
}

func TestSIWCPlanRejectsNestedAmbiguousFieldsBeforeLowering(t *testing.T) {
	for _, body := range []string{
		`{"input":"a","input":"b"}`,
		`{"tools":[{"type":"tool_search","execution":"client","execution":"server"}],"input":"hello"}`,
		`{"tools":[{"type":"namespace","name":"team","tools":[{"type":"function","type":"custom","name":"lookup"}]}],"input":"hello"}`,
		`{"input":[{"role":"user","content":[{"type":"input_text","text":"a","text":"b"}]}]}`,
		`{"input":[{"type":"configuration_update","reasoning":{"effort":"low","effort":"high"}}]}`,
		`{"input":"hello","tool_choice":{"type":"function","type":"tool_search"}}`,
		`{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"a","name":"b"}]}]}`,
		`{"input":[{"type":"tool_search_output","call_id":"c","tools":[{"type":"function","name":"a","name":"b"}]}]}`,
		`{"tools":[{"type":"tool_search","execution":"client","parameters":{"type":"object"}}],"input":[{"type":"tool_search_call","call_id":"s","arguments":"{\"query\":\"a\",\"query\":\"b\"}"}]}`,
		`{"tools":[{"type":"tool_search","execution":"client","parameters":{"type":"object"}}],"input":[{"type":"tool_search_call","call_id":"s","arguments":{"query":"a","query":"b"}}]}`,
		`{"tools":[{"type":"tool_search","execution":"client","parameters":{"type":"string","type":"object"}}],"input":"hello"}`,
		`{"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"output_text","text":"a","text":"b"}]}]}`,
	} {
		_, err := prepareSIWCRequestPlan([]byte(body), siwcTransportHTTP, false, nil)
		var problem *siwcInputError
		require.ErrorAs(t, err, &problem)
		require.Equal(t, "ambiguous_input", problem.code)
	}
	_, err := prepareSIWCRequestPlan([]byte(`{"input":[{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"x\":1,\"x\":2}"}]}`), siwcTransportHTTP, false, nil)
	require.NoError(t, err, "opaque argument strings remain caller data")
}

func TestSIWCPlanRejectsJSONBeyondStandardParserDepth(t *testing.T) {
	body := bytes.NewBufferString(`{"input":`)
	for i := 0; i < 10001; i++ {
		_, _ = body.WriteString(`{"x":`)
	}
	_, _ = body.WriteString(`"hello"`)
	for i := 0; i < 10001; i++ {
		_ = body.WriteByte('}')
	}
	_, _ = body.WriteString(`}`)
	_, err := prepareSIWCRequestPlan(body.Bytes(), siwcTransportHTTP, false, nil)
	var problem *siwcInputError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "invalid_request", problem.code)
}

func TestSIWCForwardPreservesLargeToolResultsWithoutNodeBudget(t *testing.T) {
	parts := `[` + strings.TrimSuffix(strings.Repeat(`{"type":"output_text","text":"x"},`, 11000), ",") + `]`
	object := `{"items":[` + strings.TrimSuffix(strings.Repeat(`1,`, 33000), ",") + `]}`
	for _, output := range []struct{ name, raw string }{{"content_parts", parts}, {"opaque_object", object}} {
		for _, passthrough := range []bool{false, true} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/passthrough=%v/stream=%v", output.name, passthrough, stream), func(t *testing.T) {
					svc, account, upstream := siwcForwardFixture(passthrough)
					c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
					body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%v,"input":[{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":%s}]}`, stream, output.raw))
					_, err := svc.Forward(t.Context(), c, account, body)
					require.NoError(t, err)
					require.Len(t, upstream.Requests, 1)
					require.JSONEq(t, output.raw, gjson.GetBytes(upstream.LastBody, `input.#(type=="function_call_output").output`).Raw)
				})
			}
		}
	}
}

func TestSIWCPlanPreservesLargeAndDeepOpaquePayloads(t *testing.T) {
	properties := bytes.NewBufferString(`{`)
	for i := 0; i < 11000; i++ {
		if i > 0 {
			_ = properties.WriteByte(',')
		}
		fmt.Fprintf(properties, `"p%d":{"type":"integer"}`, i)
	}
	_ = properties.WriteByte('}')
	deep := strings.Repeat(`{"type":"object","properties":{"x":`, 140) + `{"type":"string"}` + strings.Repeat(`}}`, 140)
	for _, schema := range []string{`{"type":"object","properties":` + properties.String() + `}`, deep} {
		body := []byte(`{"model":"gpt-5.4","input":"hello","tools":[{"type":"function","name":"lookup","parameters":` + schema + `}]}`)
		plan, err := prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
		require.NoError(t, err)
		require.JSONEq(t, schema, gjson.GetBytes(plan.body, `input.#(type=="additional_tools").tools.0.parameters`).Raw)
	}
	// 同名字段只是调用方数据；预检不解释 arguments/output/扩展对象内部。
	_, err := prepareSIWCRequestPlan([]byte(`{"input":[{"type":"function_call","call_id":"c","name":"f","arguments":{"x":1,"x":2}},{"type":"function_call_output","call_id":"c","output":{"x":1,"x":2}}],"extension":{"x":1,"x":2}}`), siwcTransportHTTP, false, nil)
	require.NoError(t, err)
}
