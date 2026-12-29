package gateway

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/ops"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCMessagesPreservesInputAndClientStream(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%v/stream=%v", passthrough, stream), func(t *testing.T) {
				body := []byte(fmt.Sprintf(`{"model":"claude-sonnet-4-5","max_tokens":256,"stream":%v,"system":"project instructions",
					"tools":[{"name":"inspect","description":"inspect fixture","input_schema":{"type":"object","properties":{"n":{"type":"integer"}}}}],
					"messages":[{"role":"user","content":"inspect image"},
					{"role":"assistant","content":[{"type":"tool_use","id":"toolu_fixture","name":"inspect","input":{"n":9007199254740993}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_fixture","content":"fixture result"},
					{"type":"image","source":{"type":"base64","media_type":"image/png","data":"fixture"}}]}]}`, stream))
				svc, account, upstream := siwcForwardFixture(passthrough)
				svc.cfg.Gateway.ForcedCodexInstructionsTemplate = "siwc-must-not-receive-codex-template"
				upstream.Resp = testOpenAICompatSSECompletedResponse("resp_siwc_messages", "gpt-5.5", "fixture answer", 29, 7)
				upstream.Resp.Header.Set("x-codex-turn-state", "must-not-be-cached")
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				c.Request.Header.Set("User-Agent", "claude-code/1.0")
				c.Request.Header.Set("originator", "codex_cli_rs")
				c.Request.Header.Set("x-codex-turn-state", "must-not-be-forwarded")
				c.Request.Header.Set("chatgpt-account-id", "must-not-be-forwarded")

				result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "stable-siwc-key", "gpt-5.5")
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, stream, result.Stream)
				require.Equal(t, "claude-sonnet-4-5", result.Model)
				require.Equal(t, "gpt-5.5", result.BillingModel)
				require.Equal(t, "gpt-5.5", result.UpstreamModel)
				require.Equal(t, 29, result.Usage.InputTokens)
				require.Equal(t, 7, result.Usage.OutputTokens)
				require.Equal(t, "https://api.openai.com/v1/responses", upstream.LastReq.URL.String())
				require.Equal(t, "Bearer fixture-token", upstream.LastReq.Header.Get("Authorization"))
				for _, name := range []string{"originator", "chatgpt-account-id", "OpenAI-Beta", "x-codex-turn-state", "conversation_id"} {
					require.Empty(t, upstream.LastReq.Header.Get(name), name)
				}
				require.Contains(t, upstream.LastReq.Header.Get("User-Agent"), "Sub2API")
				require.Empty(t, svc.getOpenAICompatSessionTurnState(context.Background(), c, account, "stable-siwc-key"))
				require.True(t, gjson.GetBytes(upstream.LastBody, "stream").Bool())
				require.False(t, gjson.GetBytes(upstream.LastBody, "store").Bool())
				require.False(t, gjson.GetBytes(upstream.LastBody, "max_output_tokens").Exists())
				require.Equal(t, "project instructions", gjson.GetBytes(upstream.LastBody, `input.#(role=="developer").content.0.text`).Str)
				require.Equal(t, "toolu_fixture", gjson.GetBytes(upstream.LastBody, `input.#(type=="function_call").call_id`).Str)
				require.Equal(t, `{"n":9007199254740993}`, gjson.GetBytes(upstream.LastBody, `input.#(type=="function_call").arguments`).Str)
				require.Equal(t, "toolu_fixture", gjson.GetBytes(upstream.LastBody, `input.#(type=="function_call_output").call_id`).Str)
				require.Equal(t, "fixture result", gjson.GetBytes(upstream.LastBody, `input.#(type=="function_call_output").output`).Str)
				require.Contains(t, string(upstream.LastBody), "data:image/png;base64,fixture")
				require.Equal(t, "inspect", gjson.GetBytes(upstream.LastBody, `input.#(type=="additional_tools").tools.0.name`).Str)
				require.NotContains(t, string(upstream.LastBody), "siwc-must-not-receive-codex-template")
				require.NotContains(t, string(upstream.LastBody), "sub2api-claude-code-todo-guard")
				if stream {
					require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
					require.Contains(t, recorder.Body.String(), "event: message_stop")
				} else {
					require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
					require.Equal(t, "fixture answer", gjson.GetBytes(recorder.Body.Bytes(), "content.0.text").Str)
					require.Equal(t, int64(29), gjson.GetBytes(recorder.Body.Bytes(), "usage.input_tokens").Int())
					require.Equal(t, int64(7), gjson.GetBytes(recorder.Body.Bytes(), "usage.output_tokens").Int())
				}
			})
		}
	}
}

func TestSIWCMessagesMultimodalFailureBeforeOutput(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	svc, account, upstream := siwcForwardFixture(false)
	body := []byte(`{"model":"claude-sonnet-4-5","max_tokens":256,"stream":true,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}}]}]}`)
	upstream.Resp.StatusCode = http.StatusUnprocessableEntity
	upstream.Resp.Body = io.NopCloser(strings.NewReader(`{"error":{"code":"image_input_not_supported"}}`))
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

	_, err := svc.ForwardAsAnthropic(t.Context(), c, account, body, "", "gpt-5.5")
	var failure *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failure)
	require.Equal(t, domain.GatewayFailureScopeRequest, failure.Scope)
	require.Equal(t, domain.NextAccountRetry, failure.NextAccountAction)
	require.False(t, c.Writer.Written())
	require.Len(t, upstream.Requests, 1)
	require.Contains(t, string(upstream.LastBody), "data:image/png;base64,AA==")
	ctx := WithSIWCCapabilityRequirements(t.Context(), body)
	require.True(t, siwcCapabilityVetoed(ctx, account, "gpt-5.5", false))
	require.False(t, siwcCapabilityVetoed(ctx, account, "other-model", false))
}

func TestSIWCMessagesRejectsOrphanToolResultBeforeDispatch(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	body := []byte(`{"model":"gpt-5.5","max_tokens":256,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"private_id","content":"private_result"}]}]}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.ErrorContains(t, err, "call_id")
	require.Nil(t, upstream.LastReq)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Equal(t, "error", gjson.GetBytes(recorder.Body.Bytes(), "type").Str)
	require.Equal(t, "invalid_request_error", gjson.GetBytes(recorder.Body.Bytes(), "error.type").Str)
	require.True(t, ops.IsClientRequestError(c))
	require.NotContains(t, recorder.Body.String()+err.Error(), "private_")
}

func TestSIWCMessagesCompactFallbackUsesSIWCContract(t *testing.T) {
	svc, account, _ := siwcForwardFixture(false)
	upstream := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		testOpenAICompatSSEFailedContextResponse("resp_siwc_too_big", "gpt-5.5", 280_000),
		testOpenAICompatSSECompletedResponse("resp_siwc_chunk", "gpt-5.5", "chunk summary", 80, 10),
		testOpenAICompatSSECompletedResponse("resp_siwc_merge", "gpt-5.5", "final summary", 90, 12),
	}}
	svc.httpUpstream = upstream
	svc.cfg.Gateway.ForcedCodexInstructionsTemplate = "siwc-must-not-receive-codex-template"
	body := []byte(`{"model":"gpt-5.5","max_tokens":256,"messages":[{"role":"user","content":"active work"},{"role":"user","content":[{"type":"text","text":` + quoteCompactJSON(testClaudeCodeCompactPrompt()) + `}]}],"stream":false}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.NoError(t, err)
	require.NotNil(t, result)
	require.False(t, result.Stream)
	require.Len(t, upstream.Bodies, 3)
	require.Contains(t, recorder.Body.String(), "final summary")
	for i, request := range upstream.Requests {
		require.Equal(t, "https://api.openai.com/v1/responses", request.URL.String())
		require.Empty(t, request.Header.Get("originator"))
		require.Empty(t, request.Header.Get("x-codex-turn-state"))
		require.Contains(t, request.Header.Get("User-Agent"), "Sub2API")
		require.True(t, gjson.GetBytes(upstream.Bodies[i], "stream").Bool())
		require.False(t, gjson.GetBytes(upstream.Bodies[i], "store").Bool())
		require.NotContains(t, string(upstream.Bodies[i]), "siwc-must-not-receive-codex-template")
		require.NotContains(t, string(upstream.Bodies[i]), "sub2api-claude-code-todo-guard")
	}
}
