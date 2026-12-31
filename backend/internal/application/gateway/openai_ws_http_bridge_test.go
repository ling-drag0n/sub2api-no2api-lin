package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appbilling "github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"

	openaiws "github.com/DR-lin-eng/sub2api-no2api/internal/application/openaiws"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/xai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIWSHTTPBridgeDecisionKeepsSmallFramesOnWS(t *testing.T) {
	svc := &OpenAIGatewayService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				OpenAIWS: config.GatewayOpenAIWSConfig{
					HTTPBridgeEnabled:        true,
					HTTPBridgeThresholdBytes: 100,
				},
			},
		},
	}

	payloadWithSize := func(size int) []byte {
		return []byte(`{"input":"` + strings.Repeat("x", size-len(`{"input":""}`)) + `"}`)
	}
	require.False(t, svc.shouldBridgeOpenAIWSHTTP(nil, payloadWithSize(99), ""))
	require.True(t, svc.shouldBridgeOpenAIWSHTTP(nil, payloadWithSize(100), ""))
	require.False(t, svc.shouldBridgeOpenAIWSHTTP(nil, payloadWithSize(1000), "resp_existing"))

	svc.cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = false
	require.False(t, svc.shouldBridgeOpenAIWSHTTP(nil, payloadWithSize(1000), ""))
	require.True(t, svc.shouldBridgeOpenAIWSHTTP(&domain.Account{Platform: domain.PlatformGrok}, []byte(`{}`), "resp_existing"))
}

func TestOpenAIWSPassthroughFirstMessageBridgeDecision(t *testing.T) {
	const threshold = 100
	svc := &OpenAIGatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		OpenAIWS: config.GatewayOpenAIWSConfig{
			HTTPBridgeEnabled:        true,
			HTTPBridgeThresholdBytes: threshold,
		},
	}}}
	exactThresholdPayload := `{"type":"response.create","input":"` +
		strings.Repeat("x", threshold-len(`{"type":"response.create","input":""}`)) + `"}`

	tests := []struct {
		name    string
		payload string
		want    bool
	}{
		{name: "oversized without previous response id bridges", payload: `{"type":"response.create","input":"` + strings.Repeat("x", 100) + `"}`, want: true},
		{name: "omitted type bridges as response create", payload: `{"input":"` + strings.Repeat("x", 100) + `"}`, want: true},
		{name: "blank type bridges as response create", payload: `{"type":"   ","padding":"` + strings.Repeat("x", 100) + `"}`, want: true},
		{name: "exact threshold bridges", payload: exactThresholdPayload, want: true},
		{name: "small stays passthrough", payload: `{"type":"response.create","input":"x"}`},
		{name: "previous response id stays passthrough", payload: `{"type":"response.create","previous_response_id":"resp_previous","input":"` + strings.Repeat("x", 100) + `"}`},
		{name: "duplicate type stays passthrough", payload: `{"type":"response.create","type":"response.create","input":"` + strings.Repeat("x", 100) + `"}`},
		{name: "null type bridges as response create", payload: `{"type":null,"padding":"` + strings.Repeat("x", 100) + `"}`, want: true},
		{name: "non-string type stays passthrough", payload: `{"type":123,"padding":"` + strings.Repeat("x", 100) + `"}`},
		{name: "other event stays passthrough", payload: `{"type":"session.update","padding":"` + strings.Repeat("x", 100) + `"}`},
		{name: "malformed JSON stays passthrough", payload: `{"type":"response.create","padding":"` + strings.Repeat("x", 100)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, svc.shouldBridgeOpenAIWSPassthroughFirstMessage(nil, []byte(tt.payload)))
		})
	}
}

func TestProxyOpenAIWSHTTPBridgeTurnTransportErrorFailoverSafety(t *testing.T) {

	tests := []struct {
		name         string
		turn         int
		wantFailover bool
		wantWrites   int
	}{
		{name: "first_turn_fails_over_before_downstream_event", turn: 1, wantFailover: true},
		{name: "later_turn_does_not_replay_completed_turns", turn: 2, wantWrites: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &testutil.HttpUpstreamRecorder{Err: io.EOF}
			svc := &OpenAIGatewayService{
				cfg:          &config.Config{},
				httpUpstream: upstream,
			}
			account := &domain.Account{
				ID:          8,
				Name:        "api-key",
				Platform:    domain.PlatformOpenAI,
				Type:        domain.AccountTypeAPIKey,
				Concurrency: 1,
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			var writes [][]byte

			result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, account, "sk-test", payload, len(payload),
				"gpt-5", "", "", "", "", tt.turn,
				func(message []byte) error {
					writes = append(writes, append([]byte(nil), message...))
					return nil
				},
			)

			require.Nil(t, result)
			var failoverErr *domain.UpstreamFailoverError
			if tt.wantFailover {
				require.ErrorAs(t, err, &failoverErr)
				require.Equal(t, http.StatusBadGateway, failoverErr.StatusCode)
				require.JSONEq(t, string(openAITransportFailoverBody), string(failoverErr.ResponseBody))
			} else {
				require.Error(t, err)
				require.False(t, errors.As(err, &failoverErr))
			}
			require.Len(t, writes, tt.wantWrites)
			if tt.wantWrites > 0 {
				require.Equal(t, "error", gjson.GetBytes(writes[0], "type").String())
				require.Equal(t, int64(http.StatusBadGateway), gjson.GetBytes(writes[0], "status").Int())
			}
		})
	}
}

func TestProxyOpenAIWSHTTPBridgeTurnHTTPStatusFailoverSafety(t *testing.T) {

	tests := []struct {
		name         string
		turn         int
		status       int
		wantFailover bool
		wantWrites   int
	}{
		{name: "first_turn_401", turn: 1, status: http.StatusUnauthorized, wantFailover: true},
		{name: "first_turn_429", turn: 1, status: http.StatusTooManyRequests, wantFailover: true},
		{name: "first_turn_500", turn: 1, status: http.StatusInternalServerError, wantFailover: true},
		{name: "later_turn_500_does_not_replay", turn: 2, status: http.StatusInternalServerError, wantWrites: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
				StatusCode: tt.status,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"server_error","message":"temporary upstream failure"}}`)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &domain.Account{ID: 9, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			var writes [][]byte

			result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, account, "sk-test", payload, len(payload),
				"gpt-5", "", "", "", "", tt.turn,
				func(message []byte) error {
					writes = append(writes, append([]byte(nil), message...))
					return nil
				},
			)

			require.Nil(t, result)
			var failoverErr *domain.UpstreamFailoverError
			if tt.wantFailover {
				require.ErrorAs(t, err, &failoverErr)
				require.Equal(t, tt.status, failoverErr.StatusCode)
			} else {
				require.Error(t, err)
				require.False(t, errors.As(err, &failoverErr))
			}
			require.Len(t, writes, tt.wantWrites)
		})
	}
}

func TestProxyOpenAIWSHTTPBridgeTurnSSEErrorFailoverSafety(t *testing.T) {

	for _, turn := range []int{1, 2} {
		t.Run(fmt.Sprintf("turn_%d", turn), func(t *testing.T) {
			upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body: io.NopCloser(strings.NewReader(
					"data: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"code\":\"rate_limit_exceeded\",\"message\":\"limited\"}}\n\n",
				)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &domain.Account{ID: 10, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			var writes [][]byte

			result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, account, "sk-test", payload, len(payload),
				"gpt-5", "", "", "", "", turn,
				func(message []byte) error {
					writes = append(writes, append([]byte(nil), message...))
					return nil
				},
			)

			var failoverErr *domain.UpstreamFailoverError
			require.Nil(t, result)
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
			require.Empty(t, writes)
		})
	}
}

func runOpenAIWSHTTPBridgeSSE(t *testing.T, turn int, payload, stream string) (*OpenAIGatewayService, *domain.OpenAIForwardResult, [][]byte, error) {
	t.Helper()
	var writes [][]byte
	svc, result, err := runBridgeWithWriter(t, domain.AccountTypeOAuth, turn, payload, stream, func(message []byte) error {
		writes = append(writes, append([]byte(nil), message...))
		return nil
	})
	return svc, result, writes, err
}

func runBridgeWithWriter(t *testing.T, accountType string, turn int, payload, stream string, write func([]byte) error) (*OpenAIGatewayService, *domain.OpenAIForwardResult, error) {
	t.Helper()
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &domain.Account{ID: 2, Platform: domain.PlatformOpenAI, Type: accountType, Concurrency: 1}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	c.Set("api_key", &domain.APIKey{ID: 1})
	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(t.Context(), c, account, "sk-test", []byte(payload), len(payload),
		"gpt-5", "", "", "", "", turn, write)
	return svc, result, err
}

func TestOpenAIWSHTTPBridgeDeliveredOAuthHistory(t *testing.T) {
	const payload = `{"type":"response.create","model":"gpt-5","input":"hi"}`
	const prefix = `data: {"type":"response.in_progress","id":"evt_1"}` + "\n\n" +
		`data: {"type":"response.created","response":{"id":"resp_1"}}` + "\n\n" +
		`data: {"type":"response.output_item.done","output_index":2,"item":{"type":"message","id":"m2","text":"draft"}}` + "\n\n" +
		`data: {"type":"response.output_item.done","output_index":0,"item":{"type":"reasoning","id":"r1"}}` + "\n\n"
	for _, tc := range []struct {
		name, response string
		want           []string
	}{
		{"snapshot replaces drafts", `{"id":"resp_1","output":[{"type":"message","id":"m2","text":"final"},{"type":"message","id":"m2"},{"type":"message","status":"incomplete"}]}`, []string{"m2"}},
		{"empty snapshot uses indexed items", `{"id":"resp_1","output":[]}`, []string{"r1", "m2"}},
		{"different response", `{"id":"resp_other"}`, nil},
		{"incomplete", `{"id":"resp_1","incomplete_details":{"reason":"max_output_tokens"}}`, nil},
		{"failed", `{"id":"resp_1","status":"failed"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := prefix + `data: {"type":"response.completed","response":` + tc.response + "}\n\n"
			_, result, _, err := runOpenAIWSHTTPBridgeSSE(t, 1, payload, stream)
			require.NoError(t, err)
			require.Equal(t, tc.want != nil, result.WsReplayInputExists)
			require.Equal(t, tc.want != nil, result.ResponseID != "")
			require.Len(t, result.WsReplayInput, len(tc.want))
			require.Equal(t, result.WsReplayInput, result.WsAccountFailoverReplayInput)
			for i, id := range tc.want {
				require.Equal(t, id, gjson.GetBytes(result.WsReplayInput[i], "id").Str)
			}
			if len(tc.want) == 1 {
				require.Equal(t, "final", gjson.GetBytes(result.WsReplayInput[0], "text").Str)
			}
		})
	}
}

func TestOpenAIWSHTTPBridgeLargeOutputStaysOnProducer(t *testing.T) {
	const payload = `{"type":"response.create","model":"gpt-5","store":false,"input":"hi"}`
	text := strings.Repeat("x", openaiws.OpenAIWSAccountFailoverReplayMaxBytes)
	stream := `data: {"type":"response.completed","response":{"id":"resp_1","output":[{"id":"m","type":"message","text":"` + text + `"}]}}` + "\n\n"
	_, result, err := runBridgeWithWriter(t, domain.AccountTypeAPIKey, 1, payload, stream, func([]byte) error { return nil })
	require.NoError(t, err)
	require.Equal(t, "resp_1", result.ResponseID)
	require.Len(t, result.WsReplayInput, 1)
	require.Equal(t, text, gjson.GetBytes(result.WsReplayInput[0], "text").Str)
	require.Empty(t, result.WsAccountFailoverReplayInput)
}

func TestOpenAIWSHTTPBridgeUndeliveredTurnKeepsUsageOnly(t *testing.T) {
	const payload = `{"type":"response.create","model":"gpt-5","input":"hi"}`
	const completed = `data: {"type":"response.completed","response":{"id":"resp_1","usage":{"output_tokens":5},"output":[{"type":"message","id":"m"}]}}` + "\n\n"
	for _, tc := range []struct {
		name, stream string
		writeErr     error
	}{
		{"disconnect", completed, io.EOF},
		{"top-level failure", strings.Replace(completed, `"response":`, `"error":{"message":"failed"},"response":`, 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, result, err := runBridgeWithWriter(t, domain.AccountTypeOAuth, 1, payload, tc.stream, func([]byte) error { return tc.writeErr })
			require.NoError(t, err)
			require.Equal(t, 5, result.Usage.OutputTokens)
			require.Empty(t, result.ResponseID)
			require.Empty(t, result.WsReplayInput)
			require.Empty(t, result.WsAccountFailoverReplayInput)
		})
	}
}

func TestProxyOpenAIWSHTTPBridgeTurnAuthoritativeTerminal(t *testing.T) {
	const payload = `{"type":"response.create","model":"gpt-5","input":"hi"}`
	const created = `data: {"type":"response.created","response":{"id":"resp_1","created_at":123}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","delta":"partial"}` + "\n\n"
	const bare = `data: {"type":"error","sequence_number":7,"error":{"code":"transient","message":"retrying"}}` + "\n\n"
	const completed = `data: {"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[],"usage":{"input_tokens":8,"output_tokens":4}}}` + "\n\n"
	const failed = `data: {"type":"response.failed","response":{"id":"resp_1","status":"failed","usage":{"input_tokens":9,"output_tokens":2},"error":{"code":"server_error","message":"failed"}}}` + "\n\n"
	const incomplete = `data: {"type":"response.incomplete","response":{"id":"resp_1","usage":{"input_tokens":6,"output_tokens":3}}}` + "\n\n"
	const metered = `data: {"type":"response.in_progress","response":{"id":"resp_1","created_at":123,"usage":{"input_tokens":5,"output_tokens":1}}}` + "\n\n"
	const capacity = `data: {"error":{"message":"Our servers are currently overloaded. Please try again later."},"usage":{"input_tokens":4,"output_tokens":2}}` + "\n\n"
	for _, tc := range []struct {
		name, stream, first, terminal string
		turn, input, output           int
		failureCode                   string
	}{
		{"event_name", created + "event: response.completed\n" + strings.Replace(completed, `"type":"response.completed",`, "", 1), "response.created", "response.completed", 2, 8, 4, ""},
		{"json_type_wins", created + "event: error\n" + completed, "response.created", "response.completed", 2, 8, 4, ""},
		{"event_name_resets", "event: error\n\ndata: {}\n\n" + completed, "", "response.completed", 2, 8, 4, ""},
		{"recovered", created + bare + delta + completed, "response.created", "response.completed", 2, 8, 4, ""},
		{"recovered_done", created + bare + strings.Replace(completed, "response.completed", "response.done", 1), "response.created", "response.done", 1, 8, 4, ""},
		{"failed_after_output", delta + bare + failed, "response.output_text.delta", "response.failed", 2, 9, 2, ""},
		{"metered_failure_no_replay", created + failed, "response.created", "response.failed", 1, 9, 2, ""},
		{"metered_capacity_no_replay", created + capacity, "response.created", "response.failed", 1, 4, 2, ""},
		{"metered_progress_no_replay", metered + strings.Replace(failed, `"input_tokens":9,"output_tokens":2`, `"input_tokens":0,"output_tokens":0`, 1), "response.in_progress", "response.failed", 1, 5, 1, ""},
		{"metered_progress_eof", metered, "response.in_progress", "response.failed", 1, 5, 1, "upstream_stream_incomplete"},
		{"terminal_replaces_progress", metered + completed, "response.in_progress", "response.completed", 2, 8, 4, ""},
		{"bare_error_incomplete", created + bare + incomplete, "response.created", "response.failed", 2, 6, 3, "transient"},
		{"bare_error_cancelled", created + bare + strings.Replace(incomplete, "response.incomplete", "response.cancelled", 1), "response.created", "response.failed", 2, 6, 3, "transient"},
		{"bare_error_eof", created + bare, "response.created", "response.failed", 2, 0, 0, "transient"},
		{"truncated_after_output", delta + "data: [DONE]\n\n", "response.output_text.delta", "response.failed", 1, 0, 0, "upstream_stream_incomplete"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, result, writes, err := runOpenAIWSHTTPBridgeSSE(t, tc.turn, payload, tc.stream)
			if tc.failureCode == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			require.NotNil(t, result)
			require.Equal(t, tc.terminal, result.UpstreamTerminalEvent)
			require.Equal(t, tc.input, result.Usage.InputTokens)
			require.Equal(t, tc.output, result.Usage.OutputTokens)
			require.Len(t, writes, 2)
			require.Equal(t, tc.first, gjson.GetBytes(writes[0], "type").String())
			terminal := gjson.ParseBytes(writes[1])
			require.Equal(t, tc.terminal, terminal.Get("type").String())
			if tc.terminal == "response.failed" {
				require.Empty(t, result.ResponseID)
			}
			if tc.failureCode != "" {
				require.Equal(t, tc.failureCode, terminal.Get("response.error.code").String())
				require.Equal(t, "failed", terminal.Get("response.status").String())
				require.Equal(t, "gpt-5", terminal.Get("response.model").String())
				require.True(t, terminal.Get("sequence_number").Exists())
				require.Positive(t, terminal.Get("response.created_at").Int())
			}
			if tc.failureCode == "transient" {
				require.EqualError(t, err, "retrying")
				require.Equal(t, int64(7), terminal.Get("sequence_number").Int())
				require.Equal(t, int64(123), terminal.Get("response.created_at").Int())
				require.Equal(t, "resp_1", terminal.Get("response.id").String())
			}
		})
	}
}

func TestProxyOpenAIWSHTTPBridgeTurnRequiresTerminalEvent(t *testing.T) {

	tests := []struct {
		name         string
		body         string
		wantFailover bool
		wantWrites   int
	}{
		{name: "done_without_events_fails_over", body: "data: [DONE]\n\n", wantFailover: true},
		{
			name: "created_then_done_is_truncated_not_success",
			body: "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_truncated\"}}\n\n" +
				"data: [DONE]\n\n",
			wantFailover: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(tt.body)),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &domain.Account{ID: 11, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Concurrency: 1}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			var writes [][]byte

			result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
				context.Background(), c, account, "sk-test", payload, len(payload),
				"gpt-5", "", "", "", "", 1,
				func(message []byte) error {
					writes = append(writes, append([]byte(nil), message...))
					return nil
				},
			)

			var failoverErr *domain.UpstreamFailoverError
			if tt.wantFailover {
				require.Nil(t, result)
				require.ErrorAs(t, err, &failoverErr)
			} else {
				require.NotNil(t, result)
				require.Error(t, err)
				require.False(t, errors.As(err, &failoverErr))
			}
			require.Len(t, writes, tt.wantWrites)
		})
	}
}

func TestOpenAIWSHTTPBridgeRelaysSSEFramesAsWebSocketMessages(t *testing.T) {

	sseBody := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_bridge","model":"gpt-5"}}`,
		"",
		`data: {"type":"response.output_text.delta","response":{"id":"resp_bridge"},"delta":"ok"}`,
		"",
		`data: {"type":"responsesapi.websocket_timing","timing_metrics":{"response_id":"resp_bridge","engine_service_ttft_total_ms":690.87897,"total_turn_time_s":1.047620254}}`,
		"",
		`data: {"type":"response.completed","response":{"id":"resp_bridge","model":"gpt-5","usage":{"input_tokens":3,"output_tokens":2}}}`,
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": []string{"text/event-stream"},
			"x-request-id": []string{"rid_bridge"},
		},
		Body: io.NopCloser(strings.NewReader(sseBody)),
	}}
	svc := &OpenAIGatewayService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				MaxLineSize: appbilling.DefaultMaxLineSize,
				OpenAIWS: config.GatewayOpenAIWSConfig{
					HTTPBridgeEnabled:        true,
					HTTPBridgeThresholdBytes: 1,
				},
			},
		},
		httpUpstream:  upstream,
		toolCorrector: NewCodexToolCorrector(),
	}
	account := &domain.Account{
		ID:          7,
		Name:        "api-key",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Concurrency: 1,
		Status:      domain.StatusActive,
	}
	payload := []byte(`{"type":"response.create","generate":true,"model":"gpt-5","stream":true,"client_metadata":{"ws_request_header_x_openai_internal_codex_responses_lite":"true"},"input":"hi"}`)

	type bridgeResult struct {
		result *domain.OpenAIForwardResult
		err    error
	}
	resultCh := make(chan bridgeResult, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			resultCh <- bridgeResult{err: err}
			return
		}
		defer func() { _ = conn.CloseNow() }()

		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		ginCtx.Request = req

		writeClient := func(message []byte) error {
			writeCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			return conn.Write(writeCtx, coderws.MessageText, message)
		}
		result, bridgeErr := svc.proxyOpenAIWSHTTPBridgeTurn(
			r.Context(),
			ginCtx,
			account,
			"sk-test",
			payload,
			len(payload),
			"gpt-5",
			"",
			"",
			"",
			"",
			1,
			writeClient,
		)
		resultCh <- bridgeResult{result: result, err: bridgeErr}
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	readEvent := func() []byte {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
		msgType, event, readErr := clientConn.Read(readCtx)
		cancelRead()
		require.NoError(t, readErr)
		require.Equal(t, coderws.MessageText, msgType)
		return event
	}

	created := readEvent()
	delta := readEvent()
	timing := readEvent()
	completed := readEvent()

	require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
	require.Equal(t, "response.output_text.delta", gjson.GetBytes(delta, "type").String())
	require.Equal(t, "responsesapi.websocket_timing", gjson.GetBytes(timing, "type").String())
	require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())

	select {
	case bridge := <-resultCh:
		require.NoError(t, bridge.err)
		require.NotNil(t, bridge.result)
		require.Equal(t, "resp_bridge", bridge.result.RequestID)
		require.NotNil(t, bridge.result.OpenAITiming)
		require.Equal(t, 691, *bridge.result.OpenAITiming.FirstTokenMs())
		require.Equal(t, 1048, *bridge.result.OpenAITiming.DurationMs())
		require.Equal(t, 3, bridge.result.Usage.InputTokens)
		require.Equal(t, 2, bridge.result.Usage.OutputTokens)
		require.True(t, bridge.result.OpenAIWSMode)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for bridge result")
	}

	require.NotNil(t, upstream.LastReq)
	require.Equal(t, http.MethodPost, upstream.LastReq.Method)
	require.Equal(t, "true", upstream.LastReq.Header.Get(gatewayprotocol.ResponsesLiteHeader))
	require.False(t, gjson.GetBytes(upstream.LastBody, "type").Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, "generate").Exists())
	require.True(t, gjson.GetBytes(upstream.LastBody, "stream").Bool())
}

func TestProxyOpenAIWSHTTPBridgeTurnForGrokDefaultsEmptyModelTo45(t *testing.T) {

	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_grok_default","model":"grok-4.5"}}`,
			"",
			"event: response.completed",
			`data: {"response":{"id":"resp_grok_default","model":"grok-4.5","usage":{"input_tokens":1,"output_tokens":1}}}`,
			"",
		}, "\n"))),
	}}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: appbilling.DefaultMaxLineSize}},
		httpUpstream: upstream,
	}
	account := &domain.Account{
		ID:          72,
		Platform:    domain.PlatformGrok,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{"base_url": xai.DefaultCLIBaseURL},
	}
	payload := []byte(`{"type":"response.create","generate":true,"stream":true,"input":"hi"}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	var events [][]byte

	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
		context.Background(), c, account, "access-token", payload, len(payload),
		"", "", "", "", "", 1,
		func(message []byte) error {
			events = append(events, append([]byte(nil), message...))
			return nil
		},
	)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, domain.GrokDefaultResponsesModel, gjson.GetBytes(upstream.LastBody, "model").String())
	require.Len(t, events, 2)
	require.Equal(t, "response.completed", gjson.GetBytes(events[1], "type").String())
	require.Equal(t, 1, result.Usage.InputTokens)
}

func TestProxyOpenAIWSHTTPBridgeTurnPromotesCodexAdditionalToolsForMixedCache(t *testing.T) {

	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"resp_grok_codex_lite","model":"grok-4.5"}}`,
			"",
			`data: {"type":"response.completed","response":{"id":"resp_grok_codex_lite","model":"grok-4.5","usage":{"input_tokens":4,"output_tokens":1}}}`,
			"",
		}, "\n"))),
	}}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{Gateway: config.GatewayConfig{MaxLineSize: appbilling.DefaultMaxLineSize}},
		httpUpstream: upstream,
	}
	account := &domain.Account{
		ID:          73,
		Platform:    domain.PlatformGrok,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{
			"base_url":          xai.DefaultCLIBaseURL,
			"subscription_tier": "free",
		},
	}
	payload := []byte(`{
		"type":"response.create","generate":true,"model":"grok","stream":true,
		"input":[
			{"type":"additional_tools","role":"developer","tools":[
				{"type":"function","name":"lookup","parameters":{"type":"object"}},
				{"type":"function","name":"web_search","parameters":{"type":"object"}},
				{"type":"custom","name":"apply_patch"},
				{"type":"namespace","name":"collaboration"}
			]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}
		]
	}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	c.Request.Header.Set(gatewayprotocol.GrokClientToolCacheOptInHeader, "prefer-cache")
	var events [][]byte

	result, err := svc.proxyOpenAIWSHTTPBridgeTurn(
		context.Background(), c, account, "access-token", payload, len(payload),
		"grok", "", "", "", "isolated-ws-cache-id", 1,
		func(message []byte) error {
			events = append(events, append([]byte(nil), message...))
			return nil
		},
	)

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Len(t, events, 2)
	require.False(t, gjson.GetBytes(upstream.LastBody, `input.#(type=="additional_tools")`).Exists())
	tools := gjson.GetBytes(upstream.LastBody, "tools").Array()
	require.Len(t, tools, 3)
	require.Equal(t, "function", tools[0].Get("type").String())
	require.Equal(t, "lookup", tools[0].Get("name").String())
	require.Equal(t, "web_search", tools[1].Get("type").String())
	require.Equal(t, "x_search", tools[2].Get("type").String())
	require.False(t, gjson.GetBytes(upstream.LastBody, "tool_choice").Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, `tools.#(type=="custom")`).Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, `tools.#(type=="namespace")`).Exists())
	require.Equal(t, "isolated-ws-cache-id", gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String())
	require.Equal(t, "isolated-ws-cache-id", upstream.LastReq.Header.Get(gatewayprotocol.GrokConversationIDHeader))
	require.Empty(t, upstream.LastReq.Header.Get(gatewayprotocol.GrokClientToolCacheOptInHeader))
}

func TestProxyResponsesWebSocketFromClientForGrokUsesXAIHTTPBridgeAndPreservesMappedModels(t *testing.T) {

	bridgeResponse := func(responseID, requestID string, cachedTokens int) *http.Response {
		sseBody := strings.Join([]string{
			`data: {"type":"response.created","response":{"id":"` + responseID + `","model":"grok-4.3"}}`,
			"",
			`data: {"type":"response.output_text.delta","response":{"id":"` + responseID + `"},"delta":"ok"}`,
			"",
			`data: {"type":"response.completed","response":{"id":"` + responseID + `","model":"grok-4.3","usage":{"input_tokens":4,"output_tokens":2,"input_tokens_details":{"cached_tokens":` + fmt.Sprintf("%d", cachedTokens) + `}}}}`,
			"",
		}, "\n")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type":   []string{"text/event-stream"},
				"Xai-Request-Id": []string{requestID},
			},
			Body: io.NopCloser(strings.NewReader(sseBody)),
		}
	}
	upstream := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		bridgeResponse("resp_grok_ws_1", "xai-ws-req-1", 0),
		bridgeResponse("resp_grok_ws_2", "xai-ws-req-2", 3),
		bridgeResponse("resp_grok_ws_3", "xai-ws-req-3", 0),
	}}
	svc := &OpenAIGatewayService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				MaxLineSize: appbilling.DefaultMaxLineSize,
			},
		},
		httpUpstream: upstream,
	}
	account := &domain.Account{
		ID:          71,
		Name:        "grok",
		Platform:    domain.PlatformGrok,
		Type:        domain.AccountTypeOAuth,
		Concurrency: 1,
		Status:      domain.StatusActive,
		Credentials: map[string]any{
			"base_url": xai.DefaultCLIBaseURL,
		},
	}

	errCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			errCh <- err
			return
		}
		if msgType != coderws.MessageText {
			errCh <- errors.New("first message was not text")
			return
		}

		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		ginCtx.Request = req
		ginCtx.Set("api_key", &domain.APIKey{ID: 7101})

		errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "access-token", firstMessage, &openaiws.OpenAIWSIngressHooks{
			MapRequestModel: func(_ int, originalModel string) (string, error) {
				if originalModel == "channel-alias" {
					return "grok-4.3", nil
				}
				return originalModel, nil
			},
		})
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","generate":true,"model":"grok","stream":true,"input":"hi","prompt_cache_retention":"24h"}`))
	cancelWrite()
	require.NoError(t, err)

	readEvent := func() []byte {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
		msgType, event, readErr := clientConn.Read(readCtx)
		cancelRead()
		require.NoError(t, readErr)
		require.Equal(t, coderws.MessageText, msgType)
		return event
	}

	created := readEvent()
	delta := readEvent()
	completed := readEvent()
	require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
	require.Equal(t, "response.output_text.delta", gjson.GetBytes(delta, "type").String())
	require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())
	require.Equal(t, "resp_grok_ws_1", gjson.GetBytes(completed, "response.id").String())

	writeCtx, cancelWrite = context.WithTimeout(context.Background(), 3*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","generate":true,"model":"channel-alias","stream":true,"previous_response_id":"resp_grok_ws_1","input":"second turn"}`))
	cancelWrite()
	require.NoError(t, err)

	created = readEvent()
	delta = readEvent()
	completed = readEvent()
	require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
	require.Equal(t, "response.output_text.delta", gjson.GetBytes(delta, "type").String())
	require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())
	require.Equal(t, "resp_grok_ws_2", gjson.GetBytes(completed, "response.id").String())
	require.Equal(t, "channel-alias", gjson.GetBytes(completed, "response.model").String())

	writeCtx, cancelWrite = context.WithTimeout(context.Background(), 3*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","generate":true,"model":"grok-4.3","stream":true,"previous_response_id":"resp_grok_ws_2","input":"third turn with a different model"}`))
	cancelWrite()
	require.NoError(t, err)

	created = readEvent()
	delta = readEvent()
	completed = readEvent()
	require.Equal(t, "response.created", gjson.GetBytes(created, "type").String())
	require.Equal(t, "response.output_text.delta", gjson.GetBytes(delta, "type").String())
	require.Equal(t, "response.completed", gjson.GetBytes(completed, "type").String())
	require.Equal(t, "resp_grok_ws_3", gjson.GetBytes(completed, "response.id").String())

	_ = clientConn.Close(coderws.StatusNormalClosure, "done")
	select {
	case proxyErr := <-errCh:
		require.NoError(t, proxyErr)
	case <-time.After(3 * time.Second):
		require.Fail(t, "proxy did not finish after client close")
	}

	require.Len(t, upstream.Requests, 3)
	require.Len(t, upstream.Bodies, 3)
	require.Equal(t, xai.DefaultCLIBaseURL+"/responses", upstream.LastReq.URL.String())
	require.Equal(t, "Bearer access-token", upstream.LastReq.Header.Get("Authorization"))
	require.Equal(t, GrokUpstreamUserAgent, upstream.LastReq.Header.Get("User-Agent"))
	require.Equal(t, domain.GrokCLIVersion, upstream.LastReq.Header.Get("X-Grok-Client-Version"))
	require.Equal(t, "grok-4.5", gjson.GetBytes(upstream.Bodies[0], "model").String())
	require.Equal(t, "grok-4.3", gjson.GetBytes(upstream.Bodies[1], "model").String())
	require.Equal(t, "grok-4.3", gjson.GetBytes(upstream.Bodies[2], "model").String())
	require.NotEmpty(t, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String())
	require.Equal(t, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").String(), upstream.LastReq.Header.Get(gatewayprotocol.GrokConversationIDHeader))
	require.Equal(t, "web_search", gjson.GetBytes(upstream.LastBody, "tools.0.type").String())
	require.Equal(t, "x_search", gjson.GetBytes(upstream.LastBody, "tools.1.type").String())
	require.Equal(t, "none", gjson.GetBytes(upstream.LastBody, "tool_choice").String())
	firstIdentity := gjson.GetBytes(upstream.Bodies[0], "prompt_cache_key").String()
	secondIdentity := gjson.GetBytes(upstream.Bodies[1], "prompt_cache_key").String()
	thirdIdentity := gjson.GetBytes(upstream.Bodies[2], "prompt_cache_key").String()
	require.NotEmpty(t, firstIdentity)
	require.NotEmpty(t, secondIdentity)
	require.NotEqual(t, firstIdentity, secondIdentity)
	require.NotEmpty(t, thirdIdentity)
	require.Equal(t, secondIdentity, thirdIdentity)
	require.Equal(t, firstIdentity, upstream.Requests[0].Header.Get(gatewayprotocol.GrokConversationIDHeader))
	require.Equal(t, secondIdentity, upstream.Requests[1].Header.Get(gatewayprotocol.GrokConversationIDHeader))
	require.Equal(t, thirdIdentity, upstream.Requests[2].Header.Get(gatewayprotocol.GrokConversationIDHeader))
	require.False(t, gjson.GetBytes(upstream.LastBody, "type").Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, "generate").Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, "prompt_cache_retention").Exists())
}

func TestOpenAIWSHTTPBridgeAcceptsFirstFrameAboveLegacy16MiB(t *testing.T) {

	sseBody := strings.Join([]string{
		`data: {"type":"response.created","response":{"id":"resp_large_bridge","model":"gpt-5"}}`,
		"",
		`data: {"type":"response.completed","response":{"id":"resp_large_bridge","model":"gpt-5","usage":{"input_tokens":9,"output_tokens":1}}}`,
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type": []string{"text/event-stream"},
			"x-request-id": []string{"rid_large_bridge"},
		},
		Body: io.NopCloser(strings.NewReader(sseBody)),
	}}
	cfg := &config.Config{
		Gateway: config.GatewayConfig{
			MaxLineSize: appbilling.DefaultMaxLineSize,
			OpenAIWS: config.GatewayOpenAIWSConfig{
				Enabled:                  true,
				APIKeyEnabled:            true,
				ResponsesWebsocketsV2:    true,
				ClientReadLimitBytes:     64 * 1024 * 1024,
				HTTPBridgeEnabled:        true,
				HTTPBridgeThresholdBytes: 15 * 1024 * 1024,
			},
		},
	}
	svc := &OpenAIGatewayService{
		cfg:           cfg,
		httpUpstream:  upstream,
		toolCorrector: NewCodexToolCorrector(),
	}
	account := &domain.Account{
		ID:          9,
		Name:        "api-key",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-upstream"},
		Extra: map[string]any{
			"openai_apikey_responses_websockets_v2_enabled": true,
		},
		Concurrency: 1,
		Status:      domain.StatusActive,
	}

	payload := []byte(`{"type":"response.create","generate":true,"model":"gpt-5","stream":true,"input":"` + strings.Repeat("x", 17*1024*1024) + `"}`)
	require.Greater(t, len(payload), 16*1024*1024)
	require.Less(t, int64(len(payload)), openaiws.ResolveOpenAIWSClientReadLimitBytes(cfg))

	errCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(openaiws.ResolveOpenAIWSClientReadLimitBytes(cfg))

		readCtx, cancelRead := context.WithTimeout(r.Context(), 10*time.Second)
		msgType, firstMessage, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			errCh <- err
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			errCh <- openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "unexpected client websocket message type", nil)
			return
		}

		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "codex_cli_rs/0.135.0")
		ginCtx.Request = req

		proxyCtx, cancelProxy := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancelProxy()
		errCh <- svc.ProxyResponsesWebSocketFromClient(proxyCtx, ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 20*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, payload)
	cancelWrite()
	require.NoError(t, err)

	var eventTypes []string
	for {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 10*time.Second)
		msgType, event, readErr := clientConn.Read(readCtx)
		cancelRead()
		require.NoError(t, readErr)
		require.Equal(t, coderws.MessageText, msgType)

		eventType := gjson.GetBytes(event, "type").String()
		eventTypes = append(eventTypes, eventType)
		if eventType == "response.completed" {
			break
		}
	}
	require.Contains(t, eventTypes, "response.created")
	require.Contains(t, eventTypes, "response.completed")

	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
	select {
	case proxyErr := <-errCh:
		require.NoError(t, proxyErr)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for websocket bridge proxy to finish")
	}

	require.NotNil(t, upstream.LastReq)
	require.Equal(t, http.MethodPost, upstream.LastReq.Method)
	require.Greater(t, len(upstream.LastBody), 16*1024*1024)
	require.False(t, gjson.GetBytes(upstream.LastBody, "type").Exists())
	require.False(t, gjson.GetBytes(upstream.LastBody, "generate").Exists())
	require.True(t, gjson.GetBytes(upstream.LastBody, "stream").Bool())
	require.Equal(t, "gpt-5", gjson.GetBytes(upstream.LastBody, "model").String())
}

func TestOpenAIWSHTTPBridgeKeepsContinuationFramesOnHTTPWithoutPreviousResponseID(t *testing.T) {

	firstSSEBody := strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_bridge_first","model":"gpt-5.1","output":[{"type":"reasoning","id":"rs_1","summary":[],"content":[{"type":"reasoning_text","text":"response only"}]},{"type":"function_call","id":"fc_bridge_1","call_id":"call_bridge_1","name":"shell","arguments":"{}"}],"usage":{"input_tokens":9,"output_tokens":1}}}`,
		"",
	}, "\n")
	secondSSEBody := strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_bridge_second","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`,
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Responses: []*http.Response{
		{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"text/event-stream"},
			},
			Body: io.NopCloser(strings.NewReader(firstSSEBody)),
		},
		{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": []string{"text/event-stream"},
			},
			Body: io.NopCloser(strings.NewReader(secondSSEBody)),
		},
	}}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.OAuthEnabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
	cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	captureConn := &openAIWSCaptureConn{}
	captureDialer := &openAIWSCaptureDialer{conn: captureConn}
	pool := openaiws.NewOpenAIWSConnPool(cfg)
	pool.SetClientDialerForTest(captureDialer)

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     upstream,
		cache:            &stubGatewayCache{},
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
		openaiWSPool:     pool,
	}
	account := &domain.Account{
		ID:          19,
		Name:        "oauth-bridge-handoff",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "oauth-token", "chatgpt_account_id": "bridge-upstream-account"},
		Extra: map[string]any{
			"responses_websockets_v2_enabled":           true,
			domain.CodexFingerprintModeExtraKey:         "session",
			"openai_oauth_responses_websockets_v2_mode": domain.OpenAIWSIngressModeHTTPBridge,
		},
		Concurrency: 1,
		Status:      domain.StatusActive,
		Schedulable: true,
	}

	errCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
		msgType, firstMessage, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			errCh <- err
			return
		}
		if msgType != coderws.MessageText && msgType != coderws.MessageBinary {
			errCh <- openaiws.NewOpenAIWSClientCloseError(coderws.StatusPolicyViolation, "unexpected client websocket message type", nil)
			return
		}

		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		req := r.Clone(r.Context())
		req.Header = req.Header.Clone()
		req.Header.Set("User-Agent", "codex_cli_rs/0.135.0")
		req.Header.Set("Session-Id", "client-bridge-session")
		req.Header.Set(openaiws.OpenAIWSTurnMetadataHeader, "{\"sandbox\":\"workspace-write\",\"turn_id\":\"client-turn\",\"turn_started_at_unix_ms\":1}")
		ginCtx.Request = req

		errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "oauth-token", firstMessage, nil)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeMessage := func(payload string) {
		writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancelWrite()
		require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(payload)))
	}
	readMessage := func() []byte {
		readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancelRead()
		msgType, event, readErr := clientConn.Read(readCtx)
		require.NoError(t, readErr)
		require.Equal(t, coderws.MessageText, msgType)
		return event
	}

	writeMessage(`{"type":"response.create","model":"gpt-5.1","stream":true,"input":"first"}`)
	firstTurnEvent := readMessage()
	require.Equal(t, "response.completed", gjson.GetBytes(firstTurnEvent, "type").String())
	require.Equal(t, "resp_bridge_first", gjson.GetBytes(firstTurnEvent, "response.id").String())
	require.Equal(t, "response only", gjson.GetBytes(firstTurnEvent, "response.output.0.content.0.text").Str)

	writeMessage(`{"type":"response.create","model":"gpt-5.1","stream":false,"previous_response_id":"resp_bridge_first","input":[{"type":"function_call_output","call_id":"call_bridge_1","output":"ok"}]}`)
	secondTurnEvent := readMessage()
	require.Equal(t, "response.completed", gjson.GetBytes(secondTurnEvent, "type").String())
	require.Equal(t, "resp_bridge_second", gjson.GetBytes(secondTurnEvent, "response.id").String())

	require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
	select {
	case proxyErr := <-errCh:
		require.NoError(t, proxyErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for websocket bridge proxy to finish")
	}

	require.Len(t, upstream.Bodies, 2, "进入 HTTP bridge 后同一客户端 WS 连接内应保持 HTTP/SSE bridge")
	require.Len(t, upstream.Requests, 2)
	require.False(t, gjson.GetBytes(upstream.Bodies[0], "previous_response_id").Exists())
	require.False(t, gjson.GetBytes(upstream.Bodies[1], "previous_response_id").Exists())
	firstTurnID := gjson.GetBytes(upstream.Bodies[0], "client_metadata.turn_id").String()
	secondTurnID := gjson.GetBytes(upstream.Bodies[1], "client_metadata.turn_id").String()
	require.NotEmpty(t, firstTurnID)
	require.NotEmpty(t, secondTurnID)
	require.NotEqual(t, firstTurnID, secondTurnID, "each bridge turn needs a unique request identity")
	for index, turnID := range []string{firstTurnID, secondTurnID} {
		require.Equal(t, turnID, upstream.Requests[index].Header.Get("X-Client-Request-ID"))
		require.Equal(t, upstream.Requests[index].Header.Get("X-Codex-Installation-ID"), gjson.GetBytes(upstream.Bodies[index], "client_metadata.x-codex-installation-id").String())
		require.Equal(t, upstream.Requests[index].Header.Get("Session-Id"), gjson.GetBytes(upstream.Bodies[index], "client_metadata.session_id").String())
		require.Equal(t, upstream.Requests[index].Header.Get("Thread-Id"), gjson.GetBytes(upstream.Bodies[index], "client_metadata.thread_id").String())
		headerMetadata := decodeFingerprintMetadata(t, upstream.Requests[index].Header.Get(openaiws.OpenAIWSTurnMetadataHeader))
		bodyMetadata := decodeFingerprintMetadata(t, gjson.GetBytes(upstream.Bodies[index], "client_metadata.x-codex-turn-metadata").String())
		require.Equal(t, headerMetadata["turn_id"], bodyMetadata["turn_id"])
		require.Equal(t, headerMetadata["turn_started_at_unix_ms"], bodyMetadata["turn_started_at_unix_ms"])
	}
	require.Equal(t, upstream.Requests[0].Header.Get("Session-Id"), upstream.Requests[1].Header.Get("Session-Id"))
	require.Equal(t, upstream.Requests[0].Header.Get("Thread-Id"), upstream.Requests[1].Header.Get("Thread-Id"))
	secondInput := gjson.GetBytes(upstream.Bodies[1], "input").Array()
	require.Len(t, secondInput, 4)
	require.JSONEq(t, `{"type":"message","role":"user","content":"first"}`, secondInput[0].Raw)
	require.JSONEq(t, gjson.GetBytes(upstream.Bodies[0], "input.0").Raw, secondInput[0].Raw)
	require.JSONEq(t, `{"type":"reasoning","id":"rs_1","summary":[]}`, secondInput[1].Raw)
	require.JSONEq(t, `{"type":"function_call","id":"fc_bridge_1","call_id":"call_bridge_1","name":"shell","arguments":"{}"}`, secondInput[2].Raw)
	require.JSONEq(t, `{"type":"function_call_output","call_id":"call_bridge_1","output":"ok"}`, secondInput[3].Raw)
	require.Equal(t, 0, captureDialer.DialCount())
	require.Empty(t, captureConn.writes)
}

func TestOpenAIWSHTTPBridge_IdleTimeoutClosesClientSession(t *testing.T) {

	sseBody := strings.Join([]string{
		`data: {"type":"response.completed","response":{"id":"resp_bridge_idle","model":"gpt-5.1","usage":{"input_tokens":1,"output_tokens":1}}}`,
		"",
	}, "\n")
	upstream := &testutil.HttpUpstreamRecorder{Resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(sseBody)),
	}}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
	cfg.Gateway.OpenAIWS.IngressInterTurnIdleTimeoutSeconds = 1
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
	cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
	cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     upstream,
		cache:            &stubGatewayCache{},
		openaiWSResolver: openaiws.NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}
	account := &domain.Account{
		ID:          20,
		Name:        "api-key-bridge-idle-timeout",
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-upstream"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
		Concurrency: 1,
		Status:      domain.StatusActive,
		Schedulable: true,
	}

	errCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()

		readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			errCh <- err
			return
		}
		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		ginCtx.Request = r.Clone(r.Context())
		errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))
	defer wsServer.Close()

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)
	defer func() { _ = clientConn.CloseNow() }()

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
	err = clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","stream":false,"input":"hello"}`))
	cancelWrite()
	require.NoError(t, err)

	readCtx, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, event, err := clientConn.Read(readCtx)
	cancelRead()
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())

	closeReadCtx, cancelCloseRead := context.WithTimeout(context.Background(), 3*time.Second)
	_, _, err = clientConn.Read(closeReadCtx)
	cancelCloseRead()
	var clientClose coderws.CloseError
	require.ErrorAs(t, err, &clientClose)
	require.Equal(t, coderws.StatusNormalClosure, clientClose.Code)
	require.Equal(t, "websocket idle timeout", clientClose.Reason)

	select {
	case proxyErr := <-errCh:
		var closeErr *openaiws.OpenAIWSClientCloseError
		require.ErrorAs(t, proxyErr, &closeErr)
		require.Equal(t, coderws.StatusNormalClosure, closeErr.StatusCode())
		require.Equal(t, "websocket idle timeout", closeErr.Reason())
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for idle HTTP bridge session to close")
	}
	require.Len(t, upstream.Bodies, 1, "an idle client must not leave a continuation request running")
}
