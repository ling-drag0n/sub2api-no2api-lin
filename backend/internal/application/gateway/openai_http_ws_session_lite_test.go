package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/stretchr/testify/require"
)

func TestHTTPWSSessionLiteHeaderAndFrameAgree(t *testing.T) {
	for _, model := range []string{"gpt-5.6", "gpt-5.5"} {
		t.Run(model, func(t *testing.T) {
			dialer := &openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: [][]byte{[]byte(httpWSSessionFlowCompleted("resp_lite", "[]"))}}}
			svc, account, _, httpUpstream := newHTTPWSSessionFlowFixture(t)
			svc.openaiWSPool.SetClientDialerForTest(dialer)
			c, _ := newHTTPWSSessionFlowContext()
			c.Request.Header.Set(gatewayprotocol.ResponsesLiteHeader, "true")
			body := strings.Replace(string(httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", "")), "gpt-5.6", model, 1)
			result, err := svc.Forward(t.Context(), c, account, []byte(body))
			require.NoError(t, err)
			require.True(t, result.OpenAIWSMode)
			require.Empty(t, httpUpstream.Requests)
			frame := dialer.conn.lastWrite
			lite := frame["model"] != "gpt-5.5"
			require.Equal(t, lite, isOpenAIResponsesLiteHeader(dialer.lastHeaders.Get(gatewayprotocol.ResponsesLiteHeader)))
			metadata, _ := frame["client_metadata"].(map[string]any)
			require.Equal(t, lite, metadata[gatewayprotocol.ResponsesLiteWSMetadataKey] == "true")
		})
	}
}

func TestHTTPWSSessionResponsesLiteMetadataOnlyKeepsStableModeMarker(t *testing.T) {
	marker, err := json.Marshal(map[string]string{gatewayprotocol.ResponsesLiteWSMetadataKey: "true"})
	require.NoError(t, err)
	require.True(t, httpWSSessionResponsesLiteMetadata(marker))
	require.True(t, httpWSSessionResponsesLiteMetadata(json.RawMessage(`{"ws_request_header_x_openai_internal_codex_responses_lite":true}`)))
	require.False(t, httpWSSessionResponsesLiteMetadata(json.RawMessage(`{"ws_request_header_x_openai_internal_codex_responses_lite":"false"}`)))
	require.False(t, httpWSSessionResponsesLiteMetadata(json.RawMessage(`{"session_id":"same-session"}`)))

}

func TestPlanHTTPWSSessionTurnSeparatesResponsesLiteFromStandard(t *testing.T) {
	standard := []byte(`{"model":"gpt-5","instructions":"stable","input":[{"type":"message","role":"user","content":"hello"}]}`)
	checkpoint := sessionPlanCheckpoint(t, standard, "scope-a", "resp-standard")

	lite := []byte(`{"model":"gpt-5","instructions":"stable","client_metadata":{"session_id":"same-session","ws_request_header_x_openai_internal_codex_responses_lite":"true"},"input":[{"type":"message","role":"user","content":"hello"},{"type":"message","role":"assistant","content":"ok"},{"type":"message","role":"user","content":"next"}]}`)
	plan, err := PlanHTTPWSSessionTurn(lite, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.False(t, plan.Delta)
	require.Equal(t, "request_shape_changed", plan.Reason)
	require.JSONEq(t, string(lite), string(plan.Payload))
}

func TestPlanHTTPWSSessionTurnPreservesResponsesLiteMetadataOnDelta(t *testing.T) {
	first := []byte(`{"model":"gpt-5","client_metadata":{"session_id":"same-session","ws_request_header_x_openai_internal_codex_responses_lite":"true"},"input":[{"type":"message","role":"user","content":"hello"}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-lite")
	next := []byte(`{"model":"gpt-5","client_metadata":{"session_id":"same-session","x-codex-turn-metadata":"{\"turn_id\":\"next\"}","ws_request_header_x_openai_internal_codex_responses_lite":"true"},"input":[{"type":"message","role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"type":"message","role":"user","content":"next"}]}`)

	plan, err := PlanHTTPWSSessionTurn(next, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp-lite", plan.PreviousResponseID)
	require.Equal(t, "true", responsesLiteMetadataValue(t, plan.Payload))
}

func TestPlanHTTPWSSessionTurnIgnoresNonLiteClientMetadataForShape(t *testing.T) {
	first := []byte(`{"model":"gpt-5","client_metadata":{"session_id":"first"},"input":[{"type":"message","role":"user","content":"hello"}]}`)
	checkpoint := sessionPlanCheckpoint(t, first, "scope-a", "resp-standard")
	next := []byte(`{"model":"gpt-5","client_metadata":{"session_id":"second","x-codex-turn-metadata":"{\"turn_id\":\"next\"}"},"input":[{"type":"message","role":"user","content":"hello"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]},{"type":"message","role":"user","content":"next"}]}`)

	plan, err := PlanHTTPWSSessionTurn(next, "scope-a", 7, &checkpoint)
	require.NoError(t, err)
	require.True(t, plan.Delta)
	require.Equal(t, "resp-standard", plan.PreviousResponseID)
}

func responsesLiteMetadataValue(t *testing.T, payload []byte) string {
	t.Helper()
	var object map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &object))
	var metadata map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(object["client_metadata"], &metadata))
	var value string
	require.NoError(t, json.Unmarshal(metadata[gatewayprotocol.ResponsesLiteWSMetadataKey], &value))
	return value
}
