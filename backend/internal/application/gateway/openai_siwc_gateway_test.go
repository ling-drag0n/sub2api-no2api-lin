package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSIWCForwardPreservesDownstreamStreamingContract(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%v/stream=%v", passthrough, stream), func(t *testing.T) {
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","instructions":"fixture","input":"hello","stream":%v}`, stream))
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
				sse := "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-siwc\",\"object\":\"response\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":16,\"total_tokens\":21}}}\n\n"
				upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}}
				cfg := &config.Config{}
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, responseHeaderFilter: gatewayprotocol.CompileResponseHeaderFilter(cfg)}
				account := &domain.Account{ID: 981, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 1,
					Credentials: map[string]any{"auth_mode": "siwc", "access_token": "fixture-token"},
					Extra:       map[string]any{"openai_passthrough": passthrough}, Status: domain.StatusActive, Schedulable: true}
				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.Equal(t, stream, result.Stream)
				require.Equal(t, "https://api.openai.com/v1/responses", upstream.LastReq.URL.String())
				require.True(t, gjson.GetBytes(upstream.LastBody, "stream").Bool())
				require.Equal(t, 5, result.Usage.InputTokens)
				require.Equal(t, 16, result.Usage.OutputTokens)
				if stream {
					require.Contains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
					require.Contains(t, recorder.Body.String(), "response.completed")
				} else {
					require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")
					require.True(t, gjson.ValidBytes(recorder.Body.Bytes()))
					require.Equal(t, "completed", gjson.GetBytes(recorder.Body.Bytes(), "status").String())
				}
			})
		}
	}
}

func TestSIWCGatewayHTTPPassthroughAndWebSocket(t *testing.T) {
	svc := openAIOAuthCustomRelayTestService()
	account := &domain.Account{ID: 981, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"access_token": "siwc-at", "auth_mode": "siwc", "chatgpt_account_id": "acct-siwc"}}
	for _, stream := range []bool{false, true} {
		for _, passthrough := range []bool{false, true} {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("originator", "codex_cli_rs")
			c.Request.Header.Set("x-codex-turn-state", "must-not-leak")
			body := []byte(`{"model":"gpt-6-sol","input":[{"role":"user","content":"hello","integer":9007199254740993}],"temperature":0.7,"store":true,"stream":false}`)
			var req *http.Request
			var err error
			if passthrough {
				req, err = svc.buildUpstreamRequestOpenAIPassthrough(context.Background(), c, account, body, "siwc-at")
			} else {
				req, err = svc.buildUpstreamRequest(context.Background(), c, account, body, "siwc-at", stream, "isolated-key", false)
			}
			require.NoError(t, err)
			require.Equal(t, "https://api.openai.com/v1/responses", req.URL.String())
			require.Equal(t, "Bearer siwc-at", req.Header.Get("Authorization"))
			require.Empty(t, req.Header.Get("Content-Encoding"))
			require.Empty(t, req.Header.Get("chatgpt-account-id"))
			require.Empty(t, req.Header.Get("originator"))
			require.Empty(t, req.Header.Get("x-codex-turn-state"))
			require.Contains(t, req.Header.Get("User-Agent"), "Sub2API")
			wireBody, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.True(t, gjson.GetBytes(wireBody, "stream").Bool())
			require.False(t, gjson.GetBytes(wireBody, "store").Bool())
			require.False(t, gjson.GetBytes(wireBody, "temperature").Exists())
			require.Equal(t, "9007199254740993", gjson.GetBytes(wireBody, "input.0.integer").Raw)
		}
	}
	wsURL, err := svc.buildOpenAIResponsesWSURL(account)
	require.NoError(t, err)
	require.Equal(t, "wss://api.openai.com/v1/responses", wsURL)
	wsBody := []byte(`{"type":"response.create","model":"gpt-6-sol","stream":true,"background":true,"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"role":"user","content":"hi"}]}`)
	normalized, _, err := normalizeOpenAIOAuthReplayHistoryForAccount(wsBody, account, false, false)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(normalized, "stream").Exists())
	require.False(t, gjson.GetBytes(normalized, "background").Exists())
	require.Equal(t, "high", gjson.GetBytes(normalized, "reasoning.effort").String())
	require.Equal(t, int64(1), gjson.GetBytes(normalized, "input.#").Int())
	headers := http.Header{"Originator": {"codex_cli_rs"}, "Chatgpt-Account-Id": {"acct"}, "Session-Id": {"isolated"}, "Openai-Beta": {openaiws.OpenAIWSBetaV2Value}}
	applyOpenAICodexSemanticRequestHeaders(headers, nil, account, wsBody)
	require.Empty(t, headers.Get("Originator"))
	require.Empty(t, headers.Get("Chatgpt-Account-Id"))
	gotSession := headers.Get("session_id")
	_, err = uuid.Parse(gotSession)
	require.NoError(t, err)
	require.NotEqual(t, "isolated", gotSession)
	require.Equal(t, openaiws.OpenAIWSBetaV2Value, headers.Get("OpenAI-Beta"))
}

func TestSIWCSessionIdentityIsStableAndScoped(t *testing.T) {
	first := http.Header{"Chatgpt-Account-Id": {"acct-a"}, "Session-Id": {"client-session"}}
	second := http.Header{"Chatgpt-Account-Id": {"acct-b"}, "Session-Id": {"client-session"}}
	ApplyOpenAISIWCHeaders(first)
	ApplyOpenAISIWCHeaders(second)
	firstID, secondID := first.Get("session_id"), second.Get("session_id")
	_, err := uuid.Parse(firstID)
	require.NoError(t, err)
	_, err = uuid.Parse(secondID)
	require.NoError(t, err)
	require.NotEqual(t, firstID, secondID)

	repeat := http.Header{"Chatgpt-Account-Id": {"acct-a"}, "Session-Id": {"client-session"}}
	ApplyOpenAISIWCHeaders(repeat)
	require.Equal(t, firstID, repeat.Get("session_id"))

	accountA := &domain.Account{ID: 101}
	accountB := &domain.Account{ID: 202}
	withoutChatGPTIDa := http.Header{"Session-Id": {"client-session"}}
	withoutChatGPTIDb := http.Header{"Session-Id": {"client-session"}}
	ApplyOpenAISIWCHeadersForAccount(withoutChatGPTIDa, accountA)
	ApplyOpenAISIWCHeadersForAccount(withoutChatGPTIDb, accountB)
	require.NotEqual(t, withoutChatGPTIDa.Get("session_id"), withoutChatGPTIDb.Get("session_id"))
}

func TestNormalizeOpenAISIWCFieldsAddsEmptyInputArray(t *testing.T) {
	wire, err := normalizeOpenAISIWCFields([]byte(`{"model":"gpt-5.4"}`), false, false)
	require.NoError(t, err)
	require.True(t, gjson.GetBytes(wire, "input").IsArray())
	require.Equal(t, int64(0), gjson.GetBytes(wire, "input.#").Int())
}

func TestSIWCChatReasoningUsesFinalEffort(t *testing.T) {
	for _, tc := range []struct{ name, fields, want string }{
		{"chat", `"messages":[{"role":"user","content":"hi"}],"reasoning_effort":"none"`, "low"},
		{"mixed shape", `"input":"hi","reasoning_effort":"minimal"`, "low"},
		{"nested wins", `"input":"hi","reasoning_effort":"none","reasoning":{"effort":"high"}`, "high"},
		{"override", `"reasoning":{"effort":"high"},"input":[{"type":"configuration_update","reasoning":{"effort":"minimal"}},{"role":"user","content":"hi"}]`, "low"},
		{"last update", `"input":[{"type":"configuration_update","reasoning":{"effort":"none"}},{"type":"configuration_update","reasoning":{"effort":"max"}},{"role":"user","content":"hi"}]`, "max"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				svc, account, upstream := siwcForwardFixture(false)
				c, _ := newOpenAIImageGenerationControlTestContext(stream, "curl/8.0")
				c.Request.URL.Path = "/v1/chat/completions"
				body := []byte(fmt.Sprintf(`{"model":"gpt-6.2-sol","stream":%t,%s}`, stream, tc.fields))
				result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
				require.NoError(t, err)
				require.Len(t, upstream.Requests, 1)
				require.Equal(t, tc.want, gjson.GetBytes(upstream.LastBody, "reasoning.effort").Str)
				require.False(t, gjson.GetBytes(upstream.LastBody, "reasoning_effort").Exists())
				require.NotContains(t, string(upstream.LastBody), "configuration_update")
				require.NotNil(t, result.ReasoningEffort)
				require.Equal(t, tc.want, *result.ReasoningEffort)
			})
		}
	}
}

func TestSIWCResolvedReasoningEffort(t *testing.T) {
	for _, tc := range []struct{ model, effort, want string }{
		{"gpt-6.2-sol", "none", "low"},
		{"gpt-6.2-sol", "minimal", "low"},
		{"gpt-6.1-sol", "minimal", "low"},
		{"gpt-6.1-terra", "none", "none"},
		{"gpt-6.2-sol", "max", "max"},
		{"gpt-6.2-sol", "unknown", "unknown"},
		{"gpt-6.3-astra", "persistent", "persistent"},
	} {
		t.Run(tc.model+"/"+tc.effort, func(t *testing.T) {
			svc, account, _ := siwcForwardFixture(false)
			// 后续帧可以省略 model，此时使用连接已经解析的模型。
			frame := []byte(fmt.Sprintf(`{"type":"response.create","input":[{"type":"configuration_update","reasoning":{"effort":%q}},{"role":"user","content":"hi"}]}`, tc.effort))
			prepared, err := prepareSIWCWSInput(account, frame, true)
			require.NoError(t, err)
			body, err := svc.prepareOpenAIWSModelParameters(account, prepared, tc.model, nil)
			require.NoError(t, err)
			require.Equal(t, tc.want, gjson.GetBytes(body, "reasoning.effort").Str)
			require.Equal(t, "hi", gjson.GetBytes(body, "input.0.content").Str)
		})
	}
}

func TestSIWCReasoningWireAndUsage(t *testing.T) {
	for _, tc := range []struct {
		name, model, levels, effort, want string
	}{
		{"future", "vendor-future", `[{"effort":"low"},"high"]`, "none", "low"},
		{"preserve minimal", "vendor-future", `["minimal","low"]`, "minimal", "minimal"},
		{"catalog overrides family", "gpt-6.2-sol", `["none","low"]`, "none", "none"},
		{"catalog accepts max", "gpt-5.5", `["low","max"]`, "max", "max"},
		{"catalog uses xhigh", "vendor-future", `["high","xhigh"]`, "max", "xhigh"},
	} {
		for _, auth := range []string{"siwc", "oauth", "apikey"} {
			for _, mode := range []string{"responses", "passthrough", "chat", "mixed", "messages", "ws"} {
				t.Run(tc.name+"/"+auth+"/"+mode, func(t *testing.T) {
					svc, account, upstream := siwcForwardFixture(mode == "passthrough")
					switch auth {
					case "oauth":
						delete(account.Credentials, "auth_mode")
					case "apikey":
						account.Type = domain.AccountTypeAPIKey
						account.Credentials = map[string]any{"api_key": "fixture"}
						account.Extra["use_responses_api"] = true
					}
					c, _ := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
					require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(
						`{"upstream_model_metadata":{"version":1,"models":{%q:{"supported_reasoning_levels":%s}}}}`, tc.model, tc.levels)), &account.Extra))
					if mode == "ws" {
						frame := []byte(fmt.Sprintf(`{"type":"response.create","input":[{"type":"configuration_update","reasoning":{"effort":%q}},{"role":"user","content":"hi"}]}`, tc.effort))
						session := openAIWSIngressSession{ctx: t.Context(), c: c, account: account, service: svc, originalModel: tc.model}
						parsed, err := session.parseClientPayload(2, frame)
						require.NoError(t, err)
						path := "input.0.reasoning.effort"
						if account.IsOpenAISIWC() {
							path = "reasoning.effort"
						}
						require.Equal(t, tc.want, gjson.GetBytes(parsed.payloadRaw, path).Str)
						meta := newOpenAIWSPassthroughUsageMeta(tc.model, parsed.payloadRaw)
						meta.wireEffort = true
						meta.updateFromResponseCreate(parsed.payloadRaw, tc.model, tc.model, nil)
						require.Equal(t, &tc.want, meta.reasoningEffort.Load())
						var decoded map[string]any
						require.NoError(t, json.Unmarshal(parsed.payloadRaw, &decoded))
						require.Equal(t, &tc.want, extractOpenAIWSReasoningEffort(account, decoded, tc.model))
						return
					}
					model := tc.model
					if mode != "passthrough" {
						account.Credentials["model_mapping"] = map[string]any{"public": tc.model, tc.model: "wrong-second-target"}
						model = "public"
					}
					body := []byte(fmt.Sprintf(`{"model":%q,"input":"hi","reasoning":{"effort":%q}}`, model, tc.effort))
					var result *domain.OpenAIForwardResult
					var err error
					switch mode {
					case "messages":
						c.Request.URL.Path = "/v1/messages"
						upstream.Resp = testOpenAICompatSSECompletedResponse("resp_siwc_effort", tc.model, "fixture answer", 29, 7)
						body = []byte(fmt.Sprintf(`{"model":%q,"max_tokens":128,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":%q}}`, model, tc.effort))
						result, err = svc.ForwardAsAnthropic(t.Context(), c, account, body, "", tc.model)
					case "chat", "mixed":
						c.Request.URL.Path = "/v1/chat/completions"
						if mode == "chat" {
							body = []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"reasoning_effort":%q}`, model, tc.effort))
						}
						result, err = svc.ForwardAsChatCompletions(t.Context(), c, account, body, "", "")
					default:
						result, err = svc.Forward(t.Context(), c, account, body)
					}
					require.NoError(t, err)
					require.Len(t, upstream.Requests, 1)
					require.Equal(t, tc.model, gjson.GetBytes(upstream.LastBody, "model").Str)
					require.Equal(t, tc.want, gjson.GetBytes(upstream.LastBody, "reasoning.effort").Str)
					require.Equal(t, &tc.want, result.ReasoningEffort)
				})
			}
		}
	}
}

func TestSIWCReasoningCapabilityPrecedence(t *testing.T) {
	_, account, _ := siwcForwardFixture(false)
	require.NoError(t, json.Unmarshal([]byte(`{
		"model_metadata_overrides":{"future":{"supported_reasoning_levels":["none","low"]}},
		"upstream_model_metadata":{"version":1,"models":{"future":{"supported_reasoning_levels":["low"]}}}
	}`), &account.Extra))
	require.Equal(t, "none", openAIWireEffort("none", "future", account))
	delete(account.Extra, "model_metadata_overrides")
	require.Equal(t, "low", openAIWireEffort("none", "future", account))

	for _, tc := range []struct{ name, model, fields, raw, want string }{
		{"no metadata", "vendor-future", `{}`, "minimal", "minimal"},
		{"no low", "vendor-future", `{"supported_reasoning_levels":["medium","high"]}`, "none", "none"},
		{"explicit disabled", "gpt-6.2-sol", `{"supports_reasoning":false,"supported_reasoning_levels":["low"]}`, "none", "none"},
		{"empty levels", "gpt-6.2-sol", `{"supported_reasoning_levels":[]}`, "none", "none"},
		{"boolean only", "vendor-future", `{"supports_reasoning":true}`, "none", "none"},
		{"prefer minimal", "vendor-future", `{"supported_reasoning_levels":["low","minimal"]}`, "none", "minimal"},
		{"prefer none", "vendor-future", `{"supported_reasoning_levels":["low","none"]}`, "minimal", "none"},
		{"bundled model outside legacy families", "o3-mini", `{}`, "none", "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, account, _ := siwcForwardFixture(false)
			require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"model_metadata_overrides":{%q:%s}}`, tc.model, tc.fields)), &account.Extra))
			require.Equal(t, tc.want, openAIWireEffort(tc.raw, tc.model, account))
		})
	}
}

func TestOpenAIWireEffortUsesAccountCatalogForNonSIWC(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture"},
		Extra:       map[string]any{},
	}
	require.NoError(t, json.Unmarshal([]byte(`{"upstream_model_metadata":{"version":1,"models":{"vendor-future":{"supported_reasoning_levels":["low","high"]}}}}`), &account.Extra))

	for _, tc := range []struct {
		name, body, want string
	}{
		{"flat none falls to declared low", `{"model":"vendor-future","reasoning_effort":"none"}`, "low"},
		{"flat minimal falls to declared low", `{"model":"vendor-future","reasoning_effort":"minimal"}`, "low"},
		{"nested high remains declared", `{"model":"vendor-future","reasoning":{"effort":"high"}}`, "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := normalizeOpenAIWireEffort([]byte(tc.body), "vendor-future", account, "", "")
			require.NoError(t, err)
			require.Equal(t, tc.want, gjson.GetBytes(out, "reasoning.effort").String()+gjson.GetBytes(out, "reasoning_effort").String())
		})
	}
}

func TestOpenAIAccountEffortRespectsGroupCeiling(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
	require.NoError(t, json.Unmarshal([]byte(`{"model_metadata_overrides":{"future":{"supported_reasoning_levels":["low","high"]}}}`), &account.Extra))
	body := []byte(`{"model":"future","input":"hello","reasoning":{"effort":"minimal"}}`)
	ctx := WithOpenAIReasoningEffortPolicy(t.Context(), "minimal", nil, "")
	_, err := svc.Forward(ctx, c, account, body)
	require.ErrorContains(t, err, "above the group limit")
	require.Equal(t, http.StatusBadRequest, c.Writer.Status())
	require.Empty(t, upstream.Requests)
	_, err = svc.prepareOpenAIWSModelParameters(account, body, "future", &openaiws.OpenAIWSIngressHooks{MaxReasoningEffort: "minimal"})
	require.ErrorContains(t, err, "above the group limit")
}

func TestOpenAIAccountEffortCeilingHonorsOverLimitAction(t *testing.T) {
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey}
	body := []byte(`{"model":"vendor-future","reasoning":{"effort":"high"}}`)
	out, err := normalizeOpenAIWireEffort(body, "vendor-future", account, "low", "")
	require.NoError(t, err)
	require.Equal(t, "low", gjson.GetBytes(out, "reasoning.effort").String())

	ctx := WithOpenAIReasoningEffortPolicy(t.Context(), "low", nil, ReasoningEffortOverLimitDeny)
	c, _ := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
	_, err = finalOpenAIEffort(ctx, c, account, body, "vendor-future", writeResponsesError)
	require.True(t, IsReasoningEffortPolicyDenied(err))
	require.Equal(t, http.StatusForbidden, c.Writer.Status())
}

func TestOpenAIAccountEffortCeilingUsesDeclaredSupportedLevel(t *testing.T) {
	for _, tc := range []struct {
		name, levels, body, ceiling, want string
	}{
		{"capped value uses lower declared level", `["low","high"]`, `{"model":"vendor-future","reasoning":{"effort":"high"}}`, "medium", "low"},
		{"already capped value uses lower declared level", `["low","high"]`, `{"model":"vendor-future","reasoning":{"effort":"medium"}}`, "medium", "low"},
		{"highest valid independent of order", `["high","low","minimal"]`, `{"reasoning":{"effort":"high"}}`, "medium", "low"},
		{"unknown levels keep ceiling behavior", `["future-tier"]`, `{"reasoning":{"effort":"high"}}`, "medium", "medium"},
		{"unranked input stays unchanged", `["low","high"]`, `{"reasoning":{"effort":"future-tier"}}`, "medium", "future-tier"},
		{"missing metadata keeps ceiling behavior", "", `{"model":"vendor-future","reasoning":{"effort":"high"}}`, "medium", "medium"},
		{"empty declared levels keep ceiling behavior", `[]`, `{"model":"vendor-future","reasoning":{"effort":"high"}}`, "medium", "medium"},
		{"no ceiling keeps original value", `["low","high"]`, `{"model":"vendor-future","reasoning":{"effort":"medium"}}`, "", "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &domain.Account{
				Platform:    domain.PlatformOpenAI,
				Type:        domain.AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "fixture"},
				Extra:       map[string]any{},
			}
			if tc.levels != "" {
				require.NoError(t, json.Unmarshal([]byte(fmt.Sprintf(`{"upstream_model_metadata":{"version":1,"models":{"vendor-future":{"supported_reasoning_levels":%s}}}}`, tc.levels)), &account.Extra))
			}
			out, err := normalizeOpenAIWireEffort([]byte(tc.body), "vendor-future", account, tc.ceiling, "")
			require.NoError(t, err)
			require.Equal(t, tc.want, gjson.GetBytes(out, "reasoning.effort").String())
		})
	}
}

func TestOpenAIAccountEffortCeilingRejectsUnsupportedMinimumBeforeLimit(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture"},
		Extra:       map[string]any{},
	}
	require.NoError(t, json.Unmarshal([]byte(`{"upstream_model_metadata":{"version":1,"models":{"vendor-future":{"supported_reasoning_levels":["medium","high"]}}}}`), &account.Extra))

	_, err := normalizeOpenAIWireEffort([]byte(`{"model":"vendor-future","reasoning":{"effort":"high"}}`), "vendor-future", account, "low", "")
	require.ErrorContains(t, err, "above the group limit")
}

func TestOpenAIAccountEffortCeilingDenyPrecedesCapabilityDowngrade(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture"},
		Extra:       map[string]any{},
	}
	require.NoError(t, json.Unmarshal([]byte(`{"upstream_model_metadata":{"version":1,"models":{"vendor-future":{"supported_reasoning_levels":["low","high"]}}}}`), &account.Extra))

	_, err := normalizeOpenAIWireEffort([]byte(`{"model":"vendor-future","reasoning":{"effort":"high"}}`), "vendor-future", account, "medium", ReasoningEffortOverLimitDeny)
	var denied *ReasoningEffortOverLimitError
	require.ErrorAs(t, err, &denied)
	require.Equal(t, "high", denied.Requested)
	require.NoError(t, json.Unmarshal([]byte(`{"model_metadata_overrides":{"vendor-future":{"supported_reasoning_levels":["xhigh"]}}}`), &account.Extra))
	_, err = normalizeOpenAIWireEffort([]byte(`{"reasoning":{"effort":"max"}}`), "vendor-future", account, "xhigh", ReasoningEffortOverLimitDeny)
	require.ErrorAs(t, err, &denied)
	require.Equal(t, "max", denied.Requested)
}

func TestSIWCReasoningAtWSIngress(t *testing.T) {
	const model = "gpt-6.2-sol"
	svc, account, _ := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
	session := openAIWSIngressSession{ctx: context.Background(), c: c, account: account, service: svc, originalModel: model}
	frame := []byte(`{"type":"response.create","reasoning":{"effort":"high"},"input":[{"type":"configuration_update","reasoning":{"effort":"none"}},{"role":"user","content":"hi"}]}`)
	parsed, err := session.parseClientPayload(2, frame)
	require.NoError(t, err)
	require.Equal(t, model, gjson.GetBytes(parsed.payloadRaw, "model").Str)
	require.Equal(t, "low", gjson.GetBytes(parsed.payloadRaw, "reasoning.effort").Str)
	require.NotContains(t, string(parsed.payloadRaw), "configuration_update")

	// 无 SIWC 账号时，不能把专用协议的转换应用到其他连接。
	unchanged, err := svc.prepareOpenAIWSModelParameters(nil, frame, model, nil)
	require.NoError(t, err)
	require.Equal(t, frame, unchanged)
}

func TestSIWCStrictReasoningSeesOriginalEffort(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		svc, account, upstream := siwcForwardFixture(passthrough)
		svc.cfg.Gateway.OpenAIGPT63StrictReasoning = true
		c, rec := newOpenAIImageGenerationControlTestContext(true, "curl/8.0")
		body := []byte(`{"model":"gpt-6.3-astra","input":[{"type":"configuration_update","reasoning":{"effort":"none"}},{"role":"user","content":"hi"}]}`)
		_, err := svc.Forward(context.Background(), c, account, body)
		require.ErrorContains(t, err, "does not support reasoning effort")
		require.Equal(t, http.StatusBadRequest, rec.Code)
		require.Empty(t, upstream.Requests)
	}
}

func TestNormalizeOpenAISIWCBodyRejectsUnsupportedPassthroughItems(t *testing.T) {
	for _, body := range []string{
		`{"model":"gpt-5.4","input":[{"type":"computer_call","call_id":"call_1"}]}`,
		`{"model":"gpt-5.4","input":[{"type":123,"id":"item_1"}]}`,
	} {
		_, err := normalizeOpenAISIWCBody([]byte(body), false, false)
		var problem *siwcInputError
		require.ErrorAs(t, err, &problem)
		require.Contains(t, []string{"unsupported_input", "invalid_input"}, problem.code)
	}
}

func TestNormalizeOpenAISIWCBodyCanonicalizesPassthroughMessage(t *testing.T) {
	wire, err := normalizeOpenAISIWCBody([]byte(`{"model":"gpt-5.4","input":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`), false, false)
	require.NoError(t, err)
	require.Equal(t, "input_text", gjson.GetBytes(wire, "input.0.content.0.type").String())
	require.True(t, gjson.GetBytes(wire, "stream").Bool())
	require.False(t, gjson.GetBytes(wire, "store").Bool())
}

func TestNormalizeSIWCWSConversationItemRejectsUnsupportedItem(t *testing.T) {
	_, err := normalizeSIWCWSConversationItem([]byte(`{"type":"conversation.item.create","item":{"type":"computer_call"}}`))
	var problem *siwcInputError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "unsupported_input", problem.code)
}

func TestNormalizeSIWCWSConversationItemRejectsStandaloneConfigurationUpdate(t *testing.T) {
	_, err := normalizeSIWCWSConversationItem([]byte(`{"type":"conversation.item.create","item":{"type":"configuration_update","reasoning":{"effort":"high"}}}`))
	var problem *siwcInputError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "item.type", problem.param)
	require.Equal(t, "unsupported_input", problem.code)
}

func TestNormalizeSIWCWSConversationItemCanonicalizesSupportedMessage(t *testing.T) {
	payload := []byte(`{"type":"conversation.item.create","item":{"role":"user","content":[{"type":"text","text":"hello"}]}}`)
	normalized, err := normalizeSIWCWSConversationItem(payload)
	require.Nil(t, err)
	require.Equal(t, "message", gjson.GetBytes(normalized, "item.type").String())
	require.Equal(t, "input_text", gjson.GetBytes(normalized, "item.content.0.type").String())
	require.Equal(t, "hello", gjson.GetBytes(normalized, "item.content.0.text").String())
}

func TestSIWCPassthroughDoesNotUseCodexTurnStateOrFingerprint(t *testing.T) {
	svc := openAIOAuthCustomRelayTestService()
	svc.cfg.Gateway.ForceCodexCLI = true
	account := &domain.Account{
		ID: 982, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "siwc-at", "auth_mode": "siwc"},
	}
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("Session-Id", "client-session")
	body := []byte(`{"model":"gpt-5.4","input":"hello"}`)

	require.Empty(t, openAIPassthroughTurnStateKey(c, account, body))
	ids := &codexFingerprintIDs{
		mode: domain.CodexFingerprintFull, fullSimulation: true,
		installationID: "codex-installation", sessionID: "codex-session",
		threadID: "codex-thread", turnID: "codex-turn",
		profile: codexSimulationProfile{userAgent: "codex-simulation"},
	}
	req, err := svc.buildUpstreamRequestOpenAIPassthroughWithFingerprint(context.Background(), c, account, body, "siwc-at", ids)
	require.NoError(t, err)
	require.Contains(t, req.Header.Get("User-Agent"), "Sub2API")
	require.Empty(t, req.Header.Get("X-Codex-Installation-ID"))
	require.Empty(t, req.Header.Get("X-Codex-Window-ID"))
	require.Empty(t, req.Header.Get("X-Codex-Beta-Features"))
	require.Empty(t, req.Header.Get(gatewayprotocol.OpenAICodexRoutingHintHeader))
}

func TestSIWCCompactBodyAndLegacyAccountIsolation(t *testing.T) {
	body := []byte(`{"model":"gpt-6-sol","stream":true,"store":true,"input":"hi"}`)
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc"}}
	_, _, err := normalizeOpenAIOAuthReplayHistoryForAccount(body, account, true, false)
	var problem *siwcInputError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "unsupported_endpoint", problem.code)
	account.Credentials = nil
	legacy, _, err := normalizeOpenAIOAuthReplayHistoryForAccount(body, account, false, false)
	require.NoError(t, err)
	require.JSONEq(t, string(body), string(legacy))
	account.Type = domain.AccountTypeAPIKey
	account.Credentials = map[string]any{"auth_mode": "siwc"}
	require.False(t, account.IsOpenAISIWC(), "SIWC is only an OAuth credential protocol")
}

func TestSIWCRequestPlanSeparatesHTTPAndWSContracts(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","stream":false,"store":true,"max_output_tokens":128,"max_tool_calls":4,"metadata":{"x":1},"top_p":0.8,"truncation":"auto","background":false,"client_metadata":{"x":1},"input":"hello"}`)
	httpPlan, err := prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	httpBody := httpPlan.body
	require.False(t, gjson.GetBytes(httpBody, "previous_response_id").Exists())
	for _, field := range []string{"max_output_tokens", "max_tool_calls", "metadata", "top_p", "truncation", "background", "client_metadata"} {
		require.False(t, gjson.GetBytes(httpBody, field).Exists(), field)
	}
	require.False(t, gjson.GetBytes(httpBody, "stream").Bool())
	require.Equal(t, "message", gjson.GetBytes(httpBody, "input.0.type").String())
	require.Equal(t, "user", gjson.GetBytes(httpBody, "input.0.role").String())

	body = []byte(`{"model":"gpt-5.4","previous_response_id":"resp_old","input":"hello"}`)
	_, err = prepareSIWCRequestPlan(body, siwcTransportHTTP, false, nil)
	require.Error(t, err)
	wsPlan, err := prepareSIWCRequestPlan(body, siwcTransportWebSocket, true, nil)
	require.NoError(t, err)
	require.Equal(t, "resp_old", gjson.GetBytes(wsPlan.body, "previous_response_id").String())
}

func TestSIWCRequestPlanRejectsUnsupportedHostedToolBeforeDispatch(t *testing.T) {
	_, err := prepareSIWCRequestPlan([]byte(`{"model":"gpt-5.4","input":"hello","tools":[{"type":"image_generation"}]}`), siwcTransportHTTP, false, nil)
	require.Error(t, err)
	var problem *siwcInputError
	require.ErrorAs(t, err, &problem)
	require.Equal(t, "tools[0]", problem.param)
}

func TestSIWCMessagesApplyReasoningPolicyBeforeCapabilityNormalization(t *testing.T) {
	for _, tc := range []struct {
		name, request, from, to, want string
	}{
		{
			name:    "deny sees none before low fallback",
			request: `{"model":"vendor-future","max_tokens":128,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"}}`,
			from:    "none",
			to:      "deny",
			want:    "reasoning effort \"none\" is denied by this group's mapping policy",
		},
		{
			name:    "none maps to high before adaptation",
			request: `{"model":"vendor-future","max_tokens":128,"messages":[{"role":"user","content":"hi"}],"thinking":{"type":"disabled"}}`,
			from:    "none",
			to:      "high",
			want:    "high",
		},
		{
			name:    "mapped minimal adapts to supported low",
			request: `{"model":"vendor-future","max_tokens":128,"messages":[{"role":"user","content":"hi"}],"output_config":{"effort":"high"}}`,
			from:    "high",
			to:      "minimal",
			want:    "low",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, account, upstream := siwcForwardFixture(false)
			c, _ := newOpenAIImageGenerationControlTestContext(false, "curl/8.0")
			c.Request.URL.Path = "/v1/messages"
			upstream.Resp = testOpenAICompatSSECompletedResponse("resp_siwc_policy", "vendor-future", "fixture answer", 29, 7)
			require.NoError(t, json.Unmarshal([]byte(`{"upstream_model_metadata":{"version":1,"models":{"vendor-future":{"supported_reasoning_levels":["low","high"]}}}}`), &account.Extra))
			mappings, err := NormalizeReasoningEffortMappings(domain.PlatformOpenAI, []domain.ReasoningEffortMapping{{From: tc.from, To: tc.to}})
			require.NoError(t, err)
			ctx := WithOpenAIReasoningEffortPolicyForModel(t.Context(), "", mappings, "", "vendor-future")
			result, err := svc.ForwardAsAnthropic(ctx, c, account, []byte(tc.request), "", "vendor-future")
			if tc.to == "deny" {
				require.ErrorContains(t, err, tc.want)
				require.Equal(t, http.StatusForbidden, c.Writer.Status())
				require.Empty(t, upstream.Requests)
				return
			}
			require.NoError(t, err)
			require.Len(t, upstream.Requests, 1)
			require.Equal(t, tc.want, gjson.GetBytes(upstream.LastBody, "reasoning.effort").String())
			require.NotNil(t, result.ReasoningEffort)
			require.Equal(t, tc.want, *result.ReasoningEffort)
		})
	}
}
