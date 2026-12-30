package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func mustRawJSON(t *testing.T, s string) json.RawMessage {
	t.Helper()
	return json.RawMessage(s)
}

func TestShouldAutoInjectPromptCacheKeyForCompat(t *testing.T) {
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.5"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.5-pro"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.4"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.4-mini"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.2"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.3"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.3-codex"))
	require.True(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-5.3-codex-spark"))
	require.False(t, ShouldAutoInjectPromptCacheKeyForCompat("gpt-4o"))
}

func TestDeriveCompatPromptCacheKey(t *testing.T) {
	const model = "gpt-5.3-codex-spark"
	keyForModel := func(body, mappedModel string) string {
		t.Helper()
		var chat apicompat.ChatCompletionsRequest
		require.NoError(t, json.Unmarshal([]byte(body), &chat))
		req, err := apicompat.ChatCompletionsToResponses(&chat)
		require.NoError(t, err)
		req.Model = mappedModel
		return deriveCompatPromptCacheKeyFromResponsesRequest(nil, []byte(body), req)
	}
	cacheKey := func(body string) string {
		return keyForModel(body, model)
	}
	const first = `{"model":"alias","messages":[{"role":"system","content":"rules"},{"role":"user","content":"hello"}]}`
	key := cacheKey(first)
	require.NotEmpty(t, key)
	require.Equal(t, key, keyForModel(first, " openai/gpt-5.3-codex-spark "))
	require.NotEqual(t, key, keyForModel(first, "gpt-5.4"))
	require.NotEqual(t, key, cacheKey(`{"messages":[{"role":"developer","content":"rules"},{"role":"user","content":"hello"}]}`))
	require.Equal(t, key, cacheKey(`{"reasoning_effort":"high","tool_choice":"auto","messages":[{"role":"system","content":"rules"},{"role":"user","content":"hello"},{"role":"system","content":"dynamic"}]}`))
	require.NotEqual(t, key, cacheKey(`{"messages":[{"role":"system","content":"rules"},{"role":"user","content":"different"}]}`))
	userOnly := cacheKey(`{"messages":[{"role":"user","content":"hello"}]}`)
	require.NotEmpty(t, userOnly)
	require.NotEqual(t, userOnly, cacheKey(`{"messages":[{"role":"user","content":"different"}]}`))
	require.Equal(t, userOnly, cacheKey(`{"messages":[{"role":"user","content":"hello"},{"role":"assistant","content":"hi"},{"role":"user","content":"continue"}]}`))
	require.NotEqual(t, userOnly, cacheKey(`{"messages":[{"role":"developer","content":"rules"},{"role":"user","content":"hello"}]}`))
	withTools := cacheKey(`{"tools":[{"type":"function","function":{"name":"lookup"}}],"messages":[{"role":"user","content":"hello"}]}`)
	require.NotEqual(t, userOnly, withTools)
	require.Equal(t, withTools, cacheKey(`{"tools":[{"function":{"name":"lookup"},"type":"function"}],"messages":[{"role":"user","content":"hello"}]}`))
	require.NotEqual(t, withTools, cacheKey(`{"tools":[{"type":"function","function":{"name":"lookup","strict":true}}],"messages":[{"role":"user","content":"hello"}]}`))
	require.Empty(t, cacheKey(`{"model":"alias","messages":[]}`))
}

func BenchmarkChatCacheKeyHistory(b *testing.B) {
	for _, size := range []int{0, 1 << 20} {
		name := "short"
		if size != 0 {
			name = "1MiB"
		}
		b.Run(name, func(b *testing.B) {
			req := &apicompat.ResponsesRequest{
				Model: "gpt-5.4",
				Input: json.RawMessage(`[{"role":"user","content":"first"},{"role":"assistant","content":"` + strings.Repeat("x", size) + `"}]`),
			}
			b.ReportAllocs()
			for b.Loop() {
				deriveCompatPromptCacheKeyFromResponsesRequest(nil, nil, req)
			}
		})
	}
}

func TestChatCacheUsesConvertedTools(t *testing.T) {
	const lookup = `"tools":[{"type":"function","function":{"name":"lookup"}}]`
	for _, kind := range []string{domain.AccountTypeAPIKey, domain.AccountTypeOAuth} {
		send := func(t *testing.T, fields string) (string, string) {
			t.Helper()
			body := `{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],` + fields + `}`
			up := forwardChatCacheRequest(t, kind, body, "", false)
			require.NotEmpty(t, gjson.GetBytes(up.LastBody, "prompt_cache_key").String())
			return string(up.LastBody), up.LastReq.Header.Get("session_id")
		}
		for _, tc := range []struct{ name, a, b string }{
			{"empty", `"tools":[]`, `"tools":[ ]`},
			{"default strict", lookup, `"tools":[{"type":"function","function":{"name":"lookup","strict":false}}]`},
			{"discarded field", lookup, `"tools":[{"type":"function","function":{"name":"lookup","extra":2}}]`},
			{"legacy functions", lookup, `"functions":[{"name":"lookup"}]`},
			{"stream", lookup, lookup + `,"stream":true`},
		} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				a, sa := send(t, tc.a)
				b, sb := send(t, tc.b)
				require.JSONEq(t, a, b)
				require.NotEmpty(t, sa)
				require.Equal(t, sa, sb)
			})
		}
		t.Run(kind+"/derived search tool", func(t *testing.T) {
			a, _ := send(t, lookup)
			b, _ := send(t, lookup+`,"web_search_options":{}`)
			require.Equal(t, "web_search", gjson.Get(b, "tools.1.type").Str)
			require.NotEqual(t, gjson.Get(a, "prompt_cache_key").Str, gjson.Get(b, "prompt_cache_key").Str)
		})
	}
}

func TestDeriveCompatPromptCacheKeyFromFinalResponsesBody(t *testing.T) {
	const base = `{"model":"gpt-5.4","instructions":"rules","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"input":[{"role":"user","content":"hello"},{"role":"assistant","content":"later"}]}`
	key := deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, []byte(base))
	require.NotEmpty(t, key)
	var typed apicompat.ResponsesRequest
	require.NoError(t, json.Unmarshal([]byte(base), &typed))
	require.Equal(t, deriveCompatPromptCacheKeyFromResponsesRequest(nil, nil, &typed), key)

	// Canonical JSON keeps equivalent tool/input objects on the same key.
	equivalent := `{"model":"openai/gpt-5.4","instructions":"rules","tools":[{"parameters":{"type":"object"},"name":"lookup","type":"function"}],"input":[{"content":"hello","role":"user"},{"role":"assistant","content":"changed history"}]}`
	require.Equal(t, key, deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, []byte(equivalent)))

	// The key follows the final transformed prefix, not the later transcript.
	changedPrefix := `{"model":"gpt-5.4","instructions":"different","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"input":[{"role":"user","content":"hello"}]}`
	require.NotEqual(t, key, deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, []byte(changedPrefix)))
}

func TestChatCacheKeyUsesSameMetadataAsResponses(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","metadata":{"session_id":"shared"},"messages":[{"role":"user","content":"hello"}]}`)
	key := deriveClaudeCodeOpenAIPromptCacheKey(body)
	require.NotEmpty(t, key)
	up := forwardChatCacheRequest(t, domain.AccountTypeOAuth, string(body), "", true)
	require.Equal(t, key, gjson.GetBytes(up.LastBody, "prompt_cache_key").Str)
}

func TestDeriveAnthropicCompatPromptCacheKey_StableAcrossLaterTurns(t *testing.T) {
	base := &apicompat.AnthropicRequest{
		Model:  "claude-sonnet-4-5",
		System: mustRawJSON(t, `"You are helpful."`),
		Messages: []apicompat.AnthropicMessage{
			{Role: "user", Content: mustRawJSON(t, `"Open repo"`)},
		},
	}
	extended := &apicompat.AnthropicRequest{
		Model:  "claude-sonnet-4-5",
		System: mustRawJSON(t, `"You are helpful."`),
		Messages: []apicompat.AnthropicMessage{
			{Role: "user", Content: mustRawJSON(t, `"Open repo"`)},
			{Role: "assistant", Content: mustRawJSON(t, `"Opened."`)},
			{Role: "user", Content: mustRawJSON(t, `"Run tests"`)},
		},
	}

	k1 := deriveAnthropicCompatPromptCacheKey(base, "gpt-5.3-codex")
	k2 := deriveAnthropicCompatPromptCacheKey(extended, "gpt-5.3-codex")
	require.NotEmpty(t, k1)
	require.Equal(t, k1, k2, "cache key should stay stable as later Claude Code turns append history")
}

func TestDeriveAnthropicCompatPromptCacheKey_UsesCacheControlAnchors(t *testing.T) {
	base := &apicompat.AnthropicRequest{
		Model: "claude-sonnet-4-5",
		System: mustRawJSON(t, `[
			{"type":"text","text":"project instructions","cache_control":{"type":"ephemeral"}}
		]`),
		Messages: []apicompat.AnthropicMessage{
			{Role: "user", Content: mustRawJSON(t, `[
				{"type":"text","text":"repo anchor","cache_control":{"type":"ephemeral"}}
			]`)},
		},
	}
	extended := &apicompat.AnthropicRequest{
		Model:  base.Model,
		System: base.System,
		Messages: []apicompat.AnthropicMessage{
			base.Messages[0],
			{Role: "assistant", Content: mustRawJSON(t, `[{"type":"text","text":"Opened."}]`)},
			{Role: "user", Content: mustRawJSON(t, `[{"type":"text","text":"Run tests"}]`)},
		},
	}

	k1 := deriveAnthropicCompatPromptCacheKey(base, "gpt-5.4")
	k2 := deriveAnthropicCompatPromptCacheKey(extended, "gpt-5.4")
	require.NotEmpty(t, k1)
	require.Equal(t, k1, k2)
	require.True(t, strings.HasPrefix(k1, "anthropic-cache-"))
	require.False(t, strings.HasPrefix(k1, compatPromptCacheKeyPrefix))
}
