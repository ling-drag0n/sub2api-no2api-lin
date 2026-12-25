//go:build unit

package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAnthropicToResponsesPreservesDocumentsAndToolResultCallID(t *testing.T) {
	req := &AnthropicRequest{
		Model: "gpt-5.4",
		Messages: []AnthropicMessage{
			{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"inspect"},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}},{"type":"document","source":{"type":"url","url":"https://example.test/report.pdf"}},{"type":"document","source":{"type":"text","media_type":"text/plain","data":"plain report"}}]`)},
			{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"toolu_doc","name":"read","input":{}}]`)},
			{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"toolu_doc","content":[{"type":"text","text":"done"},{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}]}]`)},
		},
	}

	out, err := AnthropicToResponses(req)
	require.NoError(t, err)
	items := gjson.ParseBytes(out.Input).Array()
	require.Len(t, items, 4)
	require.Equal(t, "function_call_output", items[2].Get("type").String())
	require.Equal(t, "toolu_doc", items[2].Get("call_id").String())
	require.Equal(t, "done", items[2].Get("output").String())

	content := items[0].Get("content").Array()
	require.Equal(t, "input_file", content[1].Get("type").String())
	require.Equal(t, "data:application/pdf;base64,JVBERi0=", content[1].Get("file_data").String())
	require.Equal(t, "https://example.test/report.pdf", content[2].Get("file_data").String())
	require.Equal(t, "data:text/plain;base64,cGxhaW4gcmVwb3J0", content[3].Get("file_data").String())

	toolMedia := items[3].Get("content").Array()
	require.Equal(t, "input_file", toolMedia[0].Get("type").String())
	require.Equal(t, "data:application/pdf;base64,JVBERi0=", toolMedia[0].Get("file_data").String())
}

func TestAnthropicToChatPreservesDocumentParts(t *testing.T) {
	messages, err := anthropicUserToChatMessages(json.RawMessage(`[
		{"type":"text","text":"inspect"},
		{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"JVBERi0="}}
	]`))
	require.NoError(t, err)
	require.Len(t, messages, 1)

	var parts []ChatContentPart
	require.NoError(t, json.Unmarshal(messages[0].Content, &parts))
	require.Len(t, parts, 2)
	require.Equal(t, "text", parts[0].Type)
	require.Equal(t, "file", parts[1].Type)
	require.NotNil(t, parts[1].File)
	require.Equal(t, "data:application/pdf;base64,JVBERi0=", parts[1].File.FileData)
}
