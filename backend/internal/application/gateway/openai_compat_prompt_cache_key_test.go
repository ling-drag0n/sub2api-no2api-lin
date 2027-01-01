package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/apicompat"
	"github.com/gin-gonic/gin"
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
		converted, err := json.Marshal(req)
		require.NoError(t, err)
		return deriveCompatPromptCacheKeyFromResponsesBody(nil, []byte(body), converted)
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

func TestChatCacheCanonicalFallback(t *testing.T) {
	const raw = `{"model":"gpt-5.4","tools":[{"type":"web_search"}],"input":[{"role":"user","content":"hello"}]}`
	// 重复的 JSON 字段会触发解码回退，已写入的工具和半条消息都不应重复计入。
	duplicate := strings.Replace(raw, `"content":"hello"`, `"content":"old","content":"hello"`, 1)
	key := deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, []byte(raw))
	require.NotEmpty(t, key)
	require.Equal(t, key, deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, []byte(duplicate)))
}

func BenchmarkChatCacheKeyHistory(b *testing.B) {
	for _, size := range []int{0, 1 << 20} {
		name := "short"
		if size != 0 {
			name = "1MiB"
		}
		b.Run(name, func(b *testing.B) {
			body := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":"first"},{"role":"assistant","content":"` + strings.Repeat("x", size) + `"}]}`)
			b.ReportAllocs()
			for b.Loop() {
				deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, body)
			}
		})
	}
}

func TestChatCacheOAuthWireKeys(t *testing.T) {
	// 固定已发布的出站键，避免两个实现一起漂移时互相验证通过。
	for _, tc := range []struct{ fields, want string }{
		{`"messages":[{"role":"user","content":"hello"}]`, "compat_cc_fa1c013a27807f69"},
		{`"messages":[{"role":"system","content":"rules"},{"role":"user","content":"hello"}]`, "compat_cc_a8d9d7bf09325857"},
		{`"tools":[{"type":"function","function":{"name":"lookup"}}],"messages":[{"role":"user","content":"hello"}]`, "compat_cc_f03cb441086c7305"},
		{`"metadata":{"session_id":"shared"},"messages":[{"role":"user","content":"hello"}]`, "claude-code-session-74ee6b39fcf9edd5"},
	} {
		up := forwardChatCacheRequest(t, domain.AccountTypeOAuth, `{"model":"gpt-5.4",`+tc.fields+`}`, "", false)
		require.Equal(t, tc.want, gjson.GetBytes(up.LastBody, "prompt_cache_key").Str, tc.fields)
	}
}

func TestChatCacheAffinitySourceMatchesSelectedSeed(t *testing.T) {
	for _, tc := range []struct{ source, header, body, seed string }{
		{"header", "thread", `{"prompt_cache_key":"key","metadata":{"session_id":"meta"}}`, "thread"},
		{"prompt_cache_key", "", `{"prompt_cache_key":" key ","metadata":{"session_id":"meta"}}`, "key"},
		{"claude_metadata", "", `{"prompt_cache_key":" ","metadata":{"session_id":"meta"}}`, "claude-code-metadata|meta"},
		{"none", "", `{}`, ""},
	} {
		t.Run(tc.source, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			c.Request.Header.Set("session_id", tc.header)
			svc := &OpenAIGatewayService{}
			hash, source := svc.GenerateChatSessionHashForRequest(c, nil, []byte(tc.body))
			defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
			require.Equal(t, tc.source, source)
			require.Equal(t, gatewayprotocol.DeriveSessionHashFromSeed(tc.seed), hash)
		})
	}
}

func TestChatCacheToolAffinity(t *testing.T) {
	const lookup = `"tools":[{"type":"function","function":{"name":"lookup"}}]`
	hash := func(fields string) string {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],` + fields + `}`)
		svc := &OpenAIGatewayService{}
		hash, source := svc.GenerateChatSessionHashForRequest(c, nil, body)
		svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
		require.Equal(t, "content", source)
		return hash
	}
	want := hash(lookup)
	require.NotEmpty(t, want)
	require.Equal(t, want, hash(`"functions":[{"name":"lookup"}]`))
	require.Equal(t, want, hash(`"tools":[{"type":"function","function":{"name":"lookup","strict":false,"extra":2}}]`))
	require.NotEqual(t, want, hash(`"functions":[{"name":"lookup","strict":true}]`))
	require.NotEqual(t, want, hash(`"functions":[{"name":"other"}]`))
	require.NotEqual(t, want, hash(lookup+`,"web_search_options":{}`))
	require.Equal(t, hash(`"tools":[]`), hash(`"functions":[ ]`))
}

func TestChatCacheStructuredPrefix(t *testing.T) {
	key := func(content string) (string, string) {
		t.Helper()
		raw := `{"model":"gpt-5.4","messages":[{"role":"user","content":` + content + `}]}`
		up := forwardChatCacheRequest(t, domain.AccountTypeOAuth, raw, "", false)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		return CompositeOpenAIChatSessionHash(c, []byte(raw)), gjson.GetBytes(up.LastBody, "prompt_cache_key").Str
	}
	const plain = `[{"type":"text","text":"hello"},{"type":"image_url","image_url":{"url":"https://example.com/a","detail":"high"}}]`
	const equivalent = `[{"type":"text","text":"hello","extra":1},{"type":"text","text":""},{"type":"image_url","image_url":{"url":"https://example.com/a","detail":" HIGH "}}]`
	hash, cacheKey := key(plain)
	sameHash, sameKey := key(equivalent)
	require.NotEmpty(t, hash)
	require.NotEmpty(t, cacheKey)
	require.Equal(t, cacheKey, sameKey)
	require.Equal(t, hash, sameHash)
	otherHash, otherKey := key(strings.Replace(plain, "high", "low", 1))
	require.NotEqual(t, hash, otherHash)
	require.NotEqual(t, cacheKey, otherKey)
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
