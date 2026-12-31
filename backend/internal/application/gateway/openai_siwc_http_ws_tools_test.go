package gateway

import (
	"fmt"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func forwardSIWCHTTPWSToolTurn(t *testing.T, svc *OpenAIGatewayService, account *domain.Account, body []byte) (*domain.OpenAIForwardResult, string, error) {
	t.Helper()
	c, recorder := newHTTPWSSessionFlowContext()
	c.Set("api_key", &domain.APIKey{ID: 73, UserID: 19})
	hash, source := svc.GenerateResponsesSessionHashForRequest(c, nil, body)
	defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
	require.Equal(t, "header", source)
	result, err := svc.Forward(c.Request.Context(), c, account, body)
	return result, recorder.Body.String(), err
}

func TestSIWCHTTPWSFunctionOutputContinuesOnSameSocket(t *testing.T) {
	const (
		tools  = `,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
		call   = `{"type":"function_call","id":"fc_lookup","status":"completed","call_id":"call_lookup","name":"lookup","arguments":"{}"}`
		output = `{"type":"function_call_output","call_id":"call_lookup","output":"tool result"}`
	)
	conn := newHTTPWSSessionFlowConn(
		httpWSSessionFlowCompleted("resp_lookup", "["+call+"]"),
		httpWSSessionFlowCompleted("resp_final", "["+httpWSSessionFlowAnswerTwo+"]"),
	)
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
	account.Credentials["auth_mode"] = "siwc"
	for _, input := range []string{httpWSSessionFlowUserOne, httpWSSessionFlowUserOne + "," + call + "," + output} {
		result, _, err := forwardSIWCHTTPWSToolTurn(t, svc, account, httpWSSessionFlowRequest("["+input+"]", tools))
		require.NoError(t, err)
		require.True(t, result.OpenAIWSMode)
	}
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, upstream.Requests)
	frames := conn.payloads()
	require.Len(t, frames, 2)
	require.Equal(t, "lookup", gjson.GetBytes(frames[0], `input.#(type=="additional_tools").tools.0.name`).Str)
	require.Equal(t, "resp_lookup", gjson.GetBytes(frames[1], "previous_response_id").Str)
	require.JSONEq(t, "["+output+"]", gjson.GetBytes(frames[1], "input").Raw)
}

func TestSIWCHTTPWSRestoresClientToolSearch(t *testing.T) {
	const call = `{"type":"function_call","id":"fc_search","call_id":"call_s","name":"tool_search","arguments":"{\"query\":\"git\"}","status":"completed"}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_search", "["+call+"]"))
			svc, account, _, upstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Credentials["auth_mode"] = "siwc"
			body := fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"tools":[%s],"input":[%s]}`, stream, siwcSearchTestDeclaration, httpWSSessionFlowUserOne)
			result, reply, err := forwardSIWCHTTPWSToolTurn(t, svc, account, []byte(body))
			require.NoError(t, err)
			require.True(t, result.OpenAIWSMode)
			require.Empty(t, upstream.Requests)
			frames := conn.payloads()
			require.Len(t, frames, 1)
			tool := gjson.GetBytes(frames[0], `input.#(type=="additional_tools").tools.0`)
			require.Equal(t, "function", tool.Get("type").Str)
			require.Equal(t, "tool_search", tool.Get("name").Str)
			if stream {
				event := findSSEEvent(t, collectSSEDataPayloads(t, reply), "response.completed", "")
				reply = gjson.Get(event, "response").Raw
			}
			item := gjson.Get(reply, "output.0")
			require.Equal(t, "tool_search_call", item.Get("type").Str)
			require.Equal(t, "client", item.Get("execution").Str)
			require.Equal(t, "call_s", item.Get("call_id").Str)
			require.Equal(t, "git", item.Get("arguments.query").Str)
		})
	}
}

func TestSIWCHTTPWSMeteredFailureDoesNotReplay(t *testing.T) {
	conn := newHTTPWSSessionFlowConn(`{"type":"error","error":{"code":"server_is_overloaded","message":"busy"},"usage":{"input_tokens":2048,"input_tokens_details":{"cached_tokens":1536},"output_tokens":3}}`)
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, conn)
	account.Credentials["auth_mode"] = "siwc"
	result, _, err := forwardSIWCHTTPWSToolTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	require.Error(t, err)
	require.NotNil(t, result)
	require.False(t, result.SucceededForScheduling())
	require.Equal(t, 2048, result.Usage.InputTokens)
	require.Equal(t, 1536, result.Usage.CacheReadInputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)
	require.Equal(t, 1, dialer.callCount())
	require.Len(t, conn.payloads(), 1)
	require.Empty(t, upstream.Requests)
}

func TestSIWCHTTPWSLeavesExplicitToolsAndErrorPositionsIntact(t *testing.T) {
	const tool = `{"type":"function","name":"lookup"}`
	const group = `{"type":"additional_tools","tools":[` + tool + `]}`
	const extra = `,"tools":[` + tool + `]`
	opts := siwcRequestOptions{prefixGeneratedTools: true}
	body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+","+group+"]", extra)
	plan, err := prepareSIWCRequestPlanWithOptions(body, siwcTransportWebSocket, false, nil, opts)
	require.NoError(t, err)
	require.JSONEq(t, group, gjson.GetBytes(plan.body, "input.1").Raw)
	body = httpWSSessionFlowRequest(`[{"type":"function_call_output","call_id":"call_a","output":"orphan"}]`, extra)
	_, err = prepareSIWCRequestPlanWithOptions(body, siwcTransportWebSocket, false, nil, opts)
	var problem *siwcInputError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "input[0].call_id", problem.param)
}

func TestSIWCHTTPWSRejectionKeepsMeteringAndPrice(t *testing.T) {
	const rejected = `{"error":{"code":"subscription_sharing_unsupported_capability"},`
	for _, tc := range []struct {
		name, usage   string
		input, images int
	}{
		{"tokens", `"type":"error","usage":{"input_tokens":17}`, 17, 0},
		{"no_type", `"usage":{"input_tokens":17}`, 17, 0},
		{"status_only", `"status":400,"usage":{"input_tokens":17}`, 17, 0},
		{"image_only", `"type":"error","tool_usage":{"image_gen":{"images":1}}`, 0, 1},
		{"tool_started", `"type":"error","tool_usage":{"web_search":{"requests":1}}`, 0, 0},
		{"partial_output", `"type":"error","output_text":"partial"`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(rejected + tc.usage + "}")
			svc, account, _, upstream := newHTTPWSSessionFlowFixture(t, conn)
			account.Credentials["auth_mode"] = "siwc"
			account.Credentials["model_mapping"] = map[string]any{"gpt-5.6": "gpt-5.4"}
			result, _, err := forwardSIWCHTTPWSToolTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			var rejection *siwcRejection
			require.ErrorAs(t, err, &rejection)
			require.Empty(t, upstream.Requests)
			require.Len(t, conn.payloads(), 1)
			require.NotNil(t, result)
			require.False(t, result.SucceededForScheduling())
			require.Equal(t, tc.input, result.Usage.InputTokens)
			require.Equal(t, tc.images, result.ImageCount)
			require.Equal(t, "gpt-5.4", result.UpstreamModel)
			require.Equal(t, "gpt-5.4", result.BillingModel)
		})
	}
}

func TestSIWCHTTPWSEmptyParentAllowsFailover(t *testing.T) {
	for _, parent := range []string{"null", `""`} {
		t.Run(parent, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(`{"type":"error","status":400,"error":{"code":"subscription_sharing_unsupported_capability"}}`)
			svc, account, _, _ := newHTTPWSSessionFlowFixture(t, conn)
			account.Credentials["auth_mode"] = "siwc"
			body := httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"previous_response_id":`+parent)
			_, _, err := forwardSIWCHTTPWSToolTurn(t, svc, account, body)
			var failover *domain.UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
		})
	}
}
