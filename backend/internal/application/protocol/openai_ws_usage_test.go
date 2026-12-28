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
