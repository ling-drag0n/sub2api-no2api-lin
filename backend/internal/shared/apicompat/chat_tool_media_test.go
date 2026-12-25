package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChatToolMedia_PreservesTextAndMedia(t *testing.T) {
	for _, role := range []string{"tool", "function"} {
		t.Run(role, func(t *testing.T) {
			message := ChatMessage{
				Role:       role,
				ToolCallID: "call_media",
				Name:       "legacy_media",
				Content:    json.RawMessage(`[{"type":"text","text":"before"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}},{"type":"text","text":"after"}]`),
			}
			items := convertChatToolMediaItems(t, message)

			require.Len(t, items, 2)
			assert.Equal(t, "function_call_output", items[0].Type)
			assert.Equal(t, "call_media", items[0].CallID)
			assert.Equal(t, "beforeafter", items[0].Output)
			assert.Equal(t, "message", items[1].Type)
			assert.Equal(t, "user", items[1].Role)

			var parts []ResponsesContentPart
			require.NoError(t, json.Unmarshal(items[1].Content, &parts))
			require.Len(t, parts, 1)
			assert.Equal(t, "input_image", parts[0].Type)
			assert.Equal(t, "data:image/png;base64,AAAA", parts[0].ImageURL)
		})
	}
}

func TestChatToolMedia_PreservesFileAndMediaOrder(t *testing.T) {
	message := ChatMessage{
		Role:       "tool",
		ToolCallID: "call_files",
		Content:    json.RawMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}},{"type":"file","file":{"filename":"report.pdf","file_id":"file_123"}},{"type":"file","file":{"filename":"data.csv","file_data":"data:text/csv;base64,YQ=="}}]`),
	}
	items := convertChatToolMediaItems(t, message)

	require.Len(t, items, 2)
	assert.Equal(t, "(empty)", items[0].Output)
	var parts []ResponsesContentPart
	require.NoError(t, json.Unmarshal(items[1].Content, &parts))
	require.Len(t, parts, 3)
	assert.Equal(t, "input_image", parts[0].Type)
	assert.Equal(t, "input_file", parts[1].Type)
	assert.Equal(t, "report.pdf", parts[1].Filename)
	assert.Equal(t, "file_123", parts[1].FileID)
	assert.Equal(t, "input_file", parts[2].Type)
	assert.Equal(t, "data:text/csv;base64,YQ==", parts[2].FileData)
}

func TestChatToolMedia_EmptyAndTextOnlyRemainFunctionOutputs(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
		output  string
	}{
		{name: "empty", content: `""`, output: "(empty)"},
		{name: "text", content: `"plain result"`, output: "plain result"},
		{name: "unsupported media", content: `[{"type":"image_url","image_url":{"url":""}}]`, output: "(empty)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			items := convertChatToolMediaItems(t, ChatMessage{
				Role:       "tool",
				ToolCallID: "call_plain",
				Content:    json.RawMessage(tc.content),
			})
			require.Len(t, items, 1)
			assert.Equal(t, tc.output, items[0].Output)
		})
	}
}

func TestChatToolMedia_PreservesLegacyAndParallelCallIDs(t *testing.T) {
	legacy := ChatMessage{
		Role: "assistant",
		FunctionCall: &ChatFunctionCall{
			Name:      "legacy_media",
			Arguments: `{}`,
		},
	}
	parallel := ChatMessage{
		Role: "assistant",
		ToolCalls: []ChatToolCall{
			{ID: "call_a", Type: "function", Function: ChatFunctionCall{Name: "a", Arguments: `{}`}},
			{ID: "call_b", Type: "function", Function: ChatFunctionCall{Name: "b", Arguments: `{}`}},
		},
	}
	req := &ChatCompletionsRequest{Model: "gpt-4o", ParallelToolCalls: boolPtr(true), Messages: []ChatMessage{
		legacy,
		{Role: "function", Name: "legacy_media", Content: json.RawMessage(`[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]`)},
		parallel,
		{Role: "tool", ToolCallID: "call_a", Content: json.RawMessage(`"a"`)},
		{Role: "tool", ToolCallID: "call_b", Content: json.RawMessage(`[{"type":"file","file":{"file_id":"file_b"}}]`)},
	}}
	resp, err := ChatCompletionsToResponses(req)
	require.NoError(t, err)
	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))

	var outputs []ResponsesInputItem
	for _, item := range items {
		if item.Type == "function_call_output" {
			outputs = append(outputs, item)
		}
	}
	require.Len(t, outputs, 3)
	assert.Equal(t, "call_legacy_1", outputs[0].CallID)
	assert.Equal(t, "call_a", outputs[1].CallID)
	assert.Equal(t, "call_b", outputs[2].CallID)
}

func convertChatToolMediaItems(t *testing.T, message ChatMessage) []ResponsesInputItem {
	t.Helper()
	req := &ChatCompletionsRequest{Model: "gpt-4o", Messages: []ChatMessage{message}}
	resp, err := ChatCompletionsToResponses(req)
	require.NoError(t, err)
	var items []ResponsesInputItem
	require.NoError(t, json.Unmarshal(resp.Input, &items))
	return items
}
