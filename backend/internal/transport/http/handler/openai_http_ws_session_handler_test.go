package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/DR-lin-eng/sub2api-no2api/internal/transport/http/server/middleware"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type httpWSSessionHandlerUpstream struct {
	service.HTTPUpstream
	backup         *httpWSSessionHandlerUpstream
	imageBridge    bool
	siwc           bool
	closeAfterTurn bool
	mu             sync.Mutex
	requests       [][]byte
	responses      []string
	wsDials        atomic.Int32
	httpCalls      atomic.Int32
}

func (u *httpWSSessionHandlerUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := coderws.Accept(w, r, nil)
	if err != nil {
		return
	}
	u.wsDials.Add(1)
	defer func() { _ = conn.CloseNow() }()
	for {
		_, request, readErr := conn.Read(r.Context())
		if readErr != nil {
			return
		}
		u.mu.Lock()
		index := len(u.requests)
		u.requests = append(u.requests, append([]byte(nil), request...))
		if index >= len(u.responses) {
			u.mu.Unlock()
			return
		}
		response := u.responses[index]
		u.mu.Unlock()
		for event := range strings.SplitSeq(response, "\n") {
			if err := conn.Write(r.Context(), coderws.MessageText, []byte(event)); err != nil {
				return
			}
		}
		if u.closeAfterTurn {
			_ = conn.Close(coderws.StatusNormalClosure, "fixture upstream truncation")
			return
		}
	}
}

func (u *httpWSSessionHandlerUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.httpCalls.Add(1)
	return nil, fmt.Errorf("unexpected upstream HTTP request in full WS session")
}

func (u *httpWSSessionHandlerUpstream) payloads() [][]byte {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([][]byte, len(u.requests))
	for index, request := range u.requests {
		out[index] = append([]byte(nil), request...)
	}
	return out
}

// These requests pass through the real HTTP handler, scheduling, tool-input
// admission, gateway, connection pool and WS relay. A Forward-only fixture
// would miss the HTTP handler's previous_response_id and orphan-tool guards.
func TestHTTPWSSessionHandlerThreeHTTPRequestsKeepToolContinuationOnWS(t *testing.T) {
	for _, test := range []struct {
		name, compat         string
		enforce, imageBridge bool
	}{
		{name: "compat_off", compat: "off"},
		{name: "compat_on", compat: "on"},
		{name: "compat_on_codex_enforce", compat: "on", enforce: true},
		{name: "codex_image_bridge", compat: "off", imageBridge: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			runHTTPWSSessionHandlerToolContinuation(t, test.compat, test.enforce, test.imageBridge)
		})
	}
}

func runHTTPWSSessionHandlerToolContinuation(t *testing.T, compatMode string, enforce, imageBridge bool) {
	t.Helper()
	const (
		firstUser  = `{"type":"message","role":"user","content":[{"type":"input_text","text":"look up the fixture"}]}`
		toolCall   = `{"type":"function_call","id":"fc_handler_1","status":"completed","call_id":"call_handler_1","name":"lookup","arguments":"{}"}`
		toolOutput = `{"type":"function_call_output","call_id":"call_handler_1","output":"fixture result"}`
		answer     = `{"type":"message","id":"msg_handler_2","status":"completed","role":"assistant","content":[{"type":"output_text","text":"fixture result","annotations":[],"logprobs":[]}]}`
		followUp   = `{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}`
		tools      = `[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{}}}]`
	)
	completed := func(id, output string) string {
		return fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"model":"gpt-5.6","status":"completed","output":%s,"usage":{"input_tokens":4,"output_tokens":2}}}`, id, output)
	}
	upstream := &httpWSSessionHandlerUpstream{imageBridge: imageBridge, responses: []string{
		completed("resp_handler_full_1", "["+toolCall+"]"),
		completed("resp_handler_full_2", "["+answer+"]"),
		completed("resp_handler_full_3", "[]"),
	}}
	post, usage := newHTTPWSSessionHandler(t, upstream, compatMode, enforce)
	for index, request := range []string{
		fmt.Sprintf(`{"model":"gpt-5.6","stream":true,"store":false,"tools":%s,"input":[%s]}`, tools, firstUser),
		fmt.Sprintf(`{"model":"gpt-5.6","stream":true,"store":false,"tools":%s,"previous_response_id":"resp_handler_full_1","input":[%s]}`, tools, toolOutput),
		fmt.Sprintf(`{"model":"gpt-5.6","stream":true,"store":false,"tools":%s,"input":[%s,%s,%s,%s,%s]}`, tools, firstUser, toolCall, toolOutput, answer, followUp),
	} {
		status, wire := post(request)
		require.Equal(t, http.StatusOK, status, "turn %d: %s", index+1, wire)
		require.Contains(t, string(wire), fmt.Sprintf("resp_handler_full_%d", index+1))
		require.Contains(t, string(wire), "response.completed")
	}

	require.Equal(t, int32(1), upstream.wsDials.Load())
	require.Zero(t, upstream.httpCalls.Load())
	payloads := upstream.payloads()
	require.Len(t, payloads, 3)
	if imageBridge {
		for _, frame := range payloads {
			require.True(t, gjson.GetBytes(frame, `tools.#(type=="image_generation")`).Exists())
		}
	}
	require.Equal(t, "resp_handler_full_1", gjson.GetBytes(payloads[1], "previous_response_id").String())
	require.Len(t, gjson.GetBytes(payloads[1], "input").Array(), 1)
	require.JSONEq(t, toolOutput, gjson.GetBytes(payloads[1], "input.0").Raw)
	// 显式 parent 可指向任意已验证的分支。下一轮完整历史仍走 WS，重新建立基线。
	require.False(t, gjson.GetBytes(payloads[2], "previous_response_id").Exists())
	require.Len(t, gjson.GetBytes(payloads[2], "input").Array(), 5)
	require.JSONEq(t, toolOutput, gjson.GetBytes(payloads[2], "input.2").Raw)
	require.JSONEq(t, followUp, gjson.GetBytes(payloads[2], "input.4").Raw)
	for range 3 {
		select {
		case log := <-usage:
			require.Equal(t, int64(99031), log.AccountID)
			require.True(t, log.OpenAIWSMode)
			require.Equal(t, 2, log.OutputTokens)
		case <-time.After(3 * time.Second):
			t.Fatal("missing HTTP→WS turn usage log")
		}
	}
}

func TestHTTPWSSessionHandlerSIWCToolAndExplicitContinuation(t *testing.T) {
	const (
		user = `{"type":"message","role":"user","content":"lookup"}`
		call = `{"type":"function_call","id":"fc_1","call_id":"call_1","name":"lookup","arguments":"{}","status":"completed"}`
		done = `{"type":"function_call_output","call_id":"call_1","output":"done"}`
	)
	upstream := &httpWSSessionHandlerUpstream{siwc: true}
	for i, output := range []string{"[" + call + "]", "[]", "[]"} {
		upstream.responses = append(upstream.responses, fmt.Sprintf(
			`{"type":"response.completed","response":{"id":"resp_siwc_%d","model":"gpt-5.6","status":"completed","output":%s,"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}}}`, i+1, output))
	}
	post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
	for i, input := range []string{
		`"input":[` + user + `]`,
		`"input":[` + user + `,` + call + `,` + done + `]`,
		`"previous_response_id":"resp_siwc_2","input":[{"role":"user","content":"continue"}]`,
	} {
		status, body := post(`{"model":"gpt-5.6","stream":true,"tools":[{"type":"function","name":"lookup"}],` + input + `}`)
		require.Equal(t, http.StatusOK, status, "turn %d: %s", i+1, body)
		require.Contains(t, string(body), fmt.Sprintf("resp_siwc_%d", i+1))
	}
	require.Equal(t, int32(1), upstream.wsDials.Load())
	require.Zero(t, upstream.httpCalls.Load())
	frames := upstream.payloads()
	require.Len(t, frames, 3)
	require.Equal(t, "resp_siwc_1", gjson.GetBytes(frames[1], "previous_response_id").Str)
	require.JSONEq(t, "["+done+"]", gjson.GetBytes(frames[1], "input").Raw)
	require.Equal(t, "resp_siwc_2", gjson.GetBytes(frames[2], "previous_response_id").Str)
	require.Len(t, usage, 3)
	for range 3 {
		log := <-usage
		require.True(t, log.OpenAIWSMode)
		require.Equal(t, 7, log.InputTokens)
		require.Equal(t, 4, log.CacheReadTokens)
		require.Equal(t, 3, log.OutputTokens)
	}
}

func TestHTTPWSSessionHandlerErrorAfterOutput(t *testing.T) {
	const delta = `{"type":"response.output_text.delta","delta":"hello"}`
	const failure = `{"type":"error","error":{"code":"server_error","message":"fixture error"},"usage":{"input_tokens":11,"output_tokens":3}}`
	upstream := &httpWSSessionHandlerUpstream{responses: []string{delta + "\n" + failure}}
	post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
	status, body := post(`{"model":"gpt-5.6","stream":true,"input":[{"role":"user","content":"hello"}]}`)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "data: "+delta+"\n\ndata: "+failure+"\n\n", string(body))
	require.Len(t, upstream.payloads(), 1)
	require.Len(t, usage, 1)
	require.Equal(t, 3, (<-usage).OutputTokens)
}

func TestHTTPWSSessionHandlerOverloadAfterImage(t *testing.T) {
	const image = `{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_test","status":"completed","result":"final-image"}}`
	const overload = `{"type":"error","error":{"code":"server_is_overloaded","message":"fixture error"}}`
	upstream := &httpWSSessionHandlerUpstream{responses: []string{image + "\n" + overload}}
	post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
	status, body := post(`{"model":"gpt-5.6","stream":false,"input":[{"role":"user","content":"hello"}]}`)
	require.Equal(t, http.StatusServiceUnavailable, status, "%s", body)
	require.True(t, gjson.GetBytes(body, "error").Exists())
	require.Len(t, upstream.payloads(), 1)
	require.Len(t, usage, 1)
	require.Equal(t, 1, (<-usage).ImageCount)
}

func TestHTTPWSSessionHandlerMissingFinalResponse(t *testing.T) {
	for _, tc := range []struct {
		name, events   string
		tokens, images int
	}{
		{"completed", `{"type":"response.completed","usage":{"input_tokens":11,"output_tokens":3}}`, 11, 0},
		{"incomplete", `{"type":"response.incomplete","usage":{"input_tokens":11,"output_tokens":3}}`, 11, 0},
		{"reported_images", `{"type":"response.done","usage":{"images":2}}`, 0, 2},
		{"image", `{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_test","status":"completed","result":"final-image"}}` + "\n" + `{"type":"response.done"}`, 0, 1},
		{"unmetered", `{"type":"response.done"}`, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpWSSessionHandlerUpstream{responses: []string{tc.events}}
			post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
			status, body := post(`{"model":"gpt-5.6","stream":false,"input":[{"role":"user","content":"hello"}]}`)
			require.Equal(t, http.StatusBadGateway, status)
			require.True(t, gjson.ValidBytes(body) && gjson.GetBytes(body, "error").Exists())
			require.Len(t, upstream.payloads(), 1)
			require.Zero(t, upstream.httpCalls.Load())
			if tc.tokens == 0 && tc.images == 0 {
				require.Empty(t, usage)
				return
			}
			require.Len(t, usage, 1)
			log := <-usage
			require.Equal(t, tc.tokens, log.InputTokens)
			require.Equal(t, tc.images, log.ImageCount)
		})
	}
}

func TestHTTPWSHandlerUsageSnapshots(t *testing.T) {
	const usage = `"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}`
	const progress = `{"type":"response.in_progress","response":{"id":"resp_p",` + usage + `}}` + "\n"
	const completed = `{"type":"response.completed","response":{"id":"resp_p","status":"completed","output":[]`
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name, events string
			status       int
		}{
			{"terminal_only", completed + "," + usage + "}}", http.StatusOK},
			{"same_snapshot", progress + completed + "," + usage + "}}", http.StatusOK},
			{"missing_final_usage", progress + completed + "}}", http.StatusOK},
			{"zero_final_usage", progress + completed + `,"usage":{"input_tokens":0,"output_tokens":0}}}`, http.StatusOK},
			{"overload", progress + `{"type":"error","error":{"code":"server_is_overloaded","message":"busy"}}`, http.StatusServiceUnavailable},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				upstream := &httpWSSessionHandlerUpstream{responses: []string{tc.events}}
				post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
				status, body := post(fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"input":"hello"}`, stream))
				require.Equal(t, tc.status, status, "%s", body)
				require.Len(t, upstream.payloads(), 1)
				require.Len(t, usage, 1)
				log := <-usage
				require.Equal(t, 7, log.InputTokens)
				require.Equal(t, 4, log.CacheReadTokens)
				require.Equal(t, 3, log.OutputTokens)
				require.Positive(t, log.TotalCost)
			})
		}
	}
}

func TestHTTPWSHandlerRepairOnlyBeforeUpstreamWork(t *testing.T) {
	const reject = `{"type":"error","status":400,"error":{"type":"invalid_request_error","code":"unsupported_parameter","param":"truncation","message":"Unsupported parameter: 'truncation'."}}`
	const corrected = `{"type":"response.completed","response":{"id":"resp_retry","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":1}}}`
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct{ name, progress string }{
			{"no_work", ""},
			{"text", `{"type":"response.output_text.delta","delta":"hello"}`},
			{"tool", `{"type":"response.web_search_call.completed","output_index":0,"item_id":"ws_1"}`},
			{"tool_item", `{"type":"response.output_item.done","item":{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q"}}}`},
			{"only_total", `{"type":"response.in_progress","response":{"usage":{"total_tokens":5}}}`},
			{"tool_usage", `{"type":"response.in_progress","response":{"tool_usage":{"web_search":{"requests":1}}}}`},
			{"usage", `{"type":"response.in_progress","response":{"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}}}`},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				events := reject
				if tc.progress != "" {
					events = tc.progress + "\n" + reject
				}
				upstream := &httpWSSessionHandlerUpstream{responses: []string{events, corrected}}
				post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
				status, body := post(fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"truncation":"auto","input":[{"role":"user","content":"hello"}]}`, stream))
				frames := upstream.payloads()
				require.Zero(t, upstream.httpCalls.Load())
				if tc.progress == "" {
					require.Equal(t, http.StatusOK, status)
					require.Len(t, frames, 2)
					require.False(t, gjson.GetBytes(frames[1], "truncation").Exists())
					require.Contains(t, string(body), "resp_retry")
					require.Len(t, usage, 1)
					require.Equal(t, 5, (<-usage).InputTokens)
					return
				}
				require.Len(t, frames, 1)
				require.NotContains(t, string(body), "resp_retry")
				if tc.name == "usage" {
					require.Len(t, usage, 1)
					log := <-usage
					require.Equal(t, 7, log.InputTokens)
					require.Equal(t, 4, log.CacheReadTokens)
					require.Equal(t, 3, log.OutputTokens)
				} else {
					require.Empty(t, usage)
				}
			})
		}
	}
}

func TestHTTPWSHandlerErrorUsageValidation(t *testing.T) {
	for name, event := range map[string]string{
		"boolean":  `{"type":"error","error":{"code":"server_is_overloaded"},"usage":{"input_tokens":true}}`,
		"fraction": `{"type":"response.failed","response":{"error":{"code":"server_is_overloaded"},"usage":{"input_tokens":12.5}}}`,
		"string":   `{"type":"response.failed","response":{"error":{"code":"server_is_overloaded"},"usage":{"input_tokens":"12"}}}`,
		"echo":     `{"type":"error","error":{"code":"server_is_overloaded"},"data":{"usage":{"input_tokens":12}}}`,
		"negative": `{"type":"response.failed","response":{"error":{"code":"server_is_overloaded"},"usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":-1}}}}`,
		"images":   `{"type":"error","error":{"code":"server_is_overloaded"},"usage":{"images":true}}`,
		"valid":    `{"type":"error","error":{"code":"server_is_overloaded"},"usage":{"input_tokens":12}}`,
	} {
		t.Run(name, func(t *testing.T) {
			upstream := &httpWSSessionHandlerUpstream{responses: []string{event}}
			post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
			status, _ := post(`{"model":"gpt-5.6","stream":false,"input":"hello"}`)
			require.Equal(t, http.StatusServiceUnavailable, status)
			require.Len(t, upstream.payloads(), 1)
			if name == "valid" {
				require.Len(t, usage, 1)
				require.Equal(t, 12, (<-usage).InputTokens)
			} else {
				require.Empty(t, usage)
			}
		})
	}
}

func TestHTTPWSHandlerSIWCRejectionUsage(t *testing.T) {
	const rejection = `{"type":"error","status":400,"error":{"code":"subscription_sharing_unsupported_capability"},`
	const valid = `"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}`
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			name, events string
			metered      bool
		}{
			{"echo", rejection + `"data":{"usage":{"input_tokens":999}}}`, false},
			{"fraction", rejection + `"usage":{"input_tokens":12.5}}`, false},
			{"duplicate", rejection + `"usage":{"input_tokens":12,"input_tokens":18}}`, false},
			{"valid", rejection + valid + "}", true},
			{"prior_usage", `{"type":"response.in_progress","response":{` + valid + "}}\n" + rejection + `"data":{"usage":{"input_tokens":999}}}`, true},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.name, stream), func(t *testing.T) {
				upstream := &httpWSSessionHandlerUpstream{siwc: true, responses: []string{tc.events}}
				post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
				status, body := post(fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"input":[{"role":"user","content":"hello"}]}`, stream))
				require.Len(t, upstream.payloads(), 1)
				require.Zero(t, upstream.httpCalls.Load())
				require.Equal(t, http.StatusBadRequest, status, "%s", body)
				if !tc.metered {
					require.Empty(t, usage)
					return
				}
				require.Len(t, usage, 1)
				log := <-usage
				require.True(t, log.OpenAIWSMode)
				require.Equal(t, 7, log.InputTokens)
				require.Equal(t, 4, log.CacheReadTokens)
				require.Equal(t, 3, log.OutputTokens)
			})
		}
	}
}

func TestHTTPWSSessionHandlerReportedImages(t *testing.T) {
	const item = `{"type":"response.output_item.done","item":{"type":"image_generation_call","id":"ig_test","status":"completed","result":"final-image"}}`
	const final = `{"type":"response.completed","response":{"id":"resp_images","status":"completed","output":[],"tool_usage":{"image_gen":{"images":2}}}}`
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			upstream := &httpWSSessionHandlerUpstream{responses: []string{item + "\n" + final}}
			post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
			status, body := post(fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"input":"hello"}`, stream))
			require.Equal(t, http.StatusOK, status, "%s", body)
			require.Len(t, upstream.payloads(), 1)
			require.Len(t, usage, 1)
			require.Equal(t, 2, (<-usage).ImageCount)
		})
	}
}

func TestHTTPWSSessionHandlerUnmeteredError(t *testing.T) {
	upstream := &httpWSSessionHandlerUpstream{responses: []string{
		`{"type":"error","error":{"code":"server_error","message":"fixture error"},"usage":{"input_tokens":0,"output_tokens":0}}`,
	}}
	post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
	status, _ := post(`{"model":"gpt-5.6","stream":true,"input":[{"role":"user","content":"hello"}]}`)
	require.Equal(t, http.StatusBadGateway, status)
	require.Empty(t, usage)
}

func TestHTTPWSSessionHandlerFailedUsage(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, tc := range []struct {
			code   string
			status int
		}{
			{"previous_response_not_found", http.StatusBadRequest},
			{"server_error", http.StatusBadGateway},
			{"server_is_overloaded", http.StatusServiceUnavailable},
		} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.code, stream), func(t *testing.T) {
				event := fmt.Sprintf(`{"type":"error","error":{"code":%q,"message":"fixture error"},"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}}`, tc.code)
				upstream := &httpWSSessionHandlerUpstream{responses: []string{event}}
				post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
				status, body := post(fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"input":[{"role":"user","content":"hello"}]}`, stream))
				require.Equal(t, tc.status, status, "%s", body)
				require.True(t, gjson.ValidBytes(body), "expected exactly one error response: %s", body)
				require.True(t, gjson.GetBytes(body, "error").Exists())
				require.Len(t, upstream.payloads(), 1)
				require.Zero(t, upstream.httpCalls.Load())
				require.Len(t, usage, 1)
				log := <-usage
				require.True(t, log.OpenAIWSMode)
				require.Equal(t, 7, log.InputTokens)
				require.Equal(t, 4, log.CacheReadTokens)
				require.Equal(t, 3, log.OutputTokens)
				require.Positive(t, log.TotalCost)
			})
		}
	}
}

func configureHTTPWSHandler(t *testing.T, cfg *config.Config, account *service.Account, upstream *httpWSSessionHandlerUpstream, mode, native string) {
	t.Helper()
	upstreamServer := httptest.NewServer(upstream)
	t.Cleanup(upstreamServer.Close)

	account.Type = service.AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "fixture-oauth-token", "chatgpt_account_id": "fixture-oauth-principal"}
	account.Extra = map[string]any{
		domain.OpenAIHTTPWSSessionModeExtraKey:      mode,
		"openai_oauth_responses_websockets_v2_mode": native,
		"custom_base_url_enabled":                   true,
		"custom_base_url":                           upstreamServer.URL + "/backend-api/codex",
	}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS = config.GatewayOpenAIWSConfig{
		Enabled: true, OAuthEnabled: true, ResponsesWebsocketsV2: true,
		ModeRouterV2Enabled: true, IngressModeDefault: domain.OpenAIWSIngressModeOff,
		MaxConnsPerAccount: 1, MaxIdlePerAccount: 1,
		DialTimeoutSeconds: 3, ReadTimeoutSeconds: 3, WriteTimeoutSeconds: 3,
	}
}

func newHTTPWSSessionHandler(t *testing.T, upstream *httpWSSessionHandlerUpstream, compatMode string, enforce bool) (func(string) (int, []byte), <-chan *service.UsageLog) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	account := service.Account{
		ID: 99031, Name: "http-ws-session-handler-oauth", Platform: service.PlatformOpenAI,
		Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	configureHTTPWSHandler(t, cfg, &account, upstream, domain.OpenAIHTTPWSSessionModeFullSession, domain.OpenAIWSIngressModeOff)
	if upstream.siwc {
		account.Credentials = map[string]any{"access_token": "fixture-oauth-token", "auth_mode": "siwc", "siwc_subject": "fixture"}
	}
	cfg.Gateway.CodexImageGenerationBridgeEnabled = upstream.imageBridge
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = upstream.imageBridge
	if enforce {
		cfg.Gateway.CodexSimulation = config.GatewayCodexSimulationConfig{
			IdentitySecret:   "http-ws-handler-continuation-secret-32",
			ContinuationMode: "enforce",
			StateTTLSeconds:  7 * 24 * 60 * 60,
		}
	}
	settings := appsettings.NewSettingService(testutil.NewSettingRepositoryStub(), cfg)
	_, err := settings.SetHTTPToolCompatSettings(t.Context(), appsettings.HTTPToolCompatSettings{
		Mode: compatMode, Scope: "all", APIKeyIDs: []int64{},
	})
	require.NoError(t, err)
	repo := &openAIWSFailoverHandlerAccountRepoStub{accounts: []service.Account{account}}
	if upstream.backup != nil {
		backup := account
		backup.ID++
		backup.Priority++
		configureHTTPWSHandler(t, cfg, &backup, upstream.backup, domain.OpenAIHTTPWSSessionModeFullSession, domain.OpenAIWSIngressModeOff)
		backup.Credentials["chatgpt_account_id"] = "fixture-backup"
		repo.accounts = append(repo.accounts, backup)
	}
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 3)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, settings, nil)
	t.Cleanup(gateway.CloseOpenAIWSPool)
	concurrency := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	handler := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(concurrency), billing,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, nil, cfg)
	groupID := int64(99032)
	key := &service.APIKey{ID: 99033, GroupID: &groupID,
		User:  &service.User{ID: 99034, Status: service.StatusActive},
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: upstream.imageBridge},
	}
	router := gin.New()
	router.POST("/v1/responses", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})
		handler.Responses(c)
	})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: 6 * time.Second}
	post := func(request string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, server.URL+"/v1/responses", strings.NewReader(request))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if !upstream.siwc {
			req.Header.Set("session_id", "handler-full-ws-session")
		}
		if upstream.imageBridge {
			req.Header.Set("User-Agent", "codex_cli_rs/0.100.0")
			req.Header.Set("originator", "codex_cli_rs")
		} else {
			req.Header.Set("User-Agent", "http-ws-handler-fixture/1.0")
		}
		response, err := client.Do(req)
		require.NoError(t, err)
		wire, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		require.NoError(t, readErr)
		return response.StatusCode, wire
	}
	return post, usage.created
}
