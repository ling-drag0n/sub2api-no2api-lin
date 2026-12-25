package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRestoreResponsesClientToolPayloadPreservesNumbersAndUnknownFields(t *testing.T) {
	payload := []byte(`{"response":{"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","arguments":"{\"query\":\"git\"}","opaque_counter":9007199254740993}]},"provider_meta":{"large":9007199254740995}}`)
	restored, changed, err := RestoreResponsesClientToolPayload(payload, ResponsesClientToolMapping{ToolSearch: true})
	require.NoError(t, err)
	require.True(t, changed)
	require.Contains(t, string(restored), `"type":"tool_search_call"`)
	require.Contains(t, string(restored), `9007199254740993`)
	require.Contains(t, string(restored), `9007199254740995`)
	require.Contains(t, string(restored), `"opaque_counter"`)
}

func TestRestoreResponsesClientToolPayloadDoesNotRewriteOpaqueMetadata(t *testing.T) {
	payload := []byte(`{"output":[{"type":"message","provider_metadata":{"type":"function_call","name":"tool_search","arguments":"{}","large":9007199254740993}}],"provider_meta":{"type":"function_call","name":"tool_search","arguments":"{}","large":9007199254740995}}`)
	restored, changed, err := RestoreResponsesClientToolPayload(payload, ResponsesClientToolMapping{ToolSearch: true})
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, string(payload), string(restored))
}

func TestRestoreResponsesClientToolPayloadRewritesOnlyDirectOutputItems(t *testing.T) {
	payload := []byte(`{"response":{"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","arguments":"{\"query\":\"git\"}","provider_metadata":{"type":"function_call","name":"tool_search","arguments":"{}","large":9007199254740993}}]},"large":9007199254740995}`)
	restored, changed, err := RestoreResponsesClientToolPayload(payload, ResponsesClientToolMapping{ToolSearch: true})
	require.NoError(t, err)
	require.True(t, changed)
	require.Contains(t, string(restored), `"type":"tool_search_call"`)
	require.JSONEq(t, `{"type":"function_call","name":"tool_search","arguments":"{}","large":9007199254740993}`, gjson.GetBytes(restored, "response.output.0.provider_metadata").Raw)
	require.Contains(t, string(restored), `9007199254740995`)
}

func TestRestoreResponsesClientToolPayloadDoesNotConvertNamespacedToolSearchName(t *testing.T) {
	for _, namespace := range []string{`"team"`, `""`, `null`} {
		payload := []byte(`{"type":"response.completed","response":{"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","namespace":` + namespace + `,"arguments":"{}"}]}}`)
		restored, changed, err := RestoreResponsesClientToolPayload(payload, ResponsesClientToolMapping{ToolSearch: true})
		require.NoError(t, err)
		require.False(t, changed)
		require.JSONEq(t, string(payload), string(restored))
	}
}

func TestResponsesClientToolStreamRestorerDoesNotConvertNamespacedToolSearch(t *testing.T) {
	for _, namespace := range []string{`"team"`, `""`, `null`} {
		restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{ToolSearch: true})
		added := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","namespace":` + namespace + `,"arguments":"{}"}}`)
		events, changed, err := restorer.RestoreEvent(added)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, string(added), string(events[0]))

		delta := []byte(`{"type":"response.function_call_arguments.delta","sequence_number":1,"output_index":0,"name":"tool_search","delta":"{}"}`)
		events, changed, err = restorer.RestoreEvent(delta)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, string(delta), string(events[0]))
	}
}

func TestResponsesClientToolStreamRestorerPreservesOpaqueEventFields(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{ToolSearch: true})
	added := []byte(`{"type":"response.output_item.added","sequence_number":0,"output_index":0,"opaque_counter":9007199254740993,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","arguments":"{}","provider_meta":{"n":9007199254740995}}}`)
	events, changed, err := restorer.RestoreEvent(added)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, events, 1)
	require.Contains(t, string(events[0]), `"type":"tool_search_call"`)
	require.Contains(t, string(events[0]), `9007199254740993`)
	require.Contains(t, string(events[0]), `9007199254740995`)
	require.NotContains(t, string(events[0]), `"name":"tool_search"`)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(events[0], &decoded))
	require.Equal(t, "response.output_item.added", decoded["type"])
}

func TestResponsesClientToolStreamRestorerLeavesOpaqueEventUntouched(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{ToolSearch: true})
	payload := []byte(`{"type":"response.output_text.delta","sequence_number":0,"delta":"ok","opaque_counter":9007199254740993}`)
	events, changed, err := restorer.RestoreEvent(payload)
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, string(payload), string(events[0]))
}

func TestResponsesClientToolStreamRestorerTypedTerminalKeepsNamespacedSearch(t *testing.T) {
	restorer := NewResponsesClientToolStreamRestorer(ResponsesClientToolMapping{ToolSearch: true})
	events := restorer.Restore(ResponsesStreamEvent{
		Type: "response.completed",
		Response: &ResponsesResponse{Output: []ResponsesOutput{{
			Type:      "function_call",
			ID:        "fc_1",
			CallID:    "call_1",
			Name:      "tool_search",
			Namespace: "team",
			Arguments: "{}",
		}}},
	})
	require.Len(t, events, 1)
	require.Equal(t, "function_call", events[0].Response.Output[0].Type)
	require.Equal(t, "team", events[0].Response.Output[0].Namespace)
}
