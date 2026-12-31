package gateway

import (
	"context"
	"errors"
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
