//go:build unit

package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/scheduler"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/nilcontract"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func responsesAffinityContext(keyID int64) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set("api_key", &domain.APIKey{ID: keyID})
	return c
}

func TestResponsesAffinityStableFirstInput(t *testing.T) {
	svc := &OpenAIGatewayService{}
	hash := func(keyID int64, raw string) string {
		c := responsesAffinityContext(keyID)
		key, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, []byte(raw))
		return key
	}
	const first = `{"model":"m","input":"你好"}`
	want := hash(1, first)
	require.NotEmpty(t, want)
	for _, raw := range []string{
		`{"model":"m","input":{"role":"user","content":"你好"}}`,
		`{"model":"m","input":{"type":"input_text","text":"你好"}}`,
		`{"model":"m","input":[{"role":"user","content":"你好"}]}`,
		`{"model":"m","input":[{"type":"input_text","text":"你好"}]}`,
		`{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]},{"role":"assistant","content":"ok"},{"role":"user","content":"next"}]}`,
	} {
		require.Equal(t, want, hash(1, raw), raw)
	}
	require.NotEqual(t, want, hash(2, first))
	for _, raw := range []string{
		`{"model":"m","input":"你好 "}`,
		`{"model":"other","input":"你好"}`,
		`{"model":"m","instructions":"x","input":"你好"}`,
		`{"model":"m","tools":[{"type":"web_search"}],"input":"你好"}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"你好"},{"type":"input_image","image_url":"url"}]}]}`,
	} {
		require.NotEqual(t, want, hash(1, raw), raw)
	}
	const developer = `{"model":"m","input":[{"role":"developer","content":"base"},{"role":"user","content":"hi"}]}`
	require.NotEqual(t, hash(1, developer), hash(1, strings.Replace(developer, "developer", "system", 1)))
	configured := strings.Replace(developer, `"input":[`, `"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},`, 1)
	require.Equal(t, hash(1, developer), hash(1, configured))
	require.NotEqual(t, hash(1, configured), hash(1, strings.Replace(configured, "base", "other", 1)))
	require.Equal(t, hash(1, `{"model":"m","tools":[{"type":"function","name":"x"}],"input":"hi"}`),
		hash(1, `{"model":"m","tools":[{"name":"x", "type":"function"}],"input":"hi"}`))
}

func TestResponsesAffinityAdditionalToolsPrefix(t *testing.T) {
	const tool = `{"type":"additional_tools","tools":[{"type":"function","name":"lookup"}]}`
	const prefix = `{"model":"m","input":[` + tool + `,{"role":"developer","content":"rules"},{"role":"user","content":"hello"}`
	const first = prefix + `]}`
	derive := func(body string) responsesSession {
		return stageResponsesSession(responsesAffinityContext(7), []byte(body))
	}
	want := derive(first)
	require.NotEmpty(t, want.scoped)
	require.Equal(t, want, derive(strings.Replace(first, `"type":"additional_tools"`, `"role":"developer","type":"additional_tools"`, 1)))
	require.Equal(t, want, derive(strings.Replace(first, `"type":"function","name":"lookup"`, `"name":"lookup", "type":"function"`, 1)))
	require.Equal(t, want, derive(prefix+`,`+strings.Replace(tool, "lookup", "later", 1)+`]}`))
	for _, field := range []string{"lookup", "rules"} {
		changed := derive(strings.Replace(first, field, "changed", 1))
		require.NotEqual(t, want.scoped, changed.scoped, field)
	}
	other := derive(strings.Replace(first, "hello", "another question", 1))
	require.NotEqual(t, want.scoped, other.scoped)
}

func TestResponsesAffinityToolLoop(t *testing.T) {
	const start = `{"model":"gpt-5.4","input":[{"role":"system","content":"rules"},{"role":"user","content":"check"}`
	const first = start + `]}`
	const next = start + `,{"type":"function_call","name":"lookup","call_id":"call_1","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"done"},{"role":"developer","content":"dynamic reminder"},{"role":"user","content":"next"}]}`
	groupID := int64(15)
	accounts := []domain.Account{
		{ID: 1, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}},
		{ID: 2, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID}, Priority: 100, Credentials: map[string]any{"auth_mode": "siwc"}},
	}
	t.Cleanup(scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest)
	for _, advanced := range []bool{false, true} {
		scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
		svc := newOpenAICompactionSchedulerTestService(accounts, advanced)
		c := responsesAffinityContext(7)
		hash, _ := svc.GenerateResponsesSessionHashForRequest(c, &groupID, []byte(first))
		require.NoError(t, svc.BindStickySession(c.Request.Context(), &groupID, hash, 2))
		svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), &groupID, hash)

		c = responsesAffinityContext(7)
		key, _ := svc.GenerateResponsesSessionHashForRequest(c, &groupID, []byte(next))
		ctx := c.Request.Context()
		require.Equal(t, hash, key)
		// 低优先级 SIWC 应被复用，失败排除后必须能换到普通 OAuth。
		for _, excluded := range []map[int64]struct{}{nil, {2: {}}} {
			selection, decision, err := svc.SelectAccountWithScheduler(ctx, &groupID, "", key, "gpt-5.4", excluded, domain.OpenAIUpstreamTransportHTTPSSE, false)
			require.NoError(t, err)
			require.NotNil(t, selection)
			if selection.ReleaseFunc != nil {
				selection.ReleaseFunc()
			}
			require.Equal(t, excluded == nil, decision.StickySessionHit, "advanced=%t", advanced)
			require.Equal(t, excluded == nil, selection.Account.IsOpenAISIWC(), "advanced=%t", advanced)
		}
		svc.ReleaseOpenAIContentSessionRequest(ctx, &groupID, key)
	}
}

func TestResponsesAffinityDeepToolSchema(t *testing.T) {
	// 深层工具描述会越过流式规范化的重扫预算，仍须保留稳定的首轮身份。
	schema := `{"type":"string","description":"` + strings.Repeat("x", 16<<10) + `"}`
	for range 5 {
		schema = `{"type":"object","properties":{"field":` + schema + `}}`
	}
	svc := &OpenAIGatewayService{}
	hash := func(params string) string {
		body := []byte(`{"model":"m","input":"hi","tools":[{"type":"function","name":"lookup","parameters":` + params + `}]}`)
		key, _ := svc.GenerateResponsesSessionHashForRequest(responsesAffinityContext(1), nil, body)
		return key
	}
	want := hash(schema)
	require.NotEmpty(t, want)
	require.Equal(t, want, hash(strings.ReplaceAll(schema, `":`, `": `)))
	require.NotEqual(t, want, hash(strings.Replace(schema, "field", "other", 1)))
}

func TestResponsesAffinityNoSharedModelBinding(t *testing.T) {
	svc := &OpenAIGatewayService{}
	for _, raw := range []string{
		`{"model":"m"}`, `{"model":"m","input":"   "}`, `{"model":"m","input":[]}`,
		`{"model":"m","input":{"type":"function_call_output","call_id":"abc","output":"hello"}}`,
		`{"model":"m","input":[{"type":"function_call_output","call_id":"abc","output":"hello"}]}`,
		`{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":""}]}]}`,
	} {
		key, source := svc.GenerateResponsesSessionHashForRequest(responsesAffinityContext(1), nil, []byte(raw))
		require.Empty(t, key, raw)
		require.Equal(t, "none", source)
	}
}

func TestResponsesAffinityClientThread(t *testing.T) {
	svc := &OpenAIGatewayService{}
	first := responsesAffinityContext(1)
	first.Request.Header.Set("thread-id", "thread")
	want, _ := svc.GenerateResponsesSessionHashForRequest(first, nil, []byte(`{"model":"m","input":"hi"}`))
	require.NotEmpty(t, want)
	for _, raw := range []string{
		`{"model":"m","client_metadata":{"thread_id":"thread"},"input":"other"}`,
		`{"model":"m","client_metadata":{"x-codex-turn-metadata":"{\"thread_id\":\"thread\",\"turn_id\":\"b\"}"},"input":"other"}`,
	} {
		got, _ := svc.GenerateResponsesSessionHashForRequest(responsesAffinityContext(1), nil, []byte(raw))
		require.Equal(t, want, got)
	}
}

func TestSIWCResponsesPreserveInstructions(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, instructions := range []string{"", "caller instructions"} {
			svc, account, upstream := siwcForwardFixture(passthrough)
			c := responsesAffinityContext(7)
			body := []byte(`{"model":"gpt-5.4-codex","stream":false,"input":"hello","instructions":"` + instructions + `"}`)
			_, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.Equal(t, instructions, gjson.GetBytes(upstream.LastBody, "instructions").Str, "passthrough=%t", passthrough)
		}
	}
}

func TestResponsesAffinityDoesNotAuthorizeContinuation(t *testing.T) {
	svc := &OpenAIGatewayService{}
	for _, body := range []string{
		`{"model":"m","input":"hi"}`,
		`{"model":"m","prompt_cache_key":"shared","input":"hi"}`,
		`{"model":"m","metadata":{"session_id":"meta"},"input":"hi"}`,
	} {
		c := responsesAffinityContext(1)
		hash, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, []byte(body))
		require.NotEmpty(t, hash)
		require.Empty(t, httpWSSessionIdentity(c, []byte(body)))
	}
}

func TestResponsesAffinityTrackingSurvivesForwarding(t *testing.T) {
	scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
	defer scheduler.ResetOpenAIAdvancedSchedulerSettingCacheForTest()
	svc := &OpenAIGatewayService{rateLimitService: nilcontract.Normalize[GatewayRateLimitPolicy](newOpenAIAdvancedSchedulerRateLimitService("", "", "", "true"))}
	groupID := int64(42)
	c := responsesAffinityContext(1)
	raw := []byte(`{"model":"m","input":"hello"}`)
	hash, source := svc.GenerateResponsesSessionHashForRequest(c, &groupID, raw)
	require.Equal(t, "content", source)
	before := scheduler.OpenAISessionHashMetadataFromContext(c.Request.Context())
	require.True(t, before.ContentRequestTracked)
	// 构造上游 turn state 时可能已由 OAuth 填充另一把 key。
	require.NotEmpty(t, openAIHTTPTurnStateSessionHash(c, 5, []byte(`{"prompt_cache_key":"outbound"}`)))
	require.Equal(t, before, scheduler.OpenAISessionHashMetadataFromContext(c.Request.Context()))
	second := responsesAffinityContext(1)
	next, _ := svc.GenerateResponsesSessionHashForRequest(second, &groupID, []byte(`{"model":"m","input":[{"role":"user","content":"hello"}]}`))
	require.Equal(t, hash, next)
	require.True(t, openAIContentSessionRequestConcurrent(second.Request.Context()))
	svc.ReleaseOpenAIContentSessionRequest(second.Request.Context(), &groupID, next)
	svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), &groupID, hash)
	third := responsesAffinityContext(1)
	last, _ := svc.GenerateResponsesSessionHashForRequest(third, &groupID, raw)
	require.False(t, openAIContentSessionRequestConcurrent(third.Request.Context()))
	svc.ReleaseOpenAIContentSessionRequest(third.Request.Context(), &groupID, last)
}

func BenchmarkCacheFirstImage(b *testing.B) {
	body := []byte(`{"model":"gpt-5.4","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/jpeg;base64,` + strings.Repeat("A", 1<<20) + `"}]}]}`)
	b.Run("Responses", func(b *testing.B) {
		c := responsesAffinityContext(7)
		svc := &OpenAIGatewayService{}
		openAIRequestBodyFieldView(c, body, "model")
		req := c.Request
		b.ReportAllocs()
		for b.Loop() {
			c.Request = req
			svc.GenerateResponsesSessionHashForRequest(c, nil, body)
		}
	})
	b.Run("Chat", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			deriveCompatPromptCacheKeyFromResponsesBody(nil, nil, body)
		}
	})
}

func BenchmarkResponsesAffinity(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"short", 64}, {"1MiB", 1 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			c := responsesAffinityContext(7)
			svc := &OpenAIGatewayService{}
			body := []byte(`{"model":"m","input":[{"role":"user","content":"hi"},{"role":"assistant","content":"` + strings.Repeat("x", tc.size) + `"}]}`)
			// 校验阶段已有请求体索引，只计从索引读取到 SIWC 复用摘要的成本。
			openAIRequestBodyFieldView(c, body, "model")
			req := c.Request
			b.ReportAllocs()
			for b.Loop() {
				c.Request = req
				svc.GenerateResponsesSessionHashForRequest(c, nil, body)
				siwcResponsesAffinity(c, body)
			}
		})
	}
}

func TestResponsesHeaderDoesNotOverrideExplicitEmptyKeyWithMetadata(t *testing.T) {
	c := responsesAffinityContext(7)
	c.Request.Header.Set("X-Session-ID", "explicit-session")
	SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
	body := []byte(`{"model":"gpt-5.4","input":"hello","metadata":{"session_id":"meta"},"prompt_cache_key":""}`)
	svc, _, upstream := siwcForwardFixture(false)
	_, err := svc.Forward(context.Background(), c, instructionsEchoOAuthAccount(false), body)
	require.NoError(t, err)
	require.Empty(t, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Str)
}

func TestSIWCResponsesSessionAcrossTransports(t *testing.T) {
	forward := func(keyID, accountID int64, header, body string, passthrough bool) string {
		t.Helper()
		svc, account, upstream := siwcForwardFixture(passthrough)
		account.ID = accountID
		c := responsesAffinityContext(keyID)
		if header != "" {
			c.Request.Header.Set(header, "dev-session")
		}
		raw := []byte(body)
		hash, source := svc.GenerateResponsesSessionHashForRequest(c, nil, raw)
		defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, hash)
		_, err := svc.Forward(context.Background(), c, account, raw)
		require.NoError(t, err)
		require.Equal(t, gjson.GetBytes(raw, "prompt_cache_key").Str, gjson.GetBytes(upstream.LastBody, "prompt_cache_key").Str)
		require.False(t, gjson.GetBytes(upstream.LastBody, "client_metadata").Exists())
		got := upstream.LastReq.Header.Get("session_id")
		c = responsesAffinityContext(keyID)
		if header != "" {
			c.Request.Header.Set(header, "dev-session")
		}
		SetOpenAIClientTransport(c, OpenAIClientTransportWS)
		wsHash, _ := svc.GenerateResponsesSessionHashForRequest(c, nil, raw)
		defer svc.ReleaseOpenAIContentSessionRequest(c.Request.Context(), nil, wsHash)
		require.Equal(t, hash, wsHash)
		headers, _, err := svc.buildOpenAIWSHeaders(context.Background(), c, account, "fixture-token",
			domain.OpenAIWSProtocolDecision{Transport: domain.OpenAIUpstreamTransportResponsesWebsocketV2}, false, "", "",
			gjson.GetBytes(raw, "prompt_cache_key").Str, "gpt-5.4", "")
		require.NoError(t, err)
		applyOpenAICodexSemanticRequestHeaders(headers, c, account, upstream.LastBody)
		_, headers, err = svc.prepareOpenAIWSProof(context.Background(), account, "wss://api.openai.com/v1/responses", headers)
		require.NoError(t, err)
		if source == "content" || source == "prompt_cache_key" {
			require.Empty(t, headers.Get("session_id"))
		} else {
			require.Equal(t, got, headers.Get("session_id"))
		}
		return got
	}
	const plain = `{"model":"gpt-5.4","input":"hi"}`
	const keyed = `{"model":"gpt-5.4","input":"second","prompt_cache_key":"shared"}`
	const threaded = `{"model":"gpt-5.4","input":"hi","client_metadata":{"thread_id":"thread"}}`
	first := forward(1, 10, "session-id", plain, false)
	require.NotEmpty(t, first)
	require.NotEqual(t, "dev-session", first)
	require.Equal(t, first, forward(1, 10, "X-Session-ID", keyed, true))
	require.NotEqual(t, first, forward(2, 10, "session_id", plain, false))
	require.NotEqual(t, first, forward(1, 11, "session_id", plain, false))
	require.NotEmpty(t, forward(1, 10, "", keyed, false))
	require.NotEmpty(t, forward(1, 10, "", threaded, false))
	require.NotEmpty(t, forward(1, 10, "", plain, false))
}
