package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func resetSIWCCapabilityStoreForTest(t *testing.T) {
	t.Helper()
	siwcCapabilityStore.Lock()
	siwcCapabilityStore.entries = make(map[siwcCapabilityKey]siwcCapabilityEntry)
	siwcCapabilityStore.version = 0
	siwcCapabilityStore.Unlock()
}

func TestExtractSIWCCapabilitiesScopesKnownRequestFields(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","max_tool_calls":3,"tools":[{"type":"image_generation"},{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"x":{"type":"string"}}}}],"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,opaque"}]},{"type":"function_call","arguments":"{\"type\":\"input_file\"}"}]}`)
	mask := ExtractSIWCCapabilities(body)
	require.NotZero(t, mask&SIWCCapabilityMaxToolCalls)
	require.NotZero(t, mask&SIWCCapabilityHostedTools)
	require.NotZero(t, mask&SIWCCapabilityMultimodal)
	require.Zero(t, mask&SIWCCapabilityUnsupportedInput)
}

func TestSIWCCapabilityCacheUsesCredentialAndModelKey(t *testing.T) {
	account := &domain.Account{ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "r1"}}
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`))
	putSIWCCapabilities(siwcCapabilityKey{42, "gpt-5.4", "http", siwcCredentialHash(account)}, SIWCCapabilityHostedTools)
	require.True(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", false))
	account.Credentials["refresh_token"] = "r2"
	require.False(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", false))
}

func TestSIWCCapabilityVetoUsesCompactTransportKey(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 44, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "compact"}}
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,opaque"}]}]}`))
	putSIWCCapabilities(siwcCapabilityKey{account.ID, "gpt-5.4", "compact", siwcCredentialHash(account)}, SIWCCapabilityMultimodal)
	require.True(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", true))
	require.False(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", false))
}

func TestSIWCCapabilityTransportUsesCanonicalPlanMask(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 45, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "canonical"}}
	body := []byte(`{"model":"gpt-5.4","max_tool_calls":2,"input":[{"type":"agent_message","content":"hello"}]}`)
	ctx := WithSIWCCapabilityRequirements(context.Background(), body)
	ctx = WithSIWCCapabilityTransport(ctx, "http_sse")
	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	putSIWCCapabilities(key, SIWCCapabilityMaxToolCalls|SIWCCapabilityUnsupportedInput)
	require.False(t, siwcCapabilityVetoed(ctx, account, "gpt-5.4", false))

	canonical := canonicalSIWCCapabilityBody(body, "http", siwcRequestOptions{})
	require.Zero(t, ExtractSIWCCapabilities(canonical)&SIWCCapabilityMaxToolCalls)
	require.Zero(t, ExtractSIWCCapabilities(canonical)&SIWCCapabilityUnsupportedInput)
}

func TestSIWCCapabilityPlanSharedOnlyForEquivalentCandidates(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	body := []byte(`{"model":"gpt-5.4","input":[{"type":"agent_message","encrypted_content":"fixture"}]}`)
	ctx := WithSIWCCapabilityRequirements(t.Context(), body)
	req, ok := ctx.Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	require.True(t, ok)
	for i := range 3 {
		_, a, _ := siwcForwardFixture(false)
		a.ID += int64(i)
		a.Extra[siwcAgentPlaintextCompatExtraKey] = i == 2
		require.False(t, siwcCapabilityVetoed(ctx, a, "gpt-5.4", false))
		key := siwcCapabilityKey{a.ID, "gpt-5.4", "http", siwcCredentialHash(a)}
		putSIWCCapabilities(key, SIWCCapabilityUnsupportedInput)
		require.Equal(t, i != 2, siwcCapabilityVetoed(ctx, a, "gpt-5.4", false))
		if i < 2 {
			require.Len(t, req.cache.masks, 1)
		}
	}
	require.Len(t, req.cache.masks, 2)
	ws, ok := WithSIWCCapabilityTransport(ctx, "ws").Value(siwcCapabilityContextKey{}).(siwcCapabilityRequest)
	require.True(t, ok)
	require.Equal(t, "any", req.transport)
	require.Zero(t, ws.canonicalMask(ws.transport, siwcRequestOptions{agentPlaintextCompat: true}))
	require.Len(t, req.cache.masks, 3)
}

func TestCanonicalSIWCTransportAcceptsHTTPSSE(t *testing.T) {
	require.Equal(t, "http", canonicalSIWCTransport("http_sse"))
}

func TestSIWCCapabilityAnyTransportIgnoresCodexPrewarm(t *testing.T) {
	account := &domain.Account{
		Platform:    domain.PlatformOpenAI,
		Type:        domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": "siwc"},
		Extra:       map[string]any{domain.CodexPrewarmContinuationExtraKey: true},
	}
	require.True(t, account.IsOpenAISIWC())
	require.Equal(t, "http", siwcCapabilityTransportForAccount("any", false))
}

func TestClassifySIWCRejectionKeepsSingleCapabilityEvidence(t *testing.T) {
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc"}}
	rejection := classifySIWCRejection(account, http.StatusBadRequest, []byte(`{"error":{"code":"subscription_sharing_unsupported_capability","param":"max_tool_calls","message":"private"}}`))
	require.NotNil(t, rejection)
	require.Equal(t, SIWCCapabilityMaxToolCalls, rejection.evidence)
	unknown := classifySIWCRejection(account, http.StatusBadRequest, []byte(`{"error":{"code":"subscription_sharing_unsupported_capability","message":"private"}}`))
	require.NotNil(t, unknown)
	require.Zero(t, unknown.evidence)
}

func TestClearSIWCCapabilitySuccessRemovesOnlySentMask(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, engine := gin.CreateTestContext(httptest.NewRecorder())
	require.NotNil(t, engine)
	account := &domain.Account{ID: 43, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc"}}
	c.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request = c.Request.WithContext(WithSIWCCapabilityRequirements(c.Request.Context(), []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`)))
	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	putSIWCCapabilities(key, SIWCCapabilityHostedTools|SIWCCapabilityMultimodal)
	WithSIWCCapabilityDispatch(c, account, []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`), "http")
	ClearSIWCCapabilitySuccess(c, account)
	mask, ok := getSIWCCapabilities(key)
	require.True(t, ok)
	require.Equal(t, SIWCCapabilityMultimodal, mask)
}

func TestExtractSIWCCapabilitiesSupportsSingleInputAndChatText(t *testing.T) {
	textOnly := []byte(`{"model":"gpt-5.4","input":{"role":"user","content":"plain text"},"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
	require.Zero(t, ExtractSIWCCapabilities(textOnly))

	additionalTools := []byte(`{"model":"gpt-5.4","input":{"type":"additional_tools","tools":[{"type":"image_generation"}]}}`)
	require.Equal(t, SIWCCapabilityHostedTools, ExtractSIWCCapabilities(additionalTools))

	compactionTrigger := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":"compact"},{"type":"compaction_trigger"}]}`)
	require.Zero(t, ExtractSIWCCapabilities(compactionTrigger)&SIWCCapabilityUnsupportedInput)
}

func TestExtractSIWCCapabilitiesScansPastLegacyItemLimit(t *testing.T) {
	items := make([]string, 0, 4100)
	for i := 0; i < 4097; i++ {
		items = append(items, "{\"type\":\"message\",\"role\":\"user\",\"content\":\"plain text\"}")
	}
	items = append(items, "{\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_image\",\"image_url\":\"data:image/png;base64,AA==\"}]}")
	body := []byte("{\"model\":\"gpt-5.4\",\"input\":[" + strings.Join(items, ",") + "]}")

	require.NotZero(t, ExtractSIWCCapabilities(body)&SIWCCapabilityMultimodal)
}

func TestExtractSIWCCapabilitiesScansPastLegacyContentLimit(t *testing.T) {
	parts := make([]string, 0, 520)
	for i := 0; i < 513; i++ {
		parts = append(parts, "{\"type\":\"text\",\"text\":\"plain text\"}")
	}
	parts = append(parts, "{\"type\":\"input_image\",\"image_url\":\"data:image/png;base64,AA==\"}")
	body := []byte("{\"model\":\"gpt-5.4\",\"input\":[{\"type\":\"message\",\"role\":\"user\",\"content\":[" + strings.Join(parts, ",") + "]}]}")

	require.NotZero(t, ExtractSIWCCapabilities(body)&SIWCCapabilityMultimodal)
}

func TestExtractSIWCCapabilitiesRejectsUnsupportedAudioAndVideo(t *testing.T) {
	for _, typ := range []string{"input_audio", "input_video"} {
		body := []byte(`{"model":"gpt-5.4","input":[{"type":"` + typ + `"}]}`)
		mask := ExtractSIWCCapabilities(body)
		require.NotZero(t, mask&SIWCCapabilityUnsupportedInput, typ)
		require.Zero(t, mask&SIWCCapabilityMultimodal, typ)
	}
}

func TestExtractSIWCCapabilitiesSupportsAnthropicMessagesBlocks(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":[{"type":"text","text":"look"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"opaque"}},{"type":"tool_result","tool_use_id":"call-1","content":[{"type":"text","text":"` + strings.Repeat("tool output ", 600) + `"}]}]},{"role":"assistant","content":[{"type":"tool_use","id":"call-1","name":"lookup","input":{"type":"input_file","data":"opaque"}}]}]}`)
	mask := ExtractSIWCCapabilities(body)
	require.Equal(t, SIWCCapabilityImage, mask)
}

func TestExtractSIWCCapabilitiesAnthropicToolBlocksDoNotInspectNestedTypes(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","messages":[{"role":"assistant","content":[{"type":"tool_use","name":"lookup","input":{"type":"unknown_nested_type"}},{"type":"tool_result","content":[{"type":"unknown_nested_type"}]}]}]}`)
	require.Zero(t, ExtractSIWCCapabilities(body))
}

func TestExtractSIWCCapabilitiesAnthropicDocumentAndResponsesDocumentSemantics(t *testing.T) {
	anthropic := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"opaque"}}]}]}`)
	require.Equal(t, SIWCCapabilityFile, ExtractSIWCCapabilities(anthropic))

	responses := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"document","source":{"type":"base64","data":"opaque"}}]}]}`)
	require.Equal(t, SIWCCapabilityUnsupportedInput, ExtractSIWCCapabilities(responses))
}

func TestExtractSIWCCapabilitiesDoesNotAssumeStandaloneToolTypes(t *testing.T) {
	for _, typ := range []string{"programmatic_tool_calling", "apply_patch"} {
		body := []byte(`{"model":"gpt-5.4","tools":[{"type":"` + typ + `"}]}`)
		require.Equal(t, SIWCCapabilityHostedTools, ExtractSIWCCapabilities(body), typ)
	}
	allowedCallers := []byte(`{"model":"gpt-5.4","tools":[{"type":"function","name":"apply_patch","allowed_callers":["model"]}]}`)
	require.Zero(t, ExtractSIWCCapabilities(allowedCallers))
}

func TestSIWCCapabilityDispatchUsesFinalWireMaskAfterNormalization(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 707, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "dispatch"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	original := []byte(`{"model":"gpt-5.4","max_tool_calls":2}`)
	c.Request = c.Request.WithContext(WithSIWCCapabilityRequirements(c.Request.Context(), original))
	wire, err := normalizeOpenAISIWCFields(original, false, false)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(wire, "max_tool_calls").Exists())
	WithSIWCCapabilityDispatch(c, account, wire, "http")
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityMaxToolCalls)

	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	_, ok := getSIWCCapabilities(key)
	require.False(t, ok)

	putSIWCCapabilities(key, SIWCCapabilityMaxToolCalls)
	WithSIWCCapabilityDispatch(c, account, wire, "http")
	ClearSIWCCapabilitySuccess(c, account)
	mask, ok := getSIWCCapabilities(key)
	require.True(t, ok)
	require.Equal(t, SIWCCapabilityMaxToolCalls, mask)
}

func TestSIWCCapabilityDispatchDoesNotClearNormalizedAgentMessage(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 708, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "agent"}}
	original := []byte(`{"model":"gpt-5.4","input":[{"type":"agent_message","id":"msg_agent","author":"/root/a","recipient":"/root/b","role":"user","content":"hello"}]}`)
	plan, err := prepareSIWCRequestPlan(original, siwcTransportHTTP, false, nil)
	require.NoError(t, err)
	require.Equal(t, "message", gjson.GetBytes(plan.body, "input.0.type").String())
	require.Zero(t, ExtractSIWCCapabilities(plan.body)&SIWCCapabilityUnsupportedInput)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request = c.Request.WithContext(WithSIWCCapabilityRequirements(c.Request.Context(), original))
	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	putSIWCCapabilities(key, SIWCCapabilityUnsupportedInput)
	WithSIWCCapabilityDispatch(c, account, plan.body, "http")
	ClearSIWCCapabilitySuccess(c, account)
	mask, ok := getSIWCCapabilities(key)
	require.True(t, ok)
	require.Equal(t, SIWCCapabilityUnsupportedInput, mask)
}

func TestSIWCCapabilityDispatchLearnsCapabilitiesPresentOnlyOnWire(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 709, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "wire"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	plain := []byte(`{"model":"gpt-5.4","input":"hello"}`)
	c.Request = c.Request.WithContext(WithSIWCCapabilityRequirements(c.Request.Context(), plain))
	wire := []byte(`{"model":"gpt-5.4","tools":[{"type":"web_search"}],"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,opaque"}]}]}`)
	WithSIWCCapabilityDispatch(c, account, wire, "http")
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityHostedTools)
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityImage)
	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	mask, ok := getSIWCCapabilities(key)
	require.True(t, ok)
	require.Equal(t, SIWCCapabilityHostedTools|SIWCCapabilityImage, mask)
}

func TestSIWCCapabilityForwardSuccessClearsOnlyFinalWireMask(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%v/stream=%v", passthrough, stream), func(t *testing.T) {
				resetSIWCCapabilityStoreForTest(t)
				svc, account, upstream := siwcForwardFixture(passthrough)
				body := []byte(fmt.Sprintf(`{"model":"gpt-5.4","stream":%v,"max_tool_calls":2,"input":[{"type":"agent_message","content":"hello"},{"type":"input_image","image_url":"data:image/png;base64,fixture"}]}`, stream))
				key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
				putSIWCCapabilities(key, SIWCCapabilityMaxToolCalls|SIWCCapabilityUnsupportedInput|SIWCCapabilityMultimodal)
				c, _ := newOpenAIImageGenerationControlTestContext(true, "codex_cli_rs/0.98.0")
				c.Request = c.Request.WithContext(WithSIWCCapabilityRequirements(c.Request.Context(), body))
				_, err := svc.Forward(t.Context(), c, account, body)
				require.NoError(t, err)
				require.Len(t, upstream.Requests, 1)
				require.False(t, gjson.GetBytes(upstream.LastBody, "max_tool_calls").Exists())
				require.False(t, gjson.GetBytes(upstream.LastBody, `input.#(type=="agent_message")`).Exists())
				mask, ok := getSIWCCapabilities(key)
				require.True(t, ok)
				// 图片成功只能清除图片，未发送的文件仍保留负缓存。
				require.Equal(t, SIWCCapabilityMaxToolCalls|SIWCCapabilityUnsupportedInput|SIWCCapabilityFile, mask)
			})
		}
	}
}

func TestExtractSIWCCapabilitiesKeepsResponsesInputSemantics(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","input":[{"type":"message","role":"user","content":[{"type":"image","source":{"type":"base64","data":"opaque"}}]}]}`)
	require.Equal(t, SIWCCapabilityUnsupportedInput, ExtractSIWCCapabilities(body))
}

func TestExtractSIWCCapabilitiesDoesNotScanSchemasOrArguments(t *testing.T) {
	body := []byte(`{"model":"gpt-5.4","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"x":{"type":"unknown_nested_type"}}}}],"input":[{"type":"function_call","arguments":"{\"type\":\"input_file\"}"}]}`)
	require.Zero(t, ExtractSIWCCapabilities(body)&SIWCCapabilityUnsupportedInput)
	require.Zero(t, ExtractSIWCCapabilities(body)&SIWCCapabilityMultimodal)
}

func TestSIWCMixedImageAndWebSearchLearnsOnlyHostedToolsEvidence(t *testing.T) {
	account := &domain.Account{ID: 705, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "mixed"}}
	body := []byte(`{"model":"gpt-5.4","tools":[{"type":"web_search_preview"}],"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,opaque"}]}]}`)
	mask := ExtractSIWCCapabilities(body)
	require.NotZero(t, mask&SIWCCapabilityHostedTools)
	require.NotZero(t, mask&SIWCCapabilityMultimodal)

	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	WithSIWCCapabilityDispatch(c, account, body, "http")
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityHostedTools)
	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	learned, ok := getSIWCCapabilities(key)
	require.True(t, ok)
	require.Equal(t, SIWCCapabilityHostedTools, learned)
}

func TestSIWCCapabilityLearningRequiresDispatchAndSingleEvidence(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 701, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "learn"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityHostedTools)
	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	_, ok := getSIWCCapabilities(key)
	require.False(t, ok)

	c.Request = c.Request.WithContext(WithSIWCCapabilityRequirements(c.Request.Context(), []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`)))
	WithSIWCCapabilityDispatch(c, account, []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`), "http")
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityHostedTools|SIWCCapabilityImage)
	_, ok = getSIWCCapabilities(key)
	require.False(t, ok)
}

func TestSIWCCapabilityLateSuccessDoesNotClearNewFailure(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 702, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "versioned"}}
	body := []byte(`{"model":"gpt-5.4","tools":[{"type":"image_generation"}]}`)
	c1, _ := gin.CreateTestContext(httptest.NewRecorder())
	c1.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	WithSIWCCapabilityDispatch(c1, account, body, "http")
	first, _ := c1.Get(siwcCapabilityDispatchKey)
	learnSIWCCapabilityEvidence(c1, account, SIWCCapabilityHostedTools)

	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request, _ = http.NewRequest(http.MethodPost, "/v1/responses", nil)
	WithSIWCCapabilityDispatch(c2, account, body, "http")
	learnSIWCCapabilityEvidence(c2, account, SIWCCapabilityHostedTools)
	c1.Set(siwcCapabilityDispatchKey, first)
	ClearSIWCCapabilitySuccess(c1, account)

	key := siwcCapabilityKey{account.ID, "gpt-5.4", "http", siwcCredentialHash(account)}
	mask, ok := getSIWCCapabilities(key)
	require.True(t, ok)
	require.Equal(t, SIWCCapabilityHostedTools, mask)
}

func TestSIWCCapabilityCacheEvictsExpiredBeforeCapacity(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	key := siwcCapabilityKey{703, "gpt-5.4", "http", "expired"}
	siwcCapabilityStore.Lock()
	siwcCapabilityStore.entries[key] = siwcCapabilityEntry{mask: SIWCCapabilityHostedTools, expiresAt: time.Now().Add(-time.Second), touchedAt: time.Now().Add(-time.Hour), version: 1}
	siwcCapabilityStore.Unlock()
	putSIWCCapabilities(siwcCapabilityKey{704, "gpt-5.4", "http", strconv.Itoa(704)}, SIWCCapabilityHostedTools)
	_, ok := getSIWCCapabilities(key)
	require.False(t, ok)
}

func TestSIWCCapabilityDispatchKeepsActualModelAndRejectsForeignSnapshot(t *testing.T) {
	resetSIWCCapabilityStoreForTest(t)
	account := &domain.Account{ID: 706, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Credentials: map[string]any{
		"auth_mode": "siwc", "model_mapping": map[string]any{"public": "upstream-a", "upstream-a": "upstream-b"},
	}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	WithSIWCCapabilityDispatch(c, account, []byte(`{"model":"upstream-a","tools":[{"type":"web_search"}]}`), "http")
	value, exists := c.Get(siwcCapabilityDispatchKey)
	require.True(t, exists)
	dispatch, ok := value.(siwcCapabilityDispatch)
	require.True(t, ok)
	require.Equal(t, "upstream-a", dispatch.model)
	learnSIWCCapabilityEvidence(c, account, SIWCCapabilityHostedTools)
	ctx := WithSIWCCapabilityRequirements(context.Background(), []byte(`{"model":"public","tools":[{"type":"web_search"}]}`))
	require.True(t, siwcCapabilityVetoed(ctx, account, "public", false))
	foreign := *account
	foreign.ID++
	learnSIWCCapabilityEvidence(c, &foreign, SIWCCapabilityHostedTools)
	_, exists = getSIWCCapabilities(siwcCapabilityKey{foreign.ID, "upstream-a", "http", siwcCredentialHash(&foreign)})
	require.False(t, exists)
	c.Set(siwcCapabilityDispatchKey, "invalid snapshot")
	learnSIWCCapabilityEvidence(c, &foreign, SIWCCapabilityHostedTools)
	_, exists = getSIWCCapabilities(siwcCapabilityKey{foreign.ID, "upstream-a", "http", siwcCredentialHash(&foreign)})
	require.False(t, exists)
}

func TestSIWCCapabilityConflictingEvidenceIsNotLearned(t *testing.T) {
	require.Zero(t, inferSIWCCapabilityEvidence([]byte(`{"error":{"param":"tools","message":"input_image is unsupported"}}`)))
	require.Zero(t, inferSIWCCapabilityEvidence([]byte(`{"error":{"message":"This computer request cannot be completed"}}`)))
}
