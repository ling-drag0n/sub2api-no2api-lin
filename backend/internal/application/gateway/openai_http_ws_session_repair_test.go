package gateway

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPWSSessionRepairRejectedField(t *testing.T) {
	const rejection = `{"type":"invalid_request_error","code":"unsupported_parameter","param":"truncation","message":"Unsupported parameter: 'truncation'."}`
	for name, event := range map[string]string{
		"error":  `{"type":"error","status":400,"error":` + rejection + `}`,
		"failed": `{"type":"response.failed","response":{"status":"failed","error":` + rejection + `}}`,
	} {
		t.Run(name, func(t *testing.T) {
			first := newHTTPWSSessionFlowConn(event)
			retry := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_corrected", "[]"))
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, first, retry)
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"truncation":"auto"`))
			require.Equal(t, 2, dialer.callCount())
			require.Empty(t, httpUpstream.Requests)
			require.Equal(t, "auto", gjson.GetBytes(first.payloads()[0], "truncation").String())
			frame := retry.payloads()[0]
			require.False(t, gjson.GetBytes(frame, "truncation").Exists())
			require.Equal(t, "first", gjson.GetBytes(frame, "input.0.content.0.text").String())
		})
	}
}

func TestHTTPWSSessionRepairEncryptedReasoningPreservesOtherItems(t *testing.T) {
	first := newHTTPWSSessionFlowConn(`{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"The encrypted content for item 'rs_bad' could not be verified."}}`)
	retry := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_corrected", "[]"))
	svc, account, _, _ := newHTTPWSSessionFlowFixture(t, first, retry)
	input := `[{"type":"reasoning","id":"rs_bad","encrypted_content":"bad","summary":[]},{"type":"reasoning","id":"rs_good","encrypted_content":"good","summary":[]},` + httpWSSessionFlowUserTwo + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, ""))
	frame := retry.payloads()[0]
	require.NotContains(t, string(frame), `"encrypted_content":"bad"`)
	require.Contains(t, string(frame), `"encrypted_content":"good"`)
	require.Contains(t, string(frame), "second")
}

func TestHTTPWSSessionRepairStopsOnUsageOrUnrelatedError(t *testing.T) {
	for name, event := range map[string]string{
		"metered": `{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":9},"error":{"type":"invalid_request_error","param":"truncation","message":"Unsupported parameter: 'truncation'."}}}`,
		"absent":  `{"type":"error","status":400,"error":{"type":"invalid_request_error","param":"max_tool_calls","message":"Unsupported parameter: 'max_tool_calls'."}}`,
		"unknown": `{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"unknown error"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			conn := newHTTPWSSessionFlowConn(event)
			svc, account, dialer, httpUpstream := newHTTPWSSessionFlowFixture(t, conn)
			c, _ := newHTTPWSSessionFlowContext()
			_, _ = svc.Forward(context.Background(), c, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", `,"truncation":"auto"`))
			require.Equal(t, 1, dialer.callCount())
			require.Len(t, conn.payloads(), 1)
			require.Empty(t, httpUpstream.Requests)
		})
	}
}
