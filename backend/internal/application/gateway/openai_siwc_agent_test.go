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

func TestSIWCAgentMessageOpaqueContentStaysRejected(t *testing.T) {
	for _, item := range []string{
		`{"type":"agent_message"}`,
		`{"type":"agent_message","content":" \n "}`,
		`{"type":"agent_message","content":[]}`,
		`{"type":"agent_message","role":42,"content":"private_text"}`,
		`{"type":"agent_message","content":"private_text","unknown":"private_metadata"}`,
		`{"type":"agent_message","encrypted_content":"private_blob","content":"private_text"}`,
		`{"type":"agent_message","content":[{"type":"text","text":"private_text","unknown":true}]}`,
		`{"type":"agent_message","content":[{"type":"text","text":"private_text"},{"type":"input_image","image_url":"private_url"}]}`,
		`{"type":"agent_message","content":[{"type":"input_text","text":"private_header"},{"type":"encrypted_content","encrypted_content":"private_plain prose"}]}`,
	} {
		_, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
		require.NotNil(t, issue)
		require.Equal(t, "opaque_history", issue.code)
		require.NotContains(t, issue.Error(), "private_")
	}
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
