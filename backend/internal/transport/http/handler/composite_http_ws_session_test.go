//go:build unit

package handler

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// 混合分组使用通用 Responses 入口，委派给 OpenAI 时仍须按 HTTP 入站策略选路。
func TestCompositeHTTPWSResponses(t *testing.T) {
	const (
		success    = `{"type":"response.completed","response":{"id":"resp_a","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":3}}}`
		metered    = `"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":4},"output_tokens":3}`
		overload   = `{"type":"error","error":{"code":"server_is_overloaded","message":"busy"},` + metered + `}`
		failed     = `{"type":"response.failed","response":{"id":"resp_b","status":"failed","error":{"code":"server_is_overloaded","message":"busy"},` + metered + `}}`
		incomplete = `{"type":"response.incomplete",` + metered + `}`
		delta      = `{"type":"response.output_text.delta","delta":"hello"}`
		failure    = `{"type":"error","error":{"code":"server_error","message":"fixture error"},` + metered + `}`
	)
	for _, tc := range []struct {
		name, mode, native string
		stream             bool
		event              string
		wantWS             int
		status             int
	}{
		{"full_native_off", "full_session", "off", false, success, 1, http.StatusOK},
		{"off_native_pool", "off", "ctx_pool", false, success, 0, http.StatusOK},
		{"first_turn_native_off", "first_turn", "off", true, success, 0, http.StatusOK},
		{"first_turn_stream", "first_turn", "ctx_pool", true, success, 1, http.StatusOK},
		{"first_turn_json", "first_turn", "ctx_pool", false, success, 0, http.StatusOK},
		{"overload_json", "full_session", "ctx_pool", false, overload, 1, http.StatusServiceUnavailable},
		{"overload_stream", "full_session", "off", true, overload, 1, http.StatusServiceUnavailable},
		{"failed_response", "full_session", "off", false, failed, 1, http.StatusServiceUnavailable},
		{"overload_standalone", "first_turn", "ctx_pool", true, overload, 1, http.StatusServiceUnavailable},
		{"no_response", "full_session", "off", false, incomplete, 1, http.StatusBadGateway},
		{"after_delta", "full_session", "off", true, delta + "\n" + failure, 1, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// 第二次请求会成功，确保错误重放不会被上游缺少响应掩盖。
			upstream := &httpWSSessionHandlerUpstream{responses: []string{tc.event, success}}
			account := poolOpenAIAccount(99031, 41011, 0)
			h := newCompositePoolMessagesHarness(t, []*service.Account{account})
			configureHTTPWSHandler(t, h.handler.cfg, account, upstream, tc.mode, tc.native)
			if tc.name == "overload_standalone" {
				h.handler.openAIHandler = nil
			}
			t.Cleanup(h.handler.openAIGatewayService.CloseOpenAIWSPool)
			h.openAIUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				return openAIResponsesSSEOKResponse("gpt-5.6")
			}
			body := fmt.Sprintf(`{"model":"gpt-5.6","stream":%t,"input":[{"role":"user","content":"hello"}]}`, tc.stream)
			c, rec := h.newRequest(t, "/v1/responses", body, service.PlatformAnthropic, service.PlatformOpenAI)
			h.handler.Responses(c)

			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			require.Len(t, upstream.payloads(), tc.wantWS)
			require.Len(t, h.openAIUpstream.snapshot(), 1-tc.wantWS)
			records := h.usageRepo.snapshot()
			require.Len(t, records, 1)
			log := records[0]
			require.Equal(t, account.ID, log.AccountID)
			require.Equal(t, &h.group.ID, log.GroupID)
			require.Equal(t, tc.wantWS == 1, log.OpenAIWSMode)
			require.Equal(t, 3, log.OutputTokens)
			if tc.event == success {
				require.Equal(t, 5, log.InputTokens)
				return
			}
			require.Equal(t, 7, log.InputTokens)
			require.Equal(t, 4, log.CacheReadTokens)
			if tc.status == http.StatusOK {
				require.Equal(t, "data: "+delta+"\n\ndata: "+failure+"\n\n", rec.Body.String())
			} else {
				require.True(t, gjson.Valid(rec.Body.String()) && gjson.Get(rec.Body.String(), "error").Exists())
			}
		})
	}
}
