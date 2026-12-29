package gateway

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestExtractSIWCCapabilitiesTracksProtocolMediaInToolResults(t *testing.T) {
	mixed := []byte(`{"messages":[{"role":"user","content":[{"type":"tool_result","content":[{"type":"image"},{"type":"document"}]}]}]}`)
	require.Equal(t, SIWCCapabilityImage|SIWCCapabilityFile, ExtractSIWCCapabilities(mixed))
	for _, body := range []string{
		`{"input":[{"type":"function_call_output","output":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`,
		`{"input":[{"type":"custom_tool_call_output","output":[{"type":"input_file","file_data":"data:application/pdf;base64,AA=="}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"image","source":{"type":"base64","data":"AA=="}}]}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"document","source":{"type":"base64","data":"AA=="}}]}]}]}`,
		`{"messages":[{"role":"user","content":[{"type":"file","file":{"file_id":"file_fixture"}}]}]}`,
	} {
		want := SIWCCapabilityImage
		if strings.Contains(body, `"type":"input_file"`) || strings.Contains(body, `"type":"document"`) || strings.Contains(body, `"type":"file"`) {
			want = SIWCCapabilityFile
		}
		require.Equal(t, want, ExtractSIWCCapabilities([]byte(body)), body)
	}
	for _, body := range []string{
		`{"input":[{"type":"function_call_output","output":{"type":"input_image","data":"opaque"}}]}`,
		`{"messages":[{"role":"user","content":[{"type":"tool_result","content":{"type":"image","data":"opaque"}}]}]}`,
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"type":"image"}}]}]}`,
	} {
		require.Zero(t, ExtractSIWCCapabilities([]byte(body)), body)
	}
	require.Equal(t, SIWCCapabilityFile, ExtractSIWCCapabilities([]byte(`{"input":[{"role":"user","content":[{"type":"file"}]}]}`)))
}

func TestSIWCToolResultImageRejectionLearnsActualWireCapability(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%v", passthrough), func(t *testing.T) {
			resetSIWCCapabilityStoreForTest(t)
			svc, account, upstream := siwcForwardFixture(passthrough)
			upstream.Resp = &http.Response{StatusCode: http.StatusBadRequest,
				Header: http.Header{"Content-Type": {"application/json"}},
				Body:   io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_unsupported_capability","param":"input","message":"image input is unsupported"}}`)),
			}
			body := []byte(`{"model":"gpt-5.4","input":[{"type":"function_call","call_id":"c","name":"look","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}]}`)
			c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			_, err := svc.Forward(t.Context(), c, account, body)
			require.Error(t, err)
			require.Len(t, upstream.Requests, 1)
			require.Contains(t, string(upstream.LastBody), "data:image/png;base64,AA==")
			value, ok := c.Get(siwcCapabilityDispatchKey)
			require.True(t, ok)
			dispatch, ok := value.(siwcCapabilityDispatch)
			require.True(t, ok)
			mask, learned := getSIWCCapabilities(siwcCapabilityKey{account.ID, dispatch.model, dispatch.transport, dispatch.credHash})
			require.True(t, learned)
			require.Equal(t, SIWCCapabilityImage, mask)
			require.Equal(t, "input_image", gjson.GetBytes(upstream.LastBody, `input.#(type=="function_call_output").output.0.type`).Str)
		})
	}
}
