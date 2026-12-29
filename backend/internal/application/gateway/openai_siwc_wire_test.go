package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCWireErrorsUseScopedCapabilityFailover(t *testing.T) {
	for _, tt := range []struct {
		status, want int
		code         string
	}{
		{403, 403, openAISIWCPermissionCode},
		{400, 400, openAISIWCCapabilityCode},
	} {
		for _, passthrough := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/passthrough=%v", tt.status, passthrough), func(t *testing.T) {
				svc, account, upstream := siwcForwardFixture(passthrough)
				c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				c.Set(ops.OpsUpstreamErrorDetailKey, "private_value")
				upstream.Resp = &http.Response{
					StatusCode: tt.status, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{"error":{"message":"private_value","code":"` + tt.code + `"}}`)),
				}
				_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":"hello","stream":true}`))
				require.Error(t, err)
				var failover *domain.UpstreamFailoverError
				if tt.code == openAISIWCCapabilityCode {
					require.True(t, errors.As(err, &failover))
					require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
					require.Equal(t, domain.NextAccountRetry, failover.NextAccountAction)
					require.Empty(t, recorder.Body.String())
				} else {
					require.False(t, errors.As(err, &failover))
					require.Equal(t, tt.want, recorder.Code)
					require.Equal(t, tt.code, gjson.GetBytes(recorder.Body.Bytes(), "error.code").Str)
				}
				require.Len(t, upstream.Requests, 1)
				require.Empty(t, c.GetString(ops.OpsUpstreamErrorDetailKey))
				require.NotContains(t, recorder.Body.String()+err.Error(), "private_value")
			})
		}
	}
}

func TestSIWCErrorBeforeOutputUsesScopedFailover(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			for _, event := range []string{"response.failed", "error"} {
				t.Run(fmt.Sprintf("%s/passthrough=%v/stream=%v", event, passthrough, stream), func(t *testing.T) {
					svc, account, upstream := siwcForwardFixture(passthrough)
					c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
					envelope := `"error":{"type":"invalid_request_error","code":"subscription_sharing_unsupported_capability","message":"private_value"}`
					if event == "response.failed" {
						envelope = `"response":{"id":"resp_test","status":"failed",` + envelope + `}`
					}
					upstream.Resp.Body = io.NopCloser(strings.NewReader(fmt.Sprintf("event: %s\ndata: {\"type\":\"%s\",%s}\n\n", event, event, envelope)))
					_, err := svc.Forward(context.Background(), c, account, []byte(fmt.Sprintf(`{"model":"gpt-5.4","input":"hello","stream":%v}`, stream)))
					require.Error(t, err)
					var failover *domain.UpstreamFailoverError
					require.True(t, errors.As(err, &failover))
					require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
					require.Empty(t, recorder.Body.String())
					require.Len(t, upstream.Requests, 1)
					require.NotContains(t, recorder.Body.String()+err.Error(), "private_value")
				})
			}
		}
	}
}

func TestSIWCSemanticOutputFailureStillUsesStructuredRejection(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%v", passthrough), func(t *testing.T) {
			svc, account, upstream := siwcForwardFixture(passthrough)
			c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
			upstream.Resp.Body = io.NopCloser(strings.NewReader(
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n" +
					"event: response.failed\ndata: " + siwcFailedEvent + "\n\n"))
			_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","stream":false,"input":"hello"}`))
			var rejection *siwcRejection
			require.ErrorAs(t, err, &rejection)
			require.Equal(t, http.StatusBadRequest, recorder.Code)
			require.Contains(t, recorder.Body.String(), openAISIWCCapabilityCode)
			require.NotContains(t, recorder.Body.String()+err.Error(), "private_value")
			require.Len(t, upstream.Requests, 1)
		})
	}
}

func TestSIWCFailureWithoutEventTypeIsClassifiedBeforeToolRetry(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	upstream.Resp.Body = io.NopCloser(strings.NewReader(
		"data: {\"status\":\"failed\",\"error\":{\"code\":\"subscription_sharing_unsupported_capability\",\"message\":\"private_value\"}}\n\n"))
	_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","stream":true,"input":"hello"}`))
	var failover *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
	require.Empty(t, recorder.Body.String())
	require.NotContains(t, recorder.Body.String()+err.Error(), "private_value")
	require.Len(t, upstream.Requests, 1)
}

func TestSIWCWireDoesNotDropEncryptedHistoryAndRetry(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	upstream.Resp = &http.Response{
		StatusCode: http.StatusBadRequest, Header: make(http.Header),
		Body: io.NopCloser(strings.NewReader(`{"error":{"code":"invalid_encrypted_content","message":"invalid encrypted content"}}`)),
	}
	_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","input":[{"type":"reasoning","encrypted_content":"opaque","summary":[]},{"role":"user","content":"hello"}]}`))
	require.Error(t, err)
	require.Len(t, upstream.Requests, 1)
	require.Equal(t, "opaque", gjson.GetBytes(upstream.LastBody, "input.0.encrypted_content").Str)
}

func TestSIWCWSHTTPBridgeRechecksMergedHistory(t *testing.T) {
	for _, complete := range []bool{false, true} {
		svc, account, upstream := siwcForwardFixture(false)
		c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
		call := ""
		if complete {
			call = `{"type":"function_call","id":"fc_client","name":"lookup","arguments":"{}","call_id":"call_x"},`
		}
		frame := []byte(`{"type":"response.create","model":"gpt-5.4","previous_response_id":"resp_old","input":[` + call + `{"type":"function_call_output","call_id":"call_x","output":"test"}]}`)
		var event []byte
		upstream.Resp = &http.Response{
			StatusCode: 502, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"error":{"type":"upstream_error","upstream_error":{"code":"subscription_sharing_user_not_eligible","message":"private_value"}}}`)),
		}
		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "fixture-token", frame, len(frame), "gpt-5.4", "", "", "", "", 1,
			func(b []byte) error { event = b; return nil })
		require.Error(t, err)
		var failover *domain.UpstreamFailoverError
		require.False(t, errors.As(err, &failover))
		if complete {
			require.Len(t, upstream.Requests, 1)
			require.False(t, gjson.GetBytes(upstream.LastBody, "input.0.id").Exists())
			require.Equal(t, "call_x", gjson.GetBytes(upstream.LastBody, "input.0.call_id").Str)
			require.Equal(t, openAISIWCPermissionCode, gjson.GetBytes(event, "error.code").Str)
			require.NotContains(t, string(event), "private_value")
		} else {
			require.Empty(t, upstream.Requests)
			require.Contains(t, string(event), "input[0].call_id")
		}
	}
}

func TestSIWCHistoryWireUsesFinalInputIndex(t *testing.T) {
	text := strings.Repeat("log line\n", siwcHistoryThreshold/16)
	input := append([]any{map[string]any{"type": "configuration_update"}}, siwcReductionFixture(text, text)...)
	body, err := json.Marshal(map[string]any{"model": "gpt-5.4", "input": input})
	require.NoError(t, err)
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	c.Request.Header.Set(siwcHistoryHeader, "dedup")
	req, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "fixture-token", true, "", true)
	require.NoError(t, err)
	defer func() { _ = req.Body.Close() }()
	wire, err := io.ReadAll(req.Body)
	require.NoError(t, err)
	require.Empty(t, req.Header.Get(siwcHistoryHeader))
	ws, _, err := normalizeOAuthReplay(c, body, account, false, false, true)
	require.NoError(t, err)
	for _, sent := range [][]byte{wire, ws} {
		require.Equal(t, text, gjson.GetBytes(sent, "input.2.output").Str)
		require.Contains(t, gjson.GetBytes(sent, "input.4.output").Str, "identical to input[2].output")
	}
	require.False(t, gjson.GetBytes(ws, "stream").Exists())
	require.True(t, gjson.GetBytes(wire, "stream").Bool())
}

func TestSIWCWireHeaders(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	c.Request.Header.Set(siwcHistoryHeader, "dedup")
	c.Request.Header.Set("X-Client-Request-Id", "private_value")
	c.Request.Header.Set("Cookie", "private_value")
	c.Request.Header.Set("Session-Id", "private_value")
	c.Request.Header.Set("X-Codex-Turn-State", "private_value")
	decision := domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2}
	headers, _, err := svc.buildOpenAIWSHeaders(context.Background(), c, account, "fixture-token", decision, true, "", "", "", "gpt-5.4", "")
	require.NoError(t, err)
	require.Empty(t, headers.Values(siwcHistoryHeader))
	require.NotContains(t, fmt.Sprint(headers), "private_value")
	for _, session := range []string{"", "has space", "bad\r\nvalue", strings.Repeat("x", 257)} {
		h := c.Request.Header.Clone()
		h.Set("Session-Id", session)
		ApplyOpenAISIWCHeaders(h)
		_, parseErr := uuid.Parse(h.Get("X-Client-Request-Id"))
		require.NoError(t, parseErr)
		require.Empty(t, h.Get("session_id"))
		require.Empty(t, h.Get("Cookie"))
		require.Empty(t, h.Get(siwcHistoryHeader))
	}
}

func TestSIWCWireDropsAmbiguousSessionAliases(t *testing.T) {
	for _, headers := range []http.Header{
		{"Session-Id": {"one"}, "Session_id": {"two"}},
		{"Session-Id": {"one", "one"}},
		{"Session_id": {"one", "two"}},
		{"session_id": {"one"}, "Session_id": {"one"}},
	} {
		ApplyOpenAISIWCHeaders(headers)
		require.Empty(t, headers.Get("session_id"))
		require.Empty(t, headers.Get("session-id"))
	}
}

func TestSIWCProbeOmitsUnsupportedOutputBudgetAndRejectsCompact(t *testing.T) {
	_, account, _ := siwcForwardFixture(false)
	request := httptest.NewRequest(http.MethodPost, "https://api.openai.com/v1/responses",
		strings.NewReader(`{"model":"gpt-5.4","max_output_tokens":16,"input":"hello"}`))
	require.NoError(t, PrepareOpenAISIWCProbe(request, account))
	wire, err := io.ReadAll(request.Body)
	require.NoError(t, err)
	require.NoError(t, request.Body.Close())
	require.False(t, gjson.GetBytes(wire, "max_output_tokens").Exists())
	require.True(t, gjson.GetBytes(wire, "stream").Bool())
	require.False(t, gjson.GetBytes(wire, "store").Bool())
	request = httptest.NewRequest(http.MethodPost, "https://api.openai.com/v1/responses/compact", strings.NewReader(`{"model":"gpt-5.4","input":"hello"}`))
	var problem *siwcInputError
	require.ErrorAs(t, PrepareOpenAISIWCProbe(request, account), &problem)
	require.Equal(t, "unsupported_endpoint", problem.code)
}

func TestSIWCRejectionUsesOnlyStructuredEvidence(t *testing.T) {
	_, account, _ := siwcForwardFixture(false)
	for _, tc := range []struct {
		status int
		body   string
		want   int
	}{
		{403, `{"error":{"type":"subscription_sharing_user_not_eligible"}}`, 403},
		{502, `{"error":{"upstream_error":{"code":"subscription_sharing_user_not_eligible"}}}`, 403},
		{400, `{"detail":{"code":"subscription_sharing_unsupported_capability"}}`, 400},
		{400, `{"response":{"error":{"code":"codex_unsupported_capability"}}}`, 400},
		{200, `{"status":"failed","error":{"code":"subscription_sharing_user_not_eligible"}}`, 403},
		{200, `{"type":"error","code":"subscription_sharing_unsupported_capability"}`, 400},
		{200, `{"type":"response.failed","status":"failed","response":{"error":{"code":"subscription_sharing_user_not_eligible"}}}`, 403},
		{200, `{"type":"response.output_text.delta","code":"subscription_sharing_unsupported_capability"}`, 0},
		{200, `{"type":"error","status":429,"code":"subscription_sharing_unsupported_capability"}`, 0},
		{200, `{"type":"response.failed","response":{"error":{"status_code":401,"code":"subscription_sharing_user_not_eligible"}}}`, 0},
		{424, `{"error":{"code":"subscription_sharing_unsupported_capability"}}`, 0},
		{503, `{"error":{"code":"subscription_sharing_user_not_eligible"}}`, 0},
		{400, `{"error":{"message":"subscription_sharing_unsupported_capability"}}`, 0},
		{403, `{"error":{"code":"subscription_sharing_user_not_eligible"}}...`, 0},
	} {
		body := []byte(tc.body)
		require.Nil(t, classifySIWCRejection(&domain.Account{}, tc.status, body))
		rejection := classifySIWCRejection(account, tc.status, body)
		if tc.want == 0 {
			require.Nil(t, rejection, tc.body)
			continue
		}
		require.NotNil(t, rejection, tc.body)
		require.Equal(t, tc.want, rejection.status, tc.body)
	}
}

const siwcFailedEvent = `{"type":"response.failed","response":{"id":"resp_test","status":"failed","usage":{"input_tokens":11,"output_tokens":2},"error":{"code":"subscription_sharing_unsupported_capability","message":"private_value"}}}`

func TestSIWCChatRejections(t *testing.T) {
	for _, status := range []int{400, 200} {
		for _, stream := range []bool{false, true} {
			svc, account, upstream := siwcForwardFixture(false)
			c, rec := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
			c.Request.URL.Path = "/v1/chat/completions"
			upstream.Resp.StatusCode = status
			if status == 200 {
				upstream.Resp.Body = io.NopCloser(strings.NewReader("event: response.failed\ndata: " + siwcFailedEvent + "\n\n"))
			} else {
				upstream.Resp.Header.Set("Content-Type", "application/json")
				upstream.Resp.Body = io.NopCloser(strings.NewReader(`{"error":{"code":"subscription_sharing_unsupported_capability","message":"private_value"}}`))
			}
			body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%v,"messages":[{"role":"user","content":"test"}]}`, stream))
			result, err := svc.ForwardAsChatCompletions(t.Context(), c, account, body, "", "")
			var failover *domain.UpstreamFailoverError
			if status == http.StatusOK {
				var rejection *siwcRejection
				require.ErrorAs(t, err, &rejection)
				require.NotErrorAs(t, err, &failover)
				require.NotNil(t, result)
				require.Equal(t, 11, result.Usage.InputTokens)
				require.Equal(t, 2, result.Usage.OutputTokens)
				require.Contains(t, rec.Body.String(), openAISIWCCapabilityCode)
			} else {
				require.ErrorAsf(t, err, &failover, "status=%d stream=%v", status, stream)
				require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
				if result != nil {
					require.False(t, result.ClientOutputStarted)
				}
				require.Empty(t, rec.Body.String())
			}
			require.Len(t, upstream.Requests, 1)
			require.NotContains(t, rec.Body.String()+err.Error(), "private_value")
		}
	}
}

func TestSIWCPassthroughWebSocketRejectsWithoutLeakingDetails(t *testing.T) {
	cfg := passthroughLifecycleConfig()
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	upstream := newStagedPassthroughConn()
	svc := newPassthroughLifecycleService(cfg, upstream)
	_, account, _ := siwcForwardFixture(true)
	account.Extra["openai_oauth_responses_websockets_v2_mode"] = domain.OpenAIWSIngressModePassthrough
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	completed := make(chan *domain.OpenAIForwardResult, 1)
	hooks := &openaiws.OpenAIWSIngressHooks{AfterTurn: func(_ int, result *domain.OpenAIForwardResult, _ error) {
		completed <- result
	}}
	server, _ := startPassthroughLifecycleServer(t, ctx, svc, account, hooks)
	defer server.Close()
	client := dialPassthroughLifecycleClient(t, server)
	defer func() { _ = client.CloseNow() }()
	upstream.Send(siwcFailedEvent)
	_, failure, err := client.Read(ctx)
	require.NoError(t, err)
	require.NotContains(t, string(failure), "private_value")
	require.Equal(t, openAISIWCCapabilityCode, gjson.GetBytes(failure, "response.error.code").Str)
	select {
	case result := <-completed:
		require.NotNil(t, result)
		require.Equal(t, 11, result.Usage.InputTokens)
	case <-ctx.Done():
		t.Fatal("missing terminal usage")
	}
}

func TestSIWCWSHTTPBridgeRejectsStreamErrorOnce(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	frame := []byte(`{"type":"response.create","model":"gpt-5.4","input":"hello"}`)
	upstream.Resp.Body = io.NopCloser(strings.NewReader("event: response.failed\ndata: " + siwcFailedEvent + "\n\n"))
	var events [][]byte
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "fixture-token", frame, len(frame), "gpt-5.4", "", "", "", "", 1,
		func(b []byte) error { events = append(events, b); return nil })
	var rejection *siwcRejection
	require.ErrorAs(t, err, &rejection)
	require.False(t, rejection.maySwitch())
	require.NotNil(t, result)
	require.Equal(t, 11, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)
	require.Equal(t, "response.failed", result.UpstreamTerminalEvent)
	require.Empty(t, result.ResponseID)
	require.Len(t, upstream.Requests, 1)
	require.Len(t, events, 1)
	require.Equal(t, openAISIWCCapabilityCode, gjson.GetBytes(events[0], "response.error.code").Str)
	require.NotContains(t, string(events[0])+err.Error(), "private_value")
}
