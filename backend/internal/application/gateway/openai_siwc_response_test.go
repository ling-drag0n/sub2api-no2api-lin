package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRestoreSIWCHTTPResponseJSONPreservesNumberAndUnknownFields(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(`{"type":"response.completed","unknown_number":9007199254740993,"response":{"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","arguments":"{\"query\":\"git\"}","unknown":{"keep":true,"number":9007199254740993}}]}}`)),
	}

	err := restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil)
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, fmt.Sprint(len(body)), resp.Header.Get("Content-Length"))
	require.Contains(t, string(body), `"type":"tool_search_call"`)
	require.Contains(t, string(body), `"unknown_number":9007199254740993`)
	require.Contains(t, string(body), `"number":9007199254740993`)
	require.Contains(t, string(body), `"execution":"client"`)
}

func TestRestoreSIWCHTTPResponseSniffsJSONWithoutOrWithWrongMIME(t *testing.T) {
	payload := `{"type":"response.completed","response":{"output":[{"type":"function_call","name":"tool_search","arguments":"{}"}]}}`
	for name, contentType := range map[string]string{"missing": "", "wrong": "application/octet-stream"} {
		t.Run(name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(payload)),
			}
			if contentType != "" {
				resp.Header.Set("Content-Type", contentType)
			}

			err := restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil)
			require.NoError(t, err)
			got, readErr := io.ReadAll(resp.Body)
			require.NoError(t, readErr)
			require.Contains(t, string(got), `"type":"tool_search_call"`)
		})
	}
}

func TestRestoreSIWCHTTPResponseSniffsSSEWithoutMIME(t *testing.T) {
	stream := "id: response-1\nretry: 1000\n" +
		"event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","item":{"type":"function_call","name":"tool_search","arguments":"{}"}}` + "\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(stream)),
	}

	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(got), `"type":"tool_search_call"`)
}

func TestRestoreSIWCHTTPResponseSniffsSSEWithJSONMIME(t *testing.T) {
	stream := "event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","item":{"type":"function_call","name":"tool_search","arguments":"{}"}}` + "\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}

	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(got), `"type":"tool_search_call"`)
}

func TestSIWCToolSearchForwardRoundTripSniffsMissingMIME(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%v/stream=%v", passthrough, stream), func(t *testing.T) {
				svc, account, upstream := siwcForwardFixture(passthrough)
				c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				upstream.Resp = &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(
						"event: response.output_item.done\n" +
							`data: {"type":"response.output_item.done","item":{"type":"function_call","name":"tool_search","arguments":"{\"query\":\"git\"}"}}` + "\n\n" +
							"event: response.completed\n" +
							`data: {"type":"response.completed","response":{"output":[{"type":"function_call","name":"tool_search","arguments":"{\"query\":\"git\"}"}]}}` + "\n\n",
					)),
				}

				body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%v,"input":"find the git tools","tools":[{"type":"tool_search","execution":"client"}]}`, stream))
				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, stream, result.Stream)
				require.Contains(t, recorder.Body.String(), `"type":"tool_search_call"`)
			})
		}
	}
}

func TestRestoreSIWCHTTPResponseRejectsUnknownSniffedBody(t *testing.T) {
	source := &siwcResponseTrackingReadCloser{Reader: strings.NewReader("<html>upstream error</html>")}
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
		Body:       source,
	}

	err := restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil)
	require.ErrorContains(t, err, "neither JSON nor SSE")
	require.NotNil(t, resp.Body)
	require.NoError(t, resp.Body.Close())
	require.True(t, source.closed)
}

func TestSIWCToolSearchForwardRejectsUnknownBodyAndClosesSource(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	source := &siwcResponseTrackingReadCloser{Reader: strings.NewReader("<html>upstream error</html>")}
	upstream.Resp = &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: source}
	_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","stream":true,"input":"find tools","tools":[{"type":"tool_search","execution":"client"}]}`))
	require.Error(t, err)
	require.True(t, source.closed)
}

func TestRestoreSIWCHTTPResponseErrorIsUntouched(t *testing.T) {
	payload := []byte(`{"error":{"type":"invalid_request_error","code":"upstream_code"}}`)
	resp := &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(payload)),
	}

	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	require.Empty(t, resp.Header.Get("Content-Length"))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, payload, got)
}

func TestRestoreSIWCHTTPResponseStreamRestoresFramesAndKeepsHeartbeats(t *testing.T) {
	stream := "event: response.output_item.added\n" +
		`data: {"type":"response.output_item.added","sequence_number":0,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","arguments":"{}"}}` + "\n\n" +
		": keepalive\n\n" +
		"event: response.output_item.done\n" +
		`data: {"type":"response.output_item.done","sequence_number":1,"item":{"type":"function_call","id":"fc_1","call_id":"call_1","name":"tool_search","arguments":"{\"query\":\"git\"}"}}` + "\n\n" +
		"data: [DONE]\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}

	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	text := string(got)
	require.Contains(t, text, ": keepalive")
	require.Contains(t, text, "data: [DONE]")
	require.Contains(t, text, `"type":"tool_search_call"`)
	require.NotContains(t, text, `"type":"function_call"`)
}

func TestRestoreSIWCHTTPResponseNoOpForEmptyMapping(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: {}\n\n")),
	}
	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{}, nil))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "data: {}\n\n", string(got))
}

func TestRestoreSIWCHTTPResponseUsesConfiguredLineSize(t *testing.T) {
	payload := `{"type":"response.completed","response":{"output":[{"type":"function_call","name":"tool_search","arguments":"{}"}]}}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(payload)),
	}

	err := restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, &config.Config{Gateway: config.GatewayConfig{UpstreamResponseReadMaxBytes: int64(len(payload) - 1)}})
	require.Error(t, err)
	got, readErr := io.ReadAll(resp.Body)
	require.NoError(t, readErr)
	require.Equal(t, payload, string(got))
}

func TestRestoreSIWCHTTPResponseUsesGatewayLineSizeForSSE(t *testing.T) {
	maxLineSize := 1 << 20
	payload := `{"type":"response.created","padding":"` + strings.Repeat("x", maxLineSize+1024) + `"}`
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader("data: " + payload + "\n\n")),
	}
	cfg := &config.Config{Gateway: config.GatewayConfig{
		MaxLineSize:                  maxLineSize,
		UpstreamResponseReadMaxBytes: 128 * 1024 * 1024,
	}}
	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, cfg))
	_, err := io.ReadAll(resp.Body)
	require.Error(t, err)
}

func TestRestoreSIWCHTTPResponseStreamReadErrorPropagates(t *testing.T) {
	stream := "data: {\"type\":\"response.created\"}\n\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       &siwcResponseErrorReadCloser{prefix: strings.NewReader(stream), err: errors.New("fixture read failure")},
	}

	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	_, err := io.ReadAll(resp.Body)
	require.ErrorContains(t, err, "fixture read failure")
}

func TestRestoreSIWCHTTPResponseStreamEarlyCloseClosesSource(t *testing.T) {
	sourceReader, sourceWriter := io.Pipe()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       sourceReader,
	}
	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	require.NoError(t, resp.Body.Close())
	_, err := sourceWriter.Write([]byte("data: {}\n\n"))
	require.Error(t, err)
	_ = sourceWriter.Close()
}

func TestRestoreSIWCHTTPResponseStreamWithoutTrailingBlankLine(t *testing.T) {
	stream := `data: {"type":"response.created","unknown_number":9007199254740993}` + "\n"
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
	}
	require.NoError(t, restoreSIWCHTTPResponse(resp, apicompat.ResponsesClientToolMapping{ToolSearch: true}, nil))
	got, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(got), `"unknown_number":9007199254740993`)
	require.Contains(t, string(got), "data: ")
}

func TestSIWCToolSearchForwardRoundTrip(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%v/stream=%v", passthrough, stream), func(t *testing.T) {
				svc, account, upstream := siwcForwardFixture(passthrough)
				c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				upstream.Resp = &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(
						"event: response.output_item.added\n" +
							`data: {"type":"response.output_item.added","sequence_number":0,"item":{"type":"function_call","id":"fc_search","call_id":"call_search","name":"tool_search","arguments":"{}"}}` + "\n\n" +
							"event: response.output_item.done\n" +
							`data: {"type":"response.output_item.done","sequence_number":1,"item":{"type":"function_call","id":"fc_search","call_id":"call_search","name":"tool_search","arguments":"{\"query\":\"git\"}"}}` + "\n\n" +
							"event: response.completed\n" +
							`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp_siwc_search","status":"completed","output":[{"type":"function_call","id":"fc_search","call_id":"call_search","name":"tool_search","arguments":"{\"query\":\"git\"}"}],"usage":{"input_tokens":7,"output_tokens":11}}}` + "\n\n" +
							"data: [DONE]\n\n",
					)),
				}
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%v,"input":"find the git tools","tools":[{"type":"tool_search","execution":"client"}]}`, stream))

				result, err := svc.Forward(context.Background(), c, account, body)
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, stream, result.Stream)
				require.Equal(t, 7, result.Usage.InputTokens)
				require.Equal(t, 11, result.Usage.OutputTokens)
				require.NotEmpty(t, upstream.LastBody)

				// The official SIWC wire declaration is materialized as an
				// additional_tools function declaration before the request leaves.
				declaration := gjson.GetBytes(upstream.LastBody, `input.#(type=="additional_tools").tools.#(type=="function")`)
				require.True(t, declaration.Exists(), string(upstream.LastBody))
				require.Equal(t, "tool_search", declaration.Get("name").String())
				require.False(t, gjson.GetBytes(upstream.LastBody, `tools.#(type=="tool_search")`).Exists(), string(upstream.LastBody))

				wireResponse := recorder.Body.String()
				require.Contains(t, wireResponse, `"type":"tool_search_call"`)
				require.Contains(t, wireResponse, `"query":"git"`)
				require.Contains(t, wireResponse, `"input_tokens":7`)
				require.Contains(t, wireResponse, `"output_tokens":11`)
				require.NotContains(t, wireResponse, `"type":"function_call"`)
			})
		}
	}
}

func TestSIWCToolSearchForwardRoundTripWithJSONMIME(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	upstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body: io.NopCloser(strings.NewReader(
			"event: response.output_item.done\n" +
				`data: {"type":"response.output_item.done","item":{"type":"function_call","name":"tool_search","arguments":"{\"query\":\"git\"}"}}` + "\n\n" +
				"event: response.completed\n" +
				`data: {"type":"response.completed","response":{"id":"resp_siwc_json_mime","status":"completed","output":[{"type":"function_call","name":"tool_search","arguments":"{\"query\":\"git\"}"}],"usage":{"input_tokens":7,"output_tokens":11}}}` + "\n\n",
		)),
	}

	result, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5.4","stream":true,"input":"find the git tools","tools":[{"type":"tool_search","execution":"client"}]}`))
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 7, result.Usage.InputTokens)
	require.Equal(t, 11, result.Usage.OutputTokens)
	require.Contains(t, recorder.Body.String(), `"type":"tool_search_call"`)
}

func TestSIWCToolSearchForwardUsesCapabilityFailover(t *testing.T) {
	svc, account, upstream := siwcForwardFixture(false)
	c, recorder := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
	upstream.Resp = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(
			"event: response.failed\n" +
				`data: {"type":"response.failed","sequence_number":0,"response":{"id":"resp_siwc_failed","status":"failed","error":{"code":"subscription_sharing_unsupported_capability","message":"private upstream detail"}}}` + "\n\n",
		)),
	}
	body := []byte(`{"model":"gpt-5.4","stream":true,"input":"find the git tools","tools":[{"type":"tool_search","execution":"client"}]}`)

	_, err := svc.Forward(context.Background(), c, account, body)
	var failover *domain.UpstreamFailoverError
	require.ErrorAs(t, err, &failover)
	require.Equal(t, domain.GatewayFailureScopeRequest, failover.Scope)
	require.Empty(t, recorder.Body.String())
	require.NotContains(t, err.Error(), "private upstream detail")
}

type siwcResponseErrorReadCloser struct {
	prefix *strings.Reader
	err    error
	closed bool
}

type siwcResponseTrackingReadCloser struct {
	io.Reader
	closed bool
}

func (r *siwcResponseTrackingReadCloser) Close() error {
	r.closed = true
	return nil
}

func (r *siwcResponseErrorReadCloser) Read(p []byte) (int, error) {
	if r.prefix.Len() > 0 {
		return r.prefix.Read(p)
	}
	return 0, r.err
}

func (r *siwcResponseErrorReadCloser) Close() error {
	r.closed = true
	return nil
}
