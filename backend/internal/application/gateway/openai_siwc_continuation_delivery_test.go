package gateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func siwcContinuationTerminalFixture(parts string, search bool) []byte {
	output := `{"type":"message","id":"msg_large","role":"assistant","content":` + parts + `}`
	if search {
		output += `,{"type":"function_call","call_id":"search_1","name":"tool_search","arguments":"{}","status":"completed"}`
	}
	return []byte(`{"type":"response.completed","response":{"id":"resp_large","status":"completed","output":[` + output + `]}}`)
}

func TestSIWCWSContinuationKeepsLargeDeliveredTerminal(t *testing.T) {
	for name, parts := range map[string]string{
		"large_text": `[{"type":"output_text","text":"` + strings.Repeat("x", (1<<20)+1) + `"}]`,
		"many_parts": `[` + strings.TrimSuffix(strings.Repeat(`{"type":"output_text","text":"x"},`, 1400), ",") + `]`,
	} {
		for _, search := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/search=%v", name, search), func(t *testing.T) {
				var state siwcWSSearchState
				first := `{"type":"response.create","model":"gpt-5","input":"hello"}`
				if search {
					first = `{"type":"response.create","model":"gpt-5","input":"hello","tools":[{"type":"tool_search","execution":"client"}]}`
				}
				_, err := state.prepare([]byte(first), false)
				require.NoError(t, err)
				writes := 0
				require.NoError(t, state.write(siwcContinuationTerminalFixture(parts, search), func([]byte) error { writes++; return nil }))
				require.Positive(t, writes)
				require.Equal(t, "resp_large", state.lastID)
				next := []byte(`{"model":"gpt-5","previous_response_id":"resp_large","input":"continue"}`)
				if search {
					require.True(t, state.calls["search_1"])
					next = siwcWSToolSearchRequest(t, "resp_large", true)
				}
				_, err = state.prepare(next, false)
				require.NoError(t, err)
			})
		}
	}
}

func TestSIWCWSContinuationRejectsAmbiguousTerminalEnvelopes(t *testing.T) {
	for _, frame := range []string{
		`{"type":"response.completed","type":"response.completed","response":{"id":"resp_a"}}`,
		`{"type":"response.completed","response":{"id":"resp_a"},"response":{"id":"resp_b"}}`,
		`{"type":"response.completed","response":{"id":"resp_a","id":"resp_b"}}`,
		`{"type":"response.completed","response":{"id":"resp_a","status":"completed","status":"failed"}}`,
		`{"type":"response.completed","response":{"id":"resp_a"}} trailing`,
		`{"type":"response.completed","response":[]}`,
	} {
		var state siwcWSSearchState
		require.NoError(t, state.write([]byte(frame), func([]byte) error { return nil }))
		require.Empty(t, state.lastID, frame)
	}
}

func TestSIWCWSPassthroughContinuesAfterLargeDeliveredTerminal(t *testing.T) {
	for _, search := range []bool{false, true} {
		t.Run(fmt.Sprintf("search=%v", search), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			upstream := newStagedPassthroughConn()
			svc := newPassthroughLifecycleService(passthroughLifecycleConfig(), upstream)
			account := passthroughLifecycleAccount()
			account.Type = domain.AccountTypeOAuth
			account.Credentials = map[string]any{"access_token": "siwc-at", "auth_mode": domain.OpenAIAuthModeSIWC}
			decision := domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2}
			server, serverErr := startSIWCPassthroughSearchServer(t, ctx, svc, account, decision)
			defer server.Close()
			first := []byte(`{"type":"response.create","model":"gpt-5","input":"hello"}`)
			if search {
				first = []byte(`{"type":"response.create","model":"gpt-5","input":"hello","tools":[{"type":"tool_search","execution":"client"}]}`)
			}
			client := dialPassthroughLifecycleClientWithPayload(t, server, first)
			defer func() { _ = client.CloseNow() }()
			client.SetReadLimit(4 << 20)
			requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
			parts := `[{"type":"output_text","text":"` + strings.Repeat("x", (1<<20)+1) + `"}]`
			upstream.Send(string(siwcContinuationTerminalFixture(parts, search)))
			delivered, err := readPassthroughLifecycleFrame(t, client, 3*time.Second)
			require.NoError(t, err)
			require.Equal(t, "resp_large", gjson.GetBytes(delivered, "response.id").Str)
			next := []byte(`{"type":"response.create","model":"gpt-5","previous_response_id":"resp_large","input":"continue"}`)
			if search {
				next = append([]byte(`{"type":"response.create",`), siwcWSToolSearchRequest(t, "resp_large", true)[1:]...)
			}
			require.NoError(t, client.Write(ctx, coderws.MessageText, next))
			forwarded := requirePassthroughUpstreamWrite(t, upstream, 3*time.Second)
			require.Equal(t, "resp_large", gjson.GetBytes(forwarded, "previous_response_id").Str)
			upstream.Send(`{"type":"response.completed","response":{"id":"resp_next","status":"completed","output":[]}}`)
			_, err = readPassthroughLifecycleFrame(t, client, 3*time.Second)
			require.NoError(t, err)
			require.NoError(t, client.Close(coderws.StatusNormalClosure, "done"))
			select {
			case err := <-serverErr:
				require.NoError(t, err)
			case <-time.After(3 * time.Second):
				t.Fatal("SIWC continuation server did not exit")
			}
		})
	}
}
