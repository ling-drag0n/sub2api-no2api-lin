package gateway

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// This fixture models the item families named by the SIWC upstream error. It
// deliberately keeps tool calls paired so failures identify an unsupported
// type rather than an incomplete history.
func TestSIWCUpstreamSupportedItemFamiliesReachFinalWire(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":[
        {"type":"message","role":"developer","content":"rules"},
        {"type":"message","role":"user","content":[{"type":"input_text","text":"hello"},{"type":"input_image","image_url":"data:image/png;base64,fixture"},{"type":"input_file","file_data":"data:application/pdf;base64,fixture"}]},
        {"type":"reasoning","encrypted_content":"opaque","summary":[]},
        {"type":"compaction_trigger"},
        {"type":"compaction","encrypted_content":"opaque"},
        {"type":"compaction_summary","encrypted_content":"opaque"},
        {"type":"web_search_call","id":"ws_1","action":{"type":"search","query":"fixture"}},
        {"type":"function_call","call_id":"fn_1","name":"lookup","arguments":"{}"},
        {"type":"function_call_output","call_id":"fn_1","output":"result"},
        {"type":"custom_tool_call","call_id":"custom_1","name":"patch","input":"diff"},
        {"type":"custom_tool_call_output","call_id":"custom_1","output":"applied"},
        {"type":"programmatic_tool_call","id":"ptc_1","content":[{"type":"native_only"}]},
        {"type":"programmatic_tool_call_output","output":{"ok":true}}
    ]}`)

	plan, err := prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	for _, kind := range []string{
		"message", "reasoning", "compaction_trigger", "compaction", "compaction_summary", "web_search_call",
		"function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output",
		"programmatic_tool_call", "programmatic_tool_call_output",
	} {
		require.True(t, gjson.GetBytes(plan.body, `input.#(type=="`+kind+`")`).Exists(), kind)
	}
	require.Equal(t, "data:image/png;base64,fixture", gjson.GetBytes(plan.body, "input.1.content.1.image_url").String())
	require.Equal(t, "data:application/pdf;base64,fixture", gjson.GetBytes(plan.body, "input.1.content.2.file_data").String())
}

func TestSIWCCompactionTriggerReachesWebSocketWire(t *testing.T) {
	account := &domain.Account{
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode": domain.OpenAIAuthModeSIWC,
		},
	}
	body := []byte(`{"model":"gpt-5.4","stream":true,"input":[{"type":"message","role":"user","content":"compact"},{"type":"compaction_trigger"}]}`)

	wire, err := prepareSIWCWSInput(account, body, false)
	require.NoError(t, err)
	require.Equal(t, "compaction_trigger", gjson.GetBytes(wire, "input.1.type").String())
}

func TestSIWCToolSearchClientPairReachesFinalWire(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","tools":[{"type":"tool_search","execution":"client","parameters":{"type":"object"}},{"type":"function","name":"lookup","parameters":{"type":"object"}}],"input":[
        {"type":"tool_search_call","call_id":"search_1","execution":"client","arguments":{"query":"fixture"}},
        {"type":"tool_search_output","call_id":"search_1","execution":"client","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}
    ]}`)

	plan, err := prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	// Client-side search is intentionally lowered to a normal function pair
	// before the SIWC upstream sees it.
	require.Equal(t, "additional_tools", gjson.GetBytes(plan.body, "input.0.type").String())
	require.Equal(t, "function_call", gjson.GetBytes(plan.body, "input.1.type").String())
	require.Equal(t, "function_call_output", gjson.GetBytes(plan.body, "input.2.type").String())
}

func TestSIWCUnsupportedInputFamiliesAreRejectedBeforeDispatch(t *testing.T) {
	for _, kind := range []string{"mcp_tool_call", "mcp_tool_call_output", "local_shell_call", "tool_call"} {
		t.Run(kind, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","input":[{"type":"` + kind + `"}]}`)
			_, err := prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
			var problem *siwcInputError
			require.ErrorAs(t, err, &problem)
			require.Equal(t, "unsupported_input", problem.code)
		})
	}
}

func TestSIWCNativeCompactionAndTimingItemsReachFinalWire(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"compact"},{"type":"compaction_trigger"},{"type":"timing","duration_ms":12}]}`)
	plan, err := prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	require.Equal(t, "compaction_trigger", gjson.GetBytes(plan.body, "input.1.type").String())
	require.Equal(t, "timing", gjson.GetBytes(plan.body, "input.2.type").String())
}
