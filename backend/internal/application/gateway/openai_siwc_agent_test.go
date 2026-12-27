package gateway

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCAgentMessagePreservesWholeTextAsUser(t *testing.T) {
	for _, content := range []string{
		`"  first\nsecond  "`,
		`[{"type":"input_text","text":"  first"},{"type":"text","text":"\n"},{"type":"output_text","text":"second  "}]`,
	} {
		for _, role := range []string{"user", "assistant", "system", "developer"} {
			body := []byte(fmt.Sprintf(`{"input":[{"type":"agent_message","id":"msg_agent","author":"/root/a","recipient":"/root/b","role":%q,"content":%s},{"type":"additional_tools","n":9007199254740993}],"n":9007199254740993}`, role, content))
			original := string(body)
			prepared, issue := prepareSIWCInput(body, false)
			require.Nil(t, issue)
			require.Equal(t, "message", gjson.GetBytes(prepared, "input.0.type").Str)
			require.Equal(t, "user", gjson.GetBytes(prepared, "input.0.role").Str)
			require.Equal(t, "  first\nsecond  ", gjson.GetBytes(prepared, "input.0.content").Str)
			for _, field := range []string{"id", "author", "recipient"} {
				require.False(t, gjson.GetBytes(prepared, "input.0."+field).Exists())
			}
			require.Equal(t, `{"type":"additional_tools","n":9007199254740993}`, gjson.GetBytes(prepared, "input.1").Raw)
			require.Equal(t, "9007199254740993", gjson.GetBytes(prepared, "n").Raw)
			require.Equal(t, original, string(body))
		}
	}
}

func TestSIWCAgentMessageWithoutVisibleTextStaysRejected(t *testing.T) {
	for _, item := range []string{
		`{"type":"agent_message"}`,
		`{"type":"agent_message","content":" \n "}`,
		`{"type":"agent_message","content":[]}`,
		`{"type":"agent_message","role":42,"content":"private_text"}`,
		`{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"private_blob"}]}`,
		`{"type":"agent_message","encrypted_content":"private_blob","content":" "}`,
		`{"type":"agent_message","encrypted_content":"private_blob"}`,
		`{"type":"agent_message","content":[{"type":"input_text","text":42}]}`,
		`{"type":"agent_message","content":[{"type":"unknown_part","text":"private_text"}]}`,
	} {
		_, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
		require.NotNil(t, issue)
		require.Equal(t, "opaque_history", issue.code)
		require.NotContains(t, issue.Error(), "private_")
	}
}

func TestSIWCAgentMessageReplacesOpaqueEnvelopePayload(t *testing.T) {
	const header = "Message Type: NEW_TASK\nTask name: /root/worker\nSender: /root\nPayload:\n"
	item := `{"type":"agent_message","id":"amsg_1","author":"/root","recipient":"/root/worker","status":"completed","phase":"final_answer","internal_chat_message_metadata_passthrough":{"turn_id":"turn-1"},"content":[{"type":"input_text","text":"` + header + `"},{"type":"encrypted_content","encrypted_content":"ALPHA"}]}`
	prepared, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
	require.Nil(t, issue)
	require.Equal(t, "message", gjson.GetBytes(prepared, "input.0.type").Str)
	require.Equal(t, "user", gjson.GetBytes(prepared, "input.0.role").Str)
	require.Equal(t, header, gjson.GetBytes(prepared, "input.0.content.0.text").Str)
	require.Equal(t, siwcOpaqueAgentContentMarker, gjson.GetBytes(prepared, "input.0.content.1.text").Str)
	require.NotContains(t, string(prepared), "ALPHA")
	require.NotContains(t, string(prepared), "encrypted_content")
}

func TestSIWCAgentMessageDoesNotGuessOpaquePayload(t *testing.T) {
	const header = "Message Type: MESSAGE\nTask name: /root/worker\nSender: /root\nPayload:\n"
	for _, payload := range []string{"42", "task-123", "9007199254740993"} {
		t.Run(payload, func(t *testing.T) {
			item := `{"type":"agent_message","author":"/root","recipient":"/root/worker","content":[{"type":"input_text","text":"` + header + `"},{"type":"encrypted_content","encrypted_content":"` + payload + `"}]}`
			prepared, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
			require.Nil(t, issue)
			require.Equal(t, header, gjson.GetBytes(prepared, "input.0.content.0.text").Str)
			require.Equal(t, siwcOpaqueAgentContentMarker, gjson.GetBytes(prepared, "input.0.content.1.text").Str)
			require.NotContains(t, string(prepared), payload)
		})
	}
}

func TestSIWCAgentMessageReplacesVisibleTopLevelOpaquePayload(t *testing.T) {
	for _, item := range []string{
		`{"type":"agent_message","author":"/root","recipient":"/root/worker","content":[{"type":"input_text","text":"Payload:\n"},{"type":"encrypted_content","encrypted_content":"opaque"}]}`,
		`{"type":"agent_message","author":"/root","recipient":"/root/worker","content":[{"type":"input_text","text":"Message Type: NEW_TASK\nTask name: /root/worker\nSender: /root\nPayload:\n"},{"type":"encrypted_content","encrypted_content":"gAAAAABopaque"}]}`,
		`{"type":"agent_message","author":"/root","recipient":"/root/worker","content":[{"type":"input_text","text":"Message Type: NEW_TASK\nTask name: /root/worker\nSender: /root\nPayload:\n"},{"type":"encrypted_content","encrypted_content":"YWJjZGVmZ2hpamtsbW5vcA=="}]}`,
		`{"type":"agent_message","author":"/root","recipient":"/root/worker","encrypted_content":"opaque","content":"visible header"}`,
	} {
		prepared, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
		require.Nil(t, issue)
		require.Contains(t, string(prepared), siwcOpaqueAgentContentMarker)
		require.NotContains(t, string(prepared), "opaque")
		require.NotContains(t, string(prepared), "gAAAAABopaque")
		require.NotContains(t, string(prepared), "YWJjZGVmZ2hpamtsbW5vcA==")
	}
}

func TestSIWCAgentMessageRejectsUnknownMetadata(t *testing.T) {
	for _, item := range []string{
		`{"type":"agent_message","metadata":{"opaque":true},"author":"/root","content":"visible text"}`,
		`{"type":"agent_message","id":42,"author":"/root","content":"visible text"}`,
	} {
		_, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
		require.NotNil(t, issue)
		require.Equal(t, "opaque_history", issue.code)
		require.NotContains(t, issue.Error(), "opaque")
	}
}

func TestSIWCAgentMessagePreservesMediaParts(t *testing.T) {
	item := `{"type":"agent_message","status":"completed","phase":"final_answer","content":[{"type":"input_text","text":"inspect this"},{"type":"input_image","image_url":"data:image/png;base64,AA=="},{"type":"input_file","file_data":"data:application/pdf;base64,AA=="}]}`
	prepared, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
	require.Nil(t, issue)
	require.Equal(t, "message", gjson.GetBytes(prepared, "input.0.type").Str)
	require.Equal(t, "user", gjson.GetBytes(prepared, "input.0.role").Str)
	require.Equal(t, "inspect this", gjson.GetBytes(prepared, "input.0.content.0.text").Str)
	require.Equal(t, "input_image", gjson.GetBytes(prepared, "input.0.content.1.type").Str)
	require.Equal(t, "input_file", gjson.GetBytes(prepared, "input.0.content.2.type").Str)
}

func TestSIWCAgentMessagePreservesEnvelopePayloadAndMedia(t *testing.T) {
	const header = "Message Type: MESSAGE\nTask name: /root/worker\nSender: /root\nPayload:\n"
	item := `{"type":"agent_message","author":"/root","recipient":"/root/worker","content":[{"type":"input_text","text":"` + header + `"},{"type":"encrypted_content","encrypted_content":"ALPHA"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`
	prepared, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
	require.Nil(t, issue)
	require.Equal(t, header, gjson.GetBytes(prepared, "input.0.content.0.text").Str)
	require.Equal(t, siwcOpaqueAgentContentMarker, gjson.GetBytes(prepared, "input.0.content.1.text").Str)
	require.Equal(t, "input_image", gjson.GetBytes(prepared, "input.0.content.2.type").Str)
	require.NotContains(t, string(prepared), "ALPHA")
	require.NotContains(t, string(prepared), "encrypted_content")
}

func TestSIWCAgentMessageOfficialOpaqueFixtureKeepsFollowingInput(t *testing.T) {
	const header = "Message Type: NEW_TASK\nTask name: /root/worker\nSender: /root\nPayload:\n"
	body := []byte(`{"input":[` +
		`{"type":"agent_message","author":"/root","recipient":"/root/worker","content":[{"type":"input_text","text":"` + header + `"},{"type":"encrypted_content","encrypted_content":"opaque-agent-message"}]},` +
		`{"type":"message","role":"user","content":"Now check the fix"}]}`)
	prepared, issue := prepareSIWCInput(body, false)
	require.Nil(t, issue)
	require.Equal(t, header, gjson.GetBytes(prepared, "input.0.content.0.text").Str)
	require.Equal(t, siwcOpaqueAgentContentMarker, gjson.GetBytes(prepared, "input.0.content.1.text").Str)
	require.Equal(t, "Now check the fix", gjson.GetBytes(prepared, "input.1.content").Str)
	require.NotContains(t, string(prepared), "opaque-agent-message")
}

func TestSIWCAgentPlaintextCompatRewritesOnlyAgentContent(t *testing.T) {
	const header = "Message Type: MESSAGE\nTask name: /root/worker\nSender: /root\nPayload:\n"
	body := []byte(`{"input":[` +
		`{"type":"agent_message","content":[{"type":"input_text","text":"` + header + `"},{"type":"encrypted_content","encrypted_content":"ALPHA"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]},` +
		`{"type":"reasoning","encrypted_content":"REASONING_CIPHER","summary":[]}]}`)
	prepared, issue := prepareSIWCInputWithOptions(body, false, siwcRequestOptions{agentPlaintextCompat: true})
	require.Nil(t, issue)
	require.Equal(t, header, gjson.GetBytes(prepared, "input.0.content.0.text").Str)
	require.Equal(t, "ALPHA", gjson.GetBytes(prepared, "input.0.content.1.text").Str)
	require.Equal(t, "input_image", gjson.GetBytes(prepared, "input.0.content.2.type").Str)
	require.Equal(t, "REASONING_CIPHER", gjson.GetBytes(prepared, "input.1.encrypted_content").Str)
	require.NotContains(t, string(prepared), siwcOpaqueAgentContentMarker)
}

func TestSIWCAgentPlaintextCompatHandlesTopLevelAndOpaqueOnly(t *testing.T) {
	for _, item := range []string{
		`{"type":"agent_message","content":"visible","encrypted_content":"ALPHA"}`,
		`{"type":"agent_message","encrypted_content":"ALPHA"}`,
		`{"type":"agent_message","content":[{"type":"encrypted_content","encrypted_content":"ALPHA"}]}`,
	} {
		prepared, issue := prepareSIWCInputWithOptions([]byte(`{"input":[`+item+`]}`), false, siwcRequestOptions{agentPlaintextCompat: true})
		require.Nil(t, issue)
		require.Contains(t, string(prepared), "ALPHA")
		require.NotContains(t, string(prepared), "encrypted_content")
		require.NotContains(t, string(prepared), siwcOpaqueAgentContentMarker)
	}
}

func TestSIWCAgentPlaintextCompatUsesAccountExtra(t *testing.T) {
	_, account, _ := siwcForwardFixture(false)
	account.Extra = map[string]any{siwcAgentPlaintextCompatExtraKey: true}
	body := []byte(`{"input":[{"type":"agent_message","content":[{"type":"input_text","text":"Payload:\n"},{"type":"encrypted_content","encrypted_content":"ALPHA"}]}]}`)
	prepared, err := prepareSIWCHTTPRequest(nil, account, body, siwcTransportHTTP)
	require.NoError(t, err)
	require.Equal(t, "Payload:\nALPHA", gjson.GetBytes(prepared, "input.0.content").Str)
	require.NotContains(t, string(prepared), "encrypted_content")
	require.NotContains(t, string(prepared), siwcOpaqueAgentContentMarker)
}

func TestSIWCAgentPlaintextCompatAppliesFinalWireAndWebSocketNormalization(t *testing.T) {
	_, account, _ := siwcForwardFixture(false)
	account.Extra = map[string]any{siwcAgentPlaintextCompatExtraKey: true}
	item := `{"type":"agent_message","content":[{"type":"input_text","text":"Payload:\n"},{"type":"encrypted_content","encrypted_content":"ALPHA"}]}`
	body := []byte(`{"input":[` + item + `]}`)
	wire, err := normalizeOpenAISIWCBody(body, false, false, account)
	require.NoError(t, err)
	require.Equal(t, "Payload:\nALPHA", gjson.GetBytes(wire, "input.0.content").Str)
	require.NotContains(t, string(wire), "encrypted_content")

	frame := []byte(`{"type":"conversation.item.create","item":` + item + `}`)
	normalized, issue := normalizeSIWCWSConversationItemWithOptions(frame, siwcRequestOptionsForAccount(account))
	require.Nil(t, issue)
	require.Equal(t, "message", gjson.GetBytes(normalized, "item.type").Str)
	require.Equal(t, "Payload:\nALPHA", gjson.GetBytes(normalized, "item.content").Str)
}

func TestSIWCAgentMessageReferencesAreNotRebound(t *testing.T) {
	const agent = `{"type":"agent_message","id":"msg_agent","content":"fixture"}`
	for _, reference := range []string{`{"type":"item_reference","id":"msg_agent"}`, `{"id":"msg_agent"}`} {
		for _, continuation := range []bool{false, true} {
			for _, input := range []string{agent + "," + reference, reference + "," + agent} {
				_, issue := prepareSIWCInput([]byte(`{"input":[`+input+`]}`), continuation)
				require.NotNil(t, issue)
				require.Equal(t, "unresolved_reference", issue.code)
				require.NotContains(t, issue.Error(), "msg_agent")
			}
		}
	}
}
