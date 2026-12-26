package gateway

import (
	"fmt"
	"strings"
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
		`{"type":"agent_message","content":[{"type":"input_image","image_url":"private_url"}]}`,
	} {
		_, issue := prepareSIWCInput([]byte(`{"input":[`+item+`]}`), false)
		require.NotNil(t, issue)
		require.Equal(t, "opaque_history", issue.code)
		require.NotContains(t, issue.Error(), "private_")
	}
}

func TestSIWCAgentMessageExtractsVisibleTextFromOpaqueParts(t *testing.T) {
	items := make([]string, 0, 7)
	for i := 0; i < 6; i++ {
		items = append(items, fmt.Sprintf(`{"type":"message","role":"user","content":"turn-%d"}`, i))
	}
	items = append(items, `{"type":"agent_message","status":"completed","phase":"final_answer","metadata":{"opaque":true},"encrypted_content":"top-level-cipher","role":"assistant","content":[{"type":"input_text","text":"first "},{"type":"encrypted_content","encrypted_content":"inner-cipher"},{"type":"input_image","image_url":"data:image/png;base64,AA=="},{"type":"text","text":"second"}]}`)

	prepared, issue := prepareSIWCInput([]byte(`{"input":[`+strings.Join(items, ",")+`]}`), false)
	require.Nil(t, issue)
	require.Equal(t, "message", gjson.GetBytes(prepared, "input.6.type").Str)
	require.Equal(t, "user", gjson.GetBytes(prepared, "input.6.role").Str)
	require.Equal(t, "first second", gjson.GetBytes(prepared, "input.6.content").Str)
	require.NotContains(t, string(prepared), "top-level-cipher")
	require.NotContains(t, string(prepared), "inner-cipher")
	require.NotContains(t, string(prepared), "data:image/png")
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
