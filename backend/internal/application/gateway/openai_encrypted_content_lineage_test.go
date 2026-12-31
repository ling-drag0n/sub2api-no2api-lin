package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const lineageFixture = `{"model":"gpt-5","stream":false,"input":[{"type":"reasoning","id":"rs_bad","encrypted_content":"bad","summary":[{"type":"summary_text","text":"keep bad summary"}]},{"type":"reasoning","id":"rs_good","encrypted_content":"good","summary":[]},{"type":"message","role":"user","content":[{"type":"input_text","text":"next","nonce":9007199254740993}]}]}`

const genericEncryptedError = `{"code":"invalid_encrypted_content","message":"The encrypted content could not be verified.","type":"invalid_request_error"}`
const encryptedFunctionErrorObject = `{"code":"invalid_encrypted_content","message":"Encrypted function output content could not be decrypted or decoded.","type":"invalid_request_error"}`
const encryptedFunctionCall = `{"type":"function_call","call_id":"call_lookup","name":"lookup","arguments":"{}"}`
const encryptedFunctionResult = `{"type":"function_call_output","call_id":"call_lookup","output":[{"type":"input_text","text":"header"},{"type":"encrypted_content","encrypted_content":"opaque"}]}`

func TestInvalidEncryptedLineageSelectsRejectedItem(t *testing.T) {
	digests, targeted := openAIEncryptedRetryDigests([]byte(lineageFixture), nil, "The encrypted content for item 'rs_bad' could not be verified.")
	require.True(t, targeted)
	require.Equal(t, []string{openAIEncryptedContentDigest("bad")}, digests)
	got, count, err := stripOpenAIInvalidEncryptedContentRaw([]byte(lineageFixture), openAIEncryptedDigestSet(digests))
	require.NoError(t, err)
	require.Equal(t, 1, count)
	require.False(t, gjson.GetBytes(got, "input.0.encrypted_content").Exists())
	require.Equal(t, "good", gjson.GetBytes(got, "input.1.encrypted_content").Str)
	require.Equal(t, "keep bad summary", gjson.GetBytes(got, "input.0.summary.0.text").Str)
	require.Equal(t, "9007199254740993", gjson.GetBytes(got, "input.2.content.0.nonce").Raw)
}

func TestInvalidEncryptedGenericFailure(t *testing.T) {
	const one = `{"type":"reasoning","id":"rs_one","encrypted_content":"one","summary":[]}`
	for _, tc := range []struct {
		name, input string
		retry       bool
	}{
		{"single", "[" + one + "," + httpWSSessionFlowUserOne + "]", true},
		{"multiple", gjson.Get(lineageFixture, "input").Raw, false},
		{"mixed_tool", "[" + one + "," + encryptedFunctionCall + "," + encryptedFunctionResult + "]", false},
		{"mixed_message", "[" + one + `,{"role":"user","content":[{"type":"encrypted_content","encrypted_content":"other"}]}]`, false},
	} {
		body := httpWSSessionFlowRequest(tc.input, "")
		t.Run(tc.name+"/tracker", func(t *testing.T) {
			svc := &OpenAIGatewayService{}
			scope := openaiws.InvalidEncryptedScope{APIKeyID: 1, AccountID: 2, Session: "thread"}
			tracker := openAIInvalidEncryptedTurnTracker{service: svc, scope: scope, payload: body}
			tracker.record("generic invalid encryption")
			tracker.flush()
			if tc.retry {
				require.Equal(t, map[string]struct{}{openAIEncryptedContentDigest("one"): {}}, svc.invalidEncryptedLineage.Load().Get(scope))
			} else {
				require.Nil(t, svc.invalidEncryptedLineage.Load())
			}
		})
		for name, resp := range map[string]*http.Response{
			"http": newOpenAIRejectedFieldTestResponse(400, `{"error":`+genericEncryptedError+`}`),
			"sse":  newHTTP200StreamFailure(`data: {"type":"response.failed","response":{"status":"failed","error":` + genericEncryptedError + `}}` + "\n\n"),
		} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				requests, output, svc := forwardInvalidEncryptedFixture(t, body, resp)
				if tc.retry {
					require.Equal(t, 2, len(requests))
					require.NotContains(t, string(requests[1]), "encrypted_content")
					return
				}
				require.Equal(t, 1, len(requests))
				require.Contains(t, output, "invalid_encrypted_content")
				require.Nil(t, svc.invalidEncryptedLineage.Load())
			})
		}
	}
}

func TestThinkingSignatureRecoveryRequiresCompleteDiagnostic(t *testing.T) {
	const body = `{"model":"gpt-5","stream":false,"input":[{"type":"reasoning","id":"rs_bad","encrypted_content":"bad","summary":[]},{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}]}`
	for _, tc := range []struct {
		message string
		want    int
	}{
		{"The encrypted content could not be verified. Reason: Encrypted content could not be decrypted or parsed.", 2},
		{"Signature could not be verified. Encrypted content could not be decrypted or parsed.", 1},
		{"The encrypted content could not be verified.", 1},
		{"Encrypted content could not be decrypted or parsed", 1},
		{"Invalid signature", 1},
		{"Encrypted content exceeded the size limit", 1},
		{"Encrypted function output content could not be decrypted or decoded.", 1},
	} {
		t.Run(tc.message, func(t *testing.T) {
			respBody := `{"error":{"code":"thinking_signature_invalid","message":"` + tc.message + `","type":"invalid_request_error"}}`
			requests, output, _ := forwardInvalidEncryptedFixture(t, []byte(body), newOpenAIRejectedFieldTestResponse(400, respBody))
			require.Len(t, requests, tc.want)
			if tc.want == 1 {
				require.Contains(t, string(requests[0]), "encrypted_content")
				return
			}
			require.NotContains(t, string(requests[1]), "encrypted_content")
			require.NotContains(t, output, "thinking_signature_invalid")
		})
	}
}

func TestInvalidEncryptedLineageTrackerWaitsForSpecificFailure(t *testing.T) {
	service := &OpenAIGatewayService{}
	scope := openaiws.InvalidEncryptedScope{APIKeyID: 1, AccountID: 2, Session: "thread"}
	tracker := openAIInvalidEncryptedTurnTracker{service: service, scope: scope, payload: []byte(lineageFixture)}
	tracker.record("generic invalid encryption")
	require.Nil(t, service.invalidEncryptedLineage.Load())
	tracker.record("The encrypted content for item rs_bad could not be verified.")
	tracker.flush()
	other := scope
	other.Session = "another-thread"
	require.Equal(t, map[string]struct{}{openAIEncryptedContentDigest("bad"): {}}, service.invalidEncryptedLineage.Load().Get(other))
}

func TestInvalidEncryptedFunctionOutputOverridesPendingReasoning(t *testing.T) {
	for _, body := range []string{lineageFixture, `{"input":[{"type":"reasoning","encrypted_content":"healthy"}]}`} {
		for _, rejection := range []string{encryptedFunctionErrorObject, `{"code":"invalid_encrypted_content","message":"The encrypted content for item rs_unknown could not be verified."}`} {
			service := &OpenAIGatewayService{}
			scope := openaiws.InvalidEncryptedScope{APIKeyID: 1, AccountID: 2, Session: "thread"}
			tracker := &openAIInvalidEncryptedTurnTracker{service: service, scope: scope, payload: []byte(body)}
			tracker.record("generic invalid encryption")
			tracker.observe([]byte(`{"type":"response.failed","response":{"error":` + rejection + `}}`))
			tracker.flush()
			require.Nil(t, service.invalidEncryptedLineage.Load())
		}
	}
}

func TestInvalidEncryptedBridgeAttributesTrailingTerminal(t *testing.T) {
	const rejected = `{"code":"invalid_encrypted_content","message":"The encrypted content for item rs_bad could not be verified."}`
	const bare = `data: {"type":"error","error":` + genericEncryptedError + `}` + "\n\n"
	const failed = "event: response.failed\ndata: " + `{"response":{"status":"failed","error":` + rejected + `}}` + "\n\n"
	service, _, writes, err := runOpenAIWSHTTPBridgeSSE(t, 2, lineageFixture, bare+failed)
	require.NoError(t, err)
	require.Len(t, writes, 1)
	require.Equal(t, "response.failed", gjson.GetBytes(writes[0], "type").String())
	other := openaiws.InvalidEncryptedScope{APIKeyID: 1, AccountID: 2, Session: "other"}
	require.Equal(t, map[string]struct{}{openAIEncryptedContentDigest("bad"): {}}, service.invalidEncryptedLineage.Load().Get(other))

	const recovered = `data: {"type":"error","error":` + rejected + `}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp_ok","status":"completed"}}` + "\n\n"
	service, _, writes, err = runOpenAIWSHTTPBridgeSSE(t, 2, lineageFixture, recovered)
	require.NoError(t, err)
	require.Len(t, writes, 1)
	require.Equal(t, "response.completed", gjson.GetBytes(writes[0], "type").String())
	require.Nil(t, service.invalidEncryptedLineage.Load())
}

func TestInvalidEncryptedHTTPRecoveryIsTargetedAndAccountScoped(t *testing.T) {
	response := func(status int, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	upstream := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		response(400, `{"error":{"code":"invalid_encrypted_content","message":"The encrypted content for item rs_bad could not be verified."}}`),
		response(200, `{"id":"resp_1","usage":{"input_tokens":1,"output_tokens":2}}`),
		response(200, `{"id":"resp_2","usage":{"input_tokens":1,"output_tokens":2}}`),
		response(200, `{"id":"resp_3","usage":{"input_tokens":1,"output_tokens":2}}`),
	}}
	service := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &domain.Account{ID: 9, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "fixture", "base_url": "https://example.com"}, Extra: map[string]any{"use_responses_api": true}}
	call := func(keyID int64, session string) {
		t.Helper()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		c.Request.Header.Set("session-id", session)
		c.Set("api_key", &domain.APIKey{ID: keyID})
		SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
		_, err := service.Forward(context.Background(), c, account, []byte(lineageFixture))
		require.NoError(t, err)
	}
	call(1, "a")
	require.Len(t, upstream.Bodies, 2)
	require.False(t, gjson.GetBytes(upstream.Bodies[1], "input.0.encrypted_content").Exists())
	require.Equal(t, "good", gjson.GetBytes(upstream.Bodies[1], "input.1.encrypted_content").Str)
	call(1, "b")
	require.False(t, gjson.GetBytes(upstream.Bodies[2], "input.0.encrypted_content").Exists())
	call(2, "a")
	require.Equal(t, "bad", gjson.GetBytes(upstream.Bodies[3], "input.0.encrypted_content").Str)
}

func forwardInvalidEncryptedFixture(t *testing.T, body []byte, responses ...*http.Response) ([][]byte, string, *OpenAIGatewayService) {
	t.Helper()
	upstream := &testutil.HttpUpstreamRecorder{Responses: append(responses, openAIPassthroughTransportRetrySuccessResponse())}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream, toolCorrector: NewCodexToolCorrector()}
	account := &domain.Account{
		ID: 9, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture", "base_url": "https://example.com"},
		Extra:       map[string]any{"use_responses_api": true},
	}
	c, rec := newHTTPWSSessionFlowContext()
	c.Set("api_key", &domain.APIKey{ID: 1})
	_, _ = svc.Forward(t.Context(), c, account, body)
	return upstream.Bodies, rec.Body.String(), svc
}

func TestInvalidEncryptedFunctionOutputPreservesHistory(t *testing.T) {
	body := httpWSSessionFlowRequest(`[{"type":"reasoning","encrypted_content":"healthy","summary":[]},`+encryptedFunctionCall+","+encryptedFunctionResult+"]", "")
	for name, resp := range map[string]*http.Response{
		"http":     newOpenAIRejectedFieldTestResponse(400, `{"error":`+encryptedFunctionErrorObject+`}`),
		"bare":     newHTTP200StreamFailure(`data: {"type":"error","error":` + encryptedFunctionErrorObject + `}` + "\n\n"),
		"terminal": newHTTP200StreamFailure(`data: {"type":"response.failed","response":{"status":"failed","error":` + encryptedFunctionErrorObject + `}}` + "\n\n"),
	} {
		t.Run(name, func(t *testing.T) {
			requests, output, svc := forwardInvalidEncryptedFixture(t, body, resp)
			require.Len(t, requests, 1)
			require.Equal(t, "healthy", gjson.GetBytes(requests[0], "input.0.encrypted_content").Str)
			require.JSONEq(t, encryptedFunctionResult, gjson.GetBytes(requests[0], "input.2").Raw)
			require.Nil(t, svc.invalidEncryptedLineage.Load())
			require.Contains(t, output, "invalid_encrypted_content")
		})
	}
}

func TestInvalidEncryptedStreamRecovery(t *testing.T) {
	const rejection = `{"code":"invalid_encrypted_content","type":"invalid_request_error","message":"The encrypted content for item rs_bad could not be verified."}`
	const thinkingSignatureRejection = `{"code":"thinking_signature_invalid","type":"invalid_request_error","message":"The encrypted content for item rs_bad could not be verified. Reason: Encrypted content could not be decrypted or parsed."}`
	const failed = `data: {"type":"response.failed","response":{"status":"failed","error":` + rejection + `}}` + "\n\n"
	body := []byte(strings.Replace(lineageFixture, `"stream":false`, `"stream":true,"store":false`, 1))
	for _, tc := range []struct {
		name, prefix, failure string
		want                  int
	}{
		{"targeted", "", failed, 2},
		{"thinking_signature", "", `data: {"type":"response.failed","response":{"status":"failed","error":` + thinkingSignatureRejection + `}}` + "\n\n", 2},
		{"partial_signature", "", strings.Replace(failed, "invalid_encrypted_content", "thinking_signature_invalid", 1), 1},
		{"metered", "", strings.Replace(failed, `"status":"failed"`, `"status":"failed","usage":{"input_tokens":5}`, 1), 1},
		{"prior_usage", `data: {"type":"response.in_progress","response":{"usage":{"input_tokens":4}}}` + "\n\n", failed, 1},
		{"visible", `data: {"type":"response.output_text.delta","delta":"hello"}` + "\n\n", failed, 1},
		{"unknown", "", strings.Replace(failed, "rs_bad", "rs_unknown", 1), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests, output, _ := forwardInvalidEncryptedFixture(t, body, newHTTP200StreamFailure(tc.prefix+tc.failure))
			require.Len(t, requests, tc.want)
			if tc.want == 2 {
				require.False(t, gjson.GetBytes(requests[1], "input.0.encrypted_content").Exists())
				require.Equal(t, "good", gjson.GetBytes(requests[1], "input.1.encrypted_content").Str)
				require.Equal(t, "9007199254740993", gjson.GetBytes(requests[1], "input.2.content.0.nonce").Raw)
				require.NotContains(t, output, "invalid_encrypted_content")
				require.Contains(t, output, "resp_transport_retry")
			}
		})
	}
	for _, httpFirst := range []bool{false, true} {
		responses := []*http.Response{newOpenAIRejectedFieldTestResponse(400, `{"error":`+rejection+`}`), newHTTP200StreamFailure(strings.Replace(failed, "rs_bad", "rs_good", 1))}
		if !httpFirst {
			responses = []*http.Response{newHTTP200StreamFailure(failed), newOpenAIRejectedFieldTestResponse(400, strings.Replace(`{"error":`+rejection+`}`, "rs_bad", "rs_good", 1))}
		}
		requests, output, _ := forwardInvalidEncryptedFixture(t, body, responses...)
		require.Len(t, requests, 2)
		require.Contains(t, output, "invalid_encrypted_content")
	}
}
