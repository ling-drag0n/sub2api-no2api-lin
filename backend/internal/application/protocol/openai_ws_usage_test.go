package protocol

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestObserveOpenAIWSUsageSnapshots(t *testing.T) {
	images := NewOpenAIImageOutputCounter()
	var usage domain.OpenAIUsage
	observe := func(event string, terminal bool, body string) {
		ObserveOpenAIWSUsage([]byte(body), event, terminal, &usage, images)
	}
	observe("response.in_progress", false, `{"response":{"service_tier":"fast","usage":{
		"prompt_tokens":20,"completion_tokens":4,"completion_tokens_details":{"reasoning_tokens":2},
		"prompt_tokens_details":{"cached_tokens":6,"cache_write_tokens":5,
			"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":2}}
	}}}`)
	observe("response.in_progress", false, `{"usage":{"output_tokens":7,"cache_write_tokens":5}}`)
	observe("response.in_progress", false, `{"usage":{"output_tokens":4,"cache_write_tokens":1,"reasoning_tokens":0}}`)
	observe("response.done", true, `{"response":{"usage":{"input_tokens":0,"output_tokens":0}}}`)
	require.Equal(t, 20, usage.InputTokens)
	require.Equal(t, 7, usage.OutputTokens)
	require.Equal(t, 6, usage.CacheReadInputTokens)
	require.True(t, usage.CacheReadInputTokensPresent)
	require.Equal(t, 5, usage.CacheCreationInputTokens)
	require.Equal(t, 3, usage.CacheCreation30mInputTokens)
	require.Equal(t, 2, usage.CacheCreation12hInputTokens)
	require.Equal(t, 2, *usage.ReasoningTokens)
	require.Equal(t, "priority", *usage.ServiceTier)

	observe("response.completed", true, `{"data":{"response":{"usage":{"input_tokens":15,"output_tokens":6},
		"tool_usage":{"image_gen":{"images":1,"output_tokens_details":{"image_tokens":3}}}}}}`)
	require.Equal(t, domain.OpenAIUsage{InputTokens: 15, OutputTokens: 6, ImageOutputTokens: 3}, usage)
	require.Equal(t, 1, images.BillableCount())
}

func TestOpenAIUsageCachePresence(t *testing.T) {
	for _, tc := range []struct {
		fields  string
		value   int
		present bool
	}{
		{`"input_tokens_details":{}`, 0, false},
		{`"input_tokens_details":{"cached_tokens":null}`, 0, false},
		{`"input_tokens_details":{"cached_tokens":-1}`, 0, false},
		{`"cached_tokens":0.5`, 0, false},
		{`"cached_tokens":"0"`, 0, true},
		{`"cached_tokens":"5"`, 5, true},
		{`"input_tokens_details":{"cached_tokens":"512"}`, 512, true},
		{`"cached_tokens":"2147483648"`, 0, false},
		{`"input_tokens_details":{"cached_tokens":1.8}`, 0, false},
		{`"input_tokens_details":{"cached_tokens":null},"cache_read_input_tokens":6`, 0, false},
		{`"cache_read_tokens":"5","cached_tokens":2`, 5, true},
		{`"input_tokens_details":{"cached_tokens":0},"cache_read_input_tokens":6`, 0, true},
		{`"prompt_tokens_details":{"cached_tokens":0}`, 0, true},
		{`"cache_read_input_tokens":0,"cached_tokens":8`, 8, true},
		{`"prompt_cache_hit_tokens":0`, 0, true},
	} {
		usage, ok := ExtractOpenAIUsageFromJSONBytes([]byte(`{"usage":{"input_tokens":1024,` + tc.fields + `}}`))
		require.True(t, ok)
		require.Equal(t, tc.value, usage.CacheReadInputTokens, tc.fields)
		require.Equal(t, tc.present, usage.CacheReadInputTokensPresent, tc.fields)
	}
}

func TestObserveOpenAIWSUsageRejectsStringCacheCounts(t *testing.T) {
	for _, fields := range []string{
		`"cached_tokens":"5"`,
		`"input_tokens_details":{"cached_tokens":"5"}`,
	} {
		var usage domain.OpenAIUsage
		ObserveOpenAIWSUsage(
			[]byte(`{"usage":{"input_tokens":10,"output_tokens":1,`+fields+`}}`),
			"response.completed", true, &usage, NewOpenAIImageOutputCounter(),
		)
		require.Equal(t, domain.OpenAIUsage{}, usage, fields)
	}
}

func TestOpenAIUsageCacheAliasesHTTPAndWS(t *testing.T) {
	for _, tc := range []struct {
		fields string
		read   int
	}{
		{`"input_tokens_details":{},"prompt_tokens_details":{"cached_tokens":5}`, 5},
		{`"input_token_details":{"cached_tokens":6}`, 6},
		{`"input_tokens_details":{"cached_tokens":0},"cached_tokens":5`, 0},
		{`"cache_read_input_tokens":4`, 4},
		{`"cache_read_tokens":3`, 3},
		{`"cached_tokens":2`, 2},
		{`"prompt_cache_hit_tokens":1`, 1},
		{`"cache_read_input_tokens":0,"cached_tokens":5`, 5},
	} {
		body := []byte(`{"response":{"usage":{"input_tokens":10,"output_tokens":1,"cache_write_tokens":2,` + tc.fields + `}}}`)
		httpUsage, ok := ExtractOpenAIUsageFromJSONBytes(body)
		require.True(t, ok)
		var wsUsage domain.OpenAIUsage
		ObserveOpenAIWSUsage(body, "response.completed", true, &wsUsage, NewOpenAIImageOutputCounter())
		require.Equal(t, httpUsage, wsUsage, tc.fields)
		require.True(t, httpUsage.CacheReadInputTokensPresent, tc.fields)
		require.Equal(t, domain.UsageTokens{
			InputTokens: 8 - tc.read, OutputTokens: 1, CacheReadTokens: tc.read, CacheCreationTokens: 2,
		}, httpUsage.BillingUsageTokens(), tc.fields)
	}
}

func TestOpenAIWSCachePresenceFollowsAuthoritativeSnapshot(t *testing.T) {
	const input = `{"usage":{"input_tokens":8}}`
	const zero = `{"usage":{"input_tokens_details":{"cached_tokens":0}}}`
	for _, frames := range [][2]string{{input, zero}, {zero, input}} {
		var partial domain.OpenAIUsage
		images := NewOpenAIImageOutputCounter()
		for _, frame := range frames {
			ObserveOpenAIWSUsage([]byte(frame), "response.in_progress", false, &partial, images)
		}
		ObserveOpenAIWSUsage([]byte(`{"response":{}}`), "response.done", true, &partial, images)
		require.Equal(t, domain.OpenAIUsage{InputTokens: 8, CacheReadInputTokensPresent: true}, partial)
	}

	var usage domain.OpenAIUsage
	images := NewOpenAIImageOutputCounter()
	ObserveOpenAIWSUsage([]byte(input), "response.in_progress", false, &usage, images)
	ObserveOpenAIWSUsage([]byte(`{"usage":{"output_tokens":2,"input_tokens_details":{"cached_tokens":0}}}`), "response.in_progress", false, &usage, images)
	require.True(t, usage.CacheReadInputTokensPresent)
	ObserveOpenAIWSUsage([]byte(`{"usage":{"input_tokens":9,"output_tokens":5}}`), "response.done", true, &usage, images)
	require.False(t, usage.CacheReadInputTokensPresent)
	ObserveOpenAIWSUsage([]byte(zero), "response.done", true, &usage, images)
	require.Equal(t, domain.OpenAIUsage{InputTokens: 9, OutputTokens: 5}, usage)
}

func TestObserveOpenAIWSUsageRejectsAmbiguousSnapshots(t *testing.T) {
	for _, body := range []string{
		`{"usage":{"input_tokens":7,"input_tokens":9}}`,
		`{"usage":{"input_tokens":7},"usage":{"input_tokens":9}}`,
		`{"usage":{"input_tokens":7,"input_tokens_details":{"cache_write_tokens_details":{"ttl_12h_tokens":"3"}}}}`,
		`{"usage":{"input_tokens":9223372036854775808}}`,
		`{"data":{"response":{"usage":{"input_tokens":7,"images":1}}}}`,
	} {
		usage := domain.OpenAIUsage{InputTokens: 5}
		images := NewOpenAIImageOutputCounter()
		ObserveOpenAIWSUsage([]byte(body), "response.failed", true, &usage, images)
		require.Equal(t, domain.OpenAIUsage{InputTokens: 5}, usage, body)
		require.Zero(t, images.BillableCount(), body)
	}
}
