package openai_ws_v2

import (
	"context"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
)

func TestRelayUsageCacheDiagnosticsFollowUsageEnvelope(t *testing.T) {
	const usage = `"usage":{"input_tokens":5,"output_tokens":1}`
	const top = `"prompt_cache_diagnostics":{"type":"cache_hit"}`
	const nested = `"prompt_cache_diagnostics":{"type":"cache_miss","reason":"model_changed"}`
	for _, test := range []struct{ body, kind string }{
		{`{` + usage + `,` + top + `,"response":{"id":"r"}}`, "cache_hit"},
		{`{` + usage + `,` + top + `,"response":{` + nested + `}}`, "cache_hit"},
		{`{` + top + `,"response":{` + usage + `,` + nested + `}}`, "cache_miss"},
		{`{` + usage + `,` + top + `,"response":{` + usage + `,` + nested + `}}`, "cache_miss"},
	} {
		turn := parseUsageAndAccumulate(&relayState{}, []byte(test.body), "response.completed", nil)
		require.Equal(t, 5, turn.InputTokens)
		require.NotNil(t, turn.CacheDiagnostics)
		require.Equal(t, test.kind, turn.CacheDiagnostics.Type)
	}
	unpaired := parseUsageAndAccumulate(&relayState{}, []byte(`{`+usage+`,"response":{`+nested+`}}`), "response.done", nil)
	require.Nil(t, unpaired.CacheDiagnostics)
}

func TestRelayUsageCacheDiagnosticsStayOnCompletedTurn(t *testing.T) {
	state := &relayState{}
	const usage = `"usage":{"input_tokens":43,"output_tokens":7}`
	body := []byte(`{"response":{` + usage + `,"prompt_cache_diagnostics":{"type":"cache_miss","reason":"input_changed"}}}`)
	turn := parseUsageAndAccumulate(state, body, "response.completed", nil)
	require.NotNil(t, turn.CacheDiagnostics)
	require.Equal(t, "input_changed", turn.CacheDiagnostics.Reason)
	require.Nil(t, state.usage.CacheDiagnostics)
	parseUsageAndAccumulate(state, body, "response.in_progress", nil)
	next := parseUsageAndAccumulate(state, []byte(`{"response":{}}`), "response.done", nil)
	require.Equal(t, Usage{InputTokens: 43, OutputTokens: 7}, next)
	parseUsageAndAccumulate(state, body, "response.in_progress", nil)
	last := parseUsageAndAccumulate(state, []byte(`{"response":{"prompt_cache_diagnostics":{"type":"cache_hit"}}}`), "response.completed", nil)
	require.NotNil(t, last.CacheDiagnostics)
	require.Equal(t, "cache_hit", last.CacheDiagnostics.Type)
	require.Equal(t, 43, last.InputTokens)
}

func TestRelayUsageDiagnosticsDoNotChangeProgressSettlement(t *testing.T) {
	state := &relayState{}
	progress := []byte(`{"response":{"usage":{"input_tokens":43,"output_tokens":7}}}`)
	parseUsageAndAccumulate(state, progress, "response.in_progress", nil)
	// 计量只接受含字面 "usage" 的帧，提取诊断不应改变已有的进度结算。
	done := []byte(`{"response":{"\u0075sage":{"input_tokens":5,"output_tokens":1},"prompt_cache_diagnostics":{"type":"cache_hit"}}}`)
	turn := parseUsageAndAccumulate(state, done, "response.completed", nil)
	require.Equal(t, Usage{InputTokens: 43, OutputTokens: 7}, state.usage)
	require.Equal(t, 43, turn.InputTokens)
	require.Equal(t, 7, turn.OutputTokens)
	require.NotNil(t, turn.CacheDiagnostics)
	require.Equal(t, "cache_hit", turn.CacheDiagnostics.Type)
}

func TestRelayUsageCacheAliases(t *testing.T) {
	for _, tc := range []struct {
		fields  string
		read    int
		present bool
	}{
		{`"input_tokens_details":{}`, 0, false},
		{`"input_tokens_details":{},"prompt_tokens_details":{"cached_tokens":5}`, 5, true},
		{`"input_token_details":{"cached_tokens":6}`, 6, true},
		{`"input_tokens_details":{"cached_tokens":0},"cached_tokens":5`, 0, true},
		{`"cache_read_input_tokens":4`, 4, true},
		{`"cache_read_tokens":3`, 3, true},
		{`"cached_tokens":2`, 2, true},
		{`"prompt_cache_hit_tokens":0`, 0, true},
		{`"cache_read_input_tokens":0,"cached_tokens":5`, 5, true},
		{`"cached_tokens":"5"`, 0, false},
	} {
		body := []byte(`{"response":{"usage":{"input_tokens":10,"output_tokens":1,"cache_write_tokens":2,` + tc.fields + `}}}`)
		usage := parseUsageAndAccumulate(&relayState{}, body, "response.completed", nil)
		require.Equal(t, Usage{
			InputTokens: 10, OutputTokens: 1, CacheCreationInputTokens: 2,
			CacheReadInputTokens: tc.read, CacheReadInputTokensPresent: tc.present,
		}, usage, tc.fields)
	}
	for _, invalid := range []string{`null`, `"5"`, `-1`, `1.5`} {
		body := []byte(`{"usage":{"input_tokens":10,"output_tokens":1,"input_tokens_details":{"cached_tokens":` + invalid + `},"cached_tokens":4}}`)
		failed := false
		usage := parseUsageAndAccumulate(&relayState{}, body, "response.completed", func(string, string) { failed = true })
		require.True(t, failed, invalid)
		require.Empty(t, usage, invalid)
	}
}

func TestRelayUsageSnapshot(t *testing.T) {
	t.Parallel()

	const progress = `{"type":"response.in_progress","response":{"id":"resp_1","usage":{"input_tokens":9,"output_tokens":4,"input_tokens_details":{"cached_tokens":6}}}}`
	const done = `{"type":"response.completed","response":{"id":"resp_1"}}`
	const bare = `{"type":"error","usage":{"input_tokens":5,"output_tokens":1},"error":{"message":"failed"}}`
	const failed = `{"type":"response.failed","response":{"id":"resp_1"}}`
	snapshot := Usage{InputTokens: 9, OutputTokens: 4, CacheReadInputTokens: 6, CacheReadInputTokensPresent: true}
	for _, tc := range []struct {
		name   string
		frames []string
		want   Usage
	}{
		{"missing_terminal_usage", []string{progress, done}, snapshot},
		{"top_level", []string{`{"type":"response.completed","response_id":"resp_1","usage":{"input_tokens":9,"output_tokens":4,"input_token_details":{"cached_tokens":6}}}`}, snapshot},
		{"repeated_snapshot", []string{progress, progress, `{"type":"response.done","response_id":"resp_1","usage":{"input_tokens":9,"output_tokens":4,"input_tokens_details":{"cached_tokens":6}}}`}, snapshot},
		{"terminal_zero", []string{progress, `{"type":"response.done","response_id":"resp_1","usage":{"input_tokens":0,"output_tokens":0}}`}, snapshot},
		{"replace_whole_snapshot", []string{progress, `{"type":"response.done","response_id":"resp_1","usage":{"input_tokens":3,"output_tokens":0,"input_tokens_details":{"cached_tokens":0}}}`}, Usage{InputTokens: 3, CacheReadInputTokensPresent: true}},
		{"replace_without_cache", []string{progress, `{"type":"response.done","response_id":"resp_1","usage":{"input_tokens":3,"output_tokens":0}}`}, Usage{InputTokens: 3}},
		{"zero_progress", []string{`{"type":"response.in_progress","usage":{"input_tokens":3,"prompt_tokens_details":{"cached_tokens":0}}}`, done}, Usage{InputTokens: 3, CacheReadInputTokensPresent: true}},
		{"invalid_terminal", []string{progress, `{"type":"response.done","response_id":"resp_1","usage":{"input_tokens":3,"output_tokens":"bad"}}`}, snapshot},
		{"ignore_delta", []string{`{"type":"response.output_text.delta","usage":{"input_tokens":3,"output_tokens":2}}`, done}, Usage{}},
		{"unrelated_delta", []string{progress, `{"type":"response.output_text.delta","response_id":"resp_other"}`, done}, snapshot},
		{"unknown_usage", []string{progress, `{"type":"response.in_progress","usage":{"total_tokens":50}}`, done}, snapshot},
		{"error_then_failed", []string{bare, `{"type":"rate_limits.updated"}`, failed}, Usage{InputTokens: 5, OutputTokens: 1}},
		{"failed_overrides_error", []string{bare, `{"type":"response.failed","response_id":"resp_1","usage":{"input_tokens":3,"output_tokens":1}}`}, Usage{InputTokens: 3, OutputTokens: 1}},
		{"unassociated_error", []string{bare, done}, Usage{}},
		{"different_response", []string{progress, `{"type":"response.completed","response_id":"resp_2"}`}, Usage{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := &relayState{}
			var turns []RelayTurnResult
			for _, frame := range tc.frames {
				event := observeUpstreamMessage(state, []byte(frame), time.Now(), time.Now, nil)
				emitTurnComplete(func(turn RelayTurnResult) { turns = append(turns, turn) }, state, event)
			}
			require.Len(t, turns, 1)
			require.Equal(t, tc.want, turns[0].Usage)
			require.Equal(t, tc.want, state.usage)
		})
	}
}

func TestRelayUsageProgressiveDetailsDoNotLeakToNextTurn(t *testing.T) {
	t.Parallel()

	client := newPassthroughTestFrameConn(nil, false)
	upstream := newPassthroughTestFrameConn([]passthroughTestFrame{
		{msgType: coderws.MessageText, payload: []byte(`{"type":"response.in_progress","usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":10,"image_tokens":2,"cache_write_tokens":5,"cache_write_tokens_details":{"ttl_30m_tokens":2,"ttl_12h_tokens":3}}}}`)},
		{msgType: coderws.MessageText, payload: []byte(`{"type":"response.in_progress","response_id":"resp_1","usage":{"output_tokens":7,"output_tokens_details":{"reasoning_tokens":3,"image_tokens":1}}}`)},
		{msgType: coderws.MessageText, payload: []byte(`{"type":"response.completed","response_id":"resp_1"}`)},
		{msgType: coderws.MessageText, payload: []byte(`{"type":"response.in_progress","usage":{"input_tokens":6}}`)},
		{msgType: coderws.MessageBinary, payload: []byte(`{"type":"response.completed","response_id":"resp_2"}`)},
		{msgType: coderws.MessageText, payload: []byte(`{"type":"response.completed","response_id":"resp_3"}`)},
	}, true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var turns []RelayTurnResult
	result, exit := Relay(ctx, client, upstream, []byte(`{"type":"response.create","model":"gpt-5"}`), RelayOptions{
		OnTurnComplete: func(turn RelayTurnResult) { turns = append(turns, turn) },
	})
	require.Nil(t, exit)
	require.Len(t, turns, 2)
	reasoning := 3
	want := Usage{
		InputTokens: 20, OutputTokens: 7, ReasoningTokens: &reasoning,
		ImageInputTokens: 2, ImageOutputTokens: 1, CacheReadInputTokens: 10, CacheReadInputTokensPresent: true,
		CacheCreationInputTokens: 5, CacheCreation30mTokens: 2, CacheCreation12hTokens: 3,
	}
	require.Equal(t, want, turns[0].Usage)
	require.Equal(t, Usage{}, turns[1].Usage)
	require.Equal(t, want, result.Usage)
}
