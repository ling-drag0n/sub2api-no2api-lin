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

func TestHTTPWSSessionEncryptedDeltaRebuildsFullRequest(t *testing.T) {
	const failure = `{"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"thinking_signature_invalid","message":"The encrypted content could not be verified. Reason: Encrypted content could not be decrypted or parsed."}}}`
	first := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_parent", "["+httpWSSessionFlowAnswerOne+"]"), failure)
	retry := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_recovered", "[]"))
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, retry)
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
	history := "[" + httpWSSessionFlowUserOne + "," + httpWSSessionFlowAnswerOne + ","
	input := history + `{"type":"reasoning","encrypted_content":"bad","summary":[]},` + httpWSSessionFlowUserTwo + "]"
	forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest(input, ""))
	require.Equal(t, 2, dialer.callCount())
	require.Empty(t, upstream.Requests)
	require.Len(t, first.payloads(), 2)
	require.Equal(t, "resp_parent", gjson.GetBytes(first.payloads()[1], "previous_response_id").Str)
	require.Len(t, retry.payloads(), 1)
	frame := retry.payloads()[0]
	require.False(t, gjson.GetBytes(frame, "previous_response_id").Exists())
	require.JSONEq(t, history+`{"type":"reasoning","summary":[]},`+httpWSSessionFlowUserTwo+"]", gjson.GetBytes(frame, "input").Raw)
}

func TestHTTPWSSessionPartialSignatureDoesNotReplay(t *testing.T) {
	first := newHTTPWSSessionFlowConn(`{"type":"response.failed","response":{"status":"failed","error":{"type":"invalid_request_error","code":"thinking_signature_invalid","message":"The encrypted content could not be verified."}}}`)
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first)
	c, rec := newHTTPWSSessionFlowContext()
	input := `[{"type":"reasoning","encrypted_content":"keep","summary":[]},` + httpWSSessionFlowUserOne + "]"
	_, _ = svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest(input, ""))
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, upstream.Requests)
	require.Contains(t, rec.Body.String(), "thinking_signature_invalid")
}

func TestHTTPWSSessionRepairKeepsAmbiguousHistory(t *testing.T) {
	first := newHTTPWSSessionFlowConn(`{"type":"response.failed","response":{"status":"failed","error":` + genericEncryptedError + `}}`)
	fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_unexpected", "[]"))
	svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, fresh)
	c, _ := newHTTPWSSessionFlowContext()
	_, _ = svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest(gjson.Get(lineageFixture, "input").Raw, ""))
	require.Len(t, first.payloads(), 1)
	require.Equal(t, 1, dialer.callCount())
	require.Empty(t, fresh.payloads())
	require.Empty(t, upstream.Requests)
	require.Nil(t, svc.invalidEncryptedLineage.Load())
}

func TestHTTPWSSessionEncryptedFunctionOutputRecovery(t *testing.T) {
	const plain = `{"type":"function_call_output","call_id":"call_lookup","output":"weather"}`
	const bare = `{"type":"error","error":` + encryptedFunctionErrorObject + `}`
	for _, tc := range []struct {
		name, output, prior, usage string
		retry                      bool
	}{
		{"plain", plain, bare, "0", true},
		{"opaque", encryptedFunctionResult, bare, "0", false},
		{"metered", plain, bare, "11", false},
		{"metadata", plain, `{"type":"codex.response.metadata"}`, "0", true},
		{"limits_usage", plain, `{"type":"codex.rate_limits","usage":{"input_tokens":7}}`, "0", false},
		{"metadata_usage", plain, `{"type":"codex.response.metadata","usage":{"input_tokens":7}}`, "0", false},
		{"metadata_response_usage", plain, `{"type":"codex.response.metadata","response":{"usage":{"total_tokens":7}}}`, "0", false},
		{"progress_usage", plain, `{"type":"response.in_progress","response":{"usage":{"input_tokens":7}}}`, "0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := `{"type":"response.failed","response":{"id":"resp_rejected","status":"failed","error":` + encryptedFunctionErrorObject + `,"usage":{"input_tokens":` + tc.usage + `}}}`
			first := newHTTPWSSessionRecoveryScriptedConn(
				[]string{httpWSSessionFlowCompleted("resp_call", "["+encryptedFunctionCall+"]")},
				[]string{tc.prior, failed},
			)
			fresh := newHTTPWSSessionFlowConn(httpWSSessionFlowCompleted("resp_recovered", "[]"))
			svc, account, dialer, upstream := newHTTPWSSessionFlowFixture(t, first, fresh)
			forwardHTTPWSSessionFlowTurn(t, svc, account, httpWSSessionFlowRequest("["+httpWSSessionFlowUserOne+"]", ""))
			full := "[" + httpWSSessionFlowUserOne + "," + encryptedFunctionCall + "," + tc.output + "]"
			c, rec := newHTTPWSSessionFlowContext()
			result, err := svc.Forward(t.Context(), c, account, httpWSSessionFlowRequest(full, ""))
			require.Empty(t, upstream.Requests)
			require.Len(t, first.payloads(), 2)
			require.Equal(t, "resp_call", gjson.GetBytes(first.payloads()[1], "previous_response_id").Str)
			require.JSONEq(t, "["+tc.output+"]", gjson.GetBytes(first.payloads()[1], "input").Raw)
			if tc.retry {
				require.NoError(t, err)
				require.Equal(t, 2, dialer.callCount())
				require.Len(t, fresh.payloads(), 1)
				require.False(t, gjson.GetBytes(fresh.payloads()[0], "previous_response_id").Exists())
				require.JSONEq(t, full, gjson.GetBytes(fresh.payloads()[0], "input").Raw)
				require.Equal(t, gjson.GetBytes(first.payloads()[1], "model").Str, gjson.GetBytes(fresh.payloads()[0], "model").Str, "keep the outbound model mapping")
				require.Contains(t, rec.Body.String(), "resp_recovered")
				require.NotContains(t, rec.Body.String(), "invalid_encrypted_content")
				return
			}
			require.Equal(t, 1, dialer.callCount())
			require.Empty(t, fresh.payloads())
			require.Contains(t, rec.Body.String(), "invalid_encrypted_content")
			if tc.usage != "0" {
				require.NotNil(t, result)
				require.Equal(t, 11, result.Usage.InputTokens)
			}
		})
	}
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
