package openaiws

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIWSConnWebSearchInitialization(t *testing.T) {
	const search = `{"type":"response.create","tools":[{"type":"web_search"}]}`
	for _, tc := range []struct {
		name, first string
		without     bool
	}{
		{"empty prewarm", `{"type":"response.create","generate":false,"input":[]}`, true},
		{"hosted search", search, false},
		{"Lite", `{"type":"response.create","input":[{"type":"additional_tools","tools":[{"type":"web_search"}]}]}`, false},
		{"named function", `{"type":"response.create","tools":[{"type":"function","name":"web_search"}]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var decoded map[string]any
			require.NoError(t, json.Unmarshal([]byte(tc.first), &decoded))
			for _, payload := range []any{decoded, json.RawMessage(tc.first), []byte(tc.first)} {
				conn := NewOpenAIWSConn("test", 1, &openAIWSFakeConn{}, nil)
				lease := &OpenAIWSConnLease{conn: conn}
				require.NoError(t, lease.WriteJSON(json.RawMessage(`{"type":"session.update"}`), time.Second))
				require.False(t, lease.InitializedWithoutWebSearch())
				require.NoError(t, lease.WriteJSON(payload, time.Second))
				lease = &OpenAIWSConnLease{conn: conn}
				require.Equal(t, tc.without, lease.InitializedWithoutWebSearch())
				require.NoError(t, lease.WriteJSON(json.RawMessage(search), time.Second))
				require.Equal(t, tc.without, lease.InitializedWithoutWebSearch())
				conn.close()
			}
		})
	}
}
