package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesHTTPWSTruncatedControlOnlyReturnsJSON502(t *testing.T) {
	upstream := &httpWSSessionHandlerUpstream{closeAfterTurn: true, responses: []string{
		`{"type":"codex.rate_limits"}` + "\n" + `{"type":"codex.response.metadata"}`,
	}}
	post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
	status, body := post(`{"model":"gpt-5.6","stream":true,"input":"hello","tools":[{"type":"web_search"}]}`)
	require.Equal(t, http.StatusBadGateway, status, "%s", body)
	require.True(t, gjson.ValidBytes(body))
	require.Equal(t, "upstream_stream_truncated", gjson.GetBytes(body, "error.code").Str)
	require.NotContains(t, string(body), "fixture upstream truncation")
	require.Len(t, upstream.payloads(), 1)
	require.Zero(t, upstream.httpCalls.Load())
	require.Empty(t, usage)
}

func TestResponsesHTTPWSTruncatedAfterTextEmitsOneFailedWithContinuation(t *testing.T) {
	const created = `{"type":"response.created","sequence_number":40,"response":{"id":"resp_partial","model":"gpt-5.6","status":"in_progress"}}`
	const delta = `{"type":"response.output_text.delta","sequence_number":41,"delta":"hello"}`
	const progress = `{"type":"response.in_progress","sequence_number":42,"response":{"id":"resp_partial","usage":{"input_tokens":11,"output_tokens":3}}}`
	upstream := &httpWSSessionHandlerUpstream{closeAfterTurn: true, responses: []string{created + "\n" + delta + "\n" + progress}}
	post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
	status, body := post(`{"model":"gpt-5.6","stream":true,"input":"hello"}`)
	require.Equal(t, http.StatusOK, status)
	terminal, ok := strings.CutPrefix(string(body), "data: "+created+"\n\ndata: "+delta+"\n\ndata: "+progress+"\n\nevent: response.failed\ndata: ")
	require.True(t, ok, "%s", body)
	require.True(t, gjson.Valid(terminal), "expected one terminal: %s", terminal)
	require.Equal(t, "response.failed", gjson.Get(terminal, "type").Str)
	require.Equal(t, "resp_partial", gjson.Get(terminal, "response.id").Str)
	require.Equal(t, "gpt-5.6", gjson.Get(terminal, "response.model").Str)
	require.Equal(t, int64(43), gjson.Get(terminal, "sequence_number").Int())
	require.Equal(t, "upstream_stream_truncated", gjson.Get(terminal, "response.error.code").Str)
	require.Len(t, upstream.payloads(), 1)
	require.Zero(t, upstream.httpCalls.Load())
	require.Len(t, usage, 1)
	require.Equal(t, 3, (<-usage).OutputTokens)
}

func TestHTTPWSSessionHandlerStreamQuota(t *testing.T) {
	const refused = `{"type":"codex.rate_limits"}` + "\n" + `{"type":"response.failed","response":{"error":{"type":"usage_limit_reached"}}}`
	const request = `{"model":"gpt-5.6","stream":true,"input":"hello"}`
	t.Run("exhausted", func(t *testing.T) {
		upstream := &httpWSSessionHandlerUpstream{responses: []string{refused}}
		post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
		status, body := post(request)
		require.Equal(t, http.StatusTooManyRequests, status, "%s", body)
		require.True(t, gjson.ValidBytes(body))
		require.Len(t, upstream.payloads(), 1)
		require.Empty(t, usage)
	})
	t.Run("backup", func(t *testing.T) {
		const completed = `{"type":"response.completed","response":{"id":"resp_backup","status":"completed","model":"gpt-5.6","usage":{"input_tokens":8,"output_tokens":2}}}`
		backup := &httpWSSessionHandlerUpstream{responses: []string{completed}}
		upstream := &httpWSSessionHandlerUpstream{responses: []string{refused}, backup: backup}
		post, usage := newHTTPWSSessionHandler(t, upstream, "off", false)
		status, body := post(request)
		require.Equal(t, http.StatusOK, status, "%s", body)
		require.Equal(t, "data: "+completed+"\n\n", string(body))
		require.Len(t, upstream.payloads(), 1)
		require.Len(t, backup.payloads(), 1)
		require.Zero(t, upstream.httpCalls.Load()+backup.httpCalls.Load())
		require.Len(t, usage, 1)
		require.Equal(t, int64(99032), (<-usage).AccountID)
	})
}
