package accounts

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQualityProbeModelOptionsAndDefaultEffort(t *testing.T) {
	store := &inspectionSettingRepoStub{values: map[string]string{}}
	svc := NewAccountQualityMonitoringService(nil, store, nil, nil, nil, nil)
	ctx := context.Background()
	settings := DefaultAccountQualitySettings()
	require.Equal(t, "medium", settings.Effort)
	settings.Model, settings.Effort = "  custom/probe  ", " DEFAULT "
	_, err := svc.UpdateSettings(ctx, &settings)
	require.NoError(t, err)
	overview, err := svc.GetOverview(ctx, AccountInspectionListFilter{})
	require.NoError(t, err)
	require.Equal(t, "default", overview.Settings.Effort)
	require.Equal(t, "custom/probe", overview.Settings.Model)
	payload, err := json.Marshal(overview)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"probe_platforms":`)
	platforms := make(map[string]QualityProbePlatform)
	for _, p := range overview.ProbePlatforms {
		require.NotContains(t, platforms, p.Platform)
		platforms[p.Platform] = p
		require.NotNil(t, p.Models)
		for _, id := range p.Models {
			require.NotContains(t, id, "-image")
			if p.Platform == domain.PlatformAntigravity {
				require.True(t, strings.HasPrefix(id, "gemini-"))
			}
		}
	}
	require.Contains(t, platforms[domain.PlatformOpenAI].Models, openai.DefaultTestModel)
	require.True(t, platforms[domain.PlatformOpenAI].OAuth)
	require.True(t, platforms[domain.PlatformGemini].SupportsEffort)
	require.False(t, platforms[domain.PlatformKimi].SupportsEffort)
	require.False(t, platforms[domain.PlatformAntigravity].OAuth)
	require.Contains(t, platforms, domain.PlatformOllamaCloud)
	require.Empty(t, platforms[domain.PlatformOllamaCloud].Models)
	require.NotContains(t, platforms, domain.PlatformAnthropic)
	require.NotContains(t, platforms, domain.PlatformGrok)
}

func qualityTextProbeSupported(account *domain.Account, model string) bool {
	_, _, ok := qualityTextProbeModel(account, model)
	return ok
}

func TestQualityTextProbeSupported(t *testing.T) {
	require.False(t, qualityTextProbeSupported(nil, ""))
	for _, tc := range []struct {
		platform, kind, model string
		want                  bool
	}{
		{domain.PlatformOpenAI, domain.AccountTypeOAuth, "", true},
		{domain.PlatformOpenAI, domain.AccountTypeSetupToken, "", true},
		{domain.PlatformOpenAI, domain.AccountTypeAPIKey, "chat", true},
		{domain.PlatformOpenAI, domain.AccountTypeServiceAccount, "", false},
		{domain.PlatformOpenAI, domain.AccountTypeAPIKey, "gpt-image-2", false},
		{domain.PlatformOpenAI, domain.AccountTypeAPIKey, "text-embedding-3-small", false},
		{domain.PlatformOpenAI, domain.AccountTypeAPIKey, "tts-1", false},
		{domain.PlatformGemini, domain.AccountTypeOAuth, "", true},
		{domain.PlatformGemini, domain.AccountTypeAPIKey, "gemini-3-flash", true},
		{domain.PlatformGemini, domain.AccountTypeServiceAccount, "", true},
		{domain.PlatformGemini, domain.AccountTypeSetupToken, "", false},
		{domain.PlatformGemini, domain.AccountTypeAPIKey, "models/gemini-3-pro-image", false},
		{domain.PlatformGemini, domain.AccountTypeAPIKey, "gemini-2.5-flash-preview-tts", false},
		{domain.PlatformGemini, domain.AccountTypeAPIKey, "gemini-embedding-001", false},
		{domain.PlatformAntigravity, domain.AccountTypeAPIKey, "gemini-3-flash", true},
		{domain.PlatformAntigravity, domain.AccountTypeAPIKey, "claude-sonnet-4-6", false},
		{domain.PlatformAntigravity, domain.AccountTypeOAuth, "gemini-3-flash", false},
		{domain.PlatformKimi, domain.AccountTypeAPIKey, "", true},
		{domain.PlatformZhipu, domain.AccountTypeAPIKey, "", true},
		{domain.PlatformDeepseek, domain.AccountTypeAPIKey, "", true},
		{domain.PlatformMiniMax, domain.AccountTypeAPIKey, "", true},
		{domain.PlatformDeepseek, domain.AccountTypeOAuth, "", false},
		{domain.PlatformOllamaCloud, domain.AccountTypeAPIKey, "", false},
		{domain.PlatformAnthropic, domain.AccountTypeOAuth, "", false},
		{domain.PlatformTypeSafe, domain.AccountTypeAPIKey, "", false},
		{domain.PlatformGrok, domain.AccountTypeAPIKey, "", false},
		{domain.PlatformOpenCodeGo, domain.AccountTypeAPIKey, "", false},
		{domain.PlatformMultimodal, domain.AccountTypeAPIKey, "", false},
	} {
		t.Run(tc.platform+"/"+tc.kind+"/"+tc.model, func(t *testing.T) {
			account := &domain.Account{Platform: tc.platform, Type: tc.kind}
			require.Equal(t, tc.want, qualityTextProbeSupported(account, tc.model))
			if tc.want {
				require.True(t, qualityTextProbePlatformSupported(tc.platform))
			}
		})
	}
}

func TestQualityTextProbeUsesActualTestModel(t *testing.T) {
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey}
	parent := int64(1)
	account.ParentAccountID = &parent
	require.False(t, qualityTextProbeSupported(account, ""))
	account.ParentAccountID = nil
	account.Extra = map[string]any{"synthetic_ui_test": true}
	require.False(t, qualityTextProbeSupported(account, ""))
	account.Extra = nil
	account.Credentials = map[string]any{"model_mapping": map[string]any{"draw-*": "gpt-image-2", "chat": "my-text-model"}}
	require.False(t, qualityTextProbeSupported(account, "draw-test"))
	require.False(t, qualityTextProbeSupported(account, "not-listed"))
	requested, mapped, ok := qualityTextProbeModel(account, " chat ")
	require.True(t, ok)
	require.Equal(t, "chat", requested)
	require.Equal(t, "my-text-model", mapped)

	account = &domain.Account{Platform: domain.PlatformGemini, Type: domain.AccountTypeServiceAccount,
		Credentials: map[string]any{"model_mapping": map[string]any{"draw": "gemini-3-pro-image-preview"}}}
	require.False(t, qualityTextProbeSupported(account, "draw"))
	account = &domain.Account{Platform: domain.PlatformGemini, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"oauth_type": "google_one"}}
	requested, mapped, ok = qualityTextProbeModel(account, "")
	require.True(t, ok)
	require.Equal(t, "gemini-2.0-flash", requested)
	require.Equal(t, requested, mapped)

	account = &domain.Account{Platform: domain.PlatformOllamaCloud, Type: domain.AccountTypeAPIKey,
		Extra: map[string]any{domain.OllamaCloudAllowedModelsExtraKey: []any{"z-text", "a-text"}}}
	requested, _, ok = qualityTextProbeModel(account, "")
	require.True(t, ok)
	require.Equal(t, "a-text", requested)
	require.False(t, qualityTextProbeSupported(account, "not-listed"))
}

type qualityImageCapability struct {
	ports.CustomModelCapabilityResolver
}

func (qualityImageCapability) HasCapability(_ context.Context, _, capability string) (bool, error) {
	return capability == "image", nil
}

func TestQualityProbeRejectsConfiguredImageModelBeforeDispatch(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil).WithContext(withQualityProbe(context.Background(), "default"))
	svc := AccountTestService{customModelCapabilities: qualityImageCapability{}}
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey}
	require.ErrorContains(t, svc.TestOpenAIAccountConnection(c, account, "custom", "question", ""), "text model")
}

func TestQualityProbeRejectsIncompleteStreams(t *testing.T) {
	for _, tc := range []struct {
		name          string
		read          func(*AccountTestService, *gin.Context, io.Reader) error
		stream        string
		manualRejects bool
	}{
		{"gemini missing finish", (*AccountTestService).processGeminiStream, `data: {"candidates":[{"content":{"parts":[{"text":"2"}]}}]}`, false},
		{"gemini max tokens", (*AccountTestService).processGeminiStream, `data: {"candidates":[{"finishReason":"MAX_TOKENS"}]}`, false},
		{"chat truncated", (*AccountTestService).processOpenAIChatCompletionsStream, `data: {"choices":[{"delta":{"content":"2"},"finish_reason":"length"}]}`, false},
		{"chat no stop", (*AccountTestService).processOpenAIChatCompletionsStream, "data: {\"choices\":[{\"delta\":{\"content\":\"2\"}}]}\n\ndata: [DONE]", false},
		// Responses 手动测试沿用上游的新约束：失败终态和空文本不再算连接成功。
		{"responses incomplete", (*AccountTestService).processOpenAIStream, `data: {"type":"response.done","response":{"status":"incomplete"}}`, true},
		{"responses missing delta", (*AccountTestService).processOpenAIStream, "data: {broken}\n\ndata: {\"type\":\"response.completed\"}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, quality := range []bool{false, true} {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest("POST", "/", nil)
				if quality {
					c.Request = c.Request.WithContext(withQualityProbe(c.Request.Context(), "default"))
				}
				err := tc.read(&AccountTestService{}, c, strings.NewReader(tc.stream+"\n\n"))
				if quality || tc.manualRejects {
					require.Error(t, err)
					_, message := parseTestSSEOutput(rec.Body.String())
					require.NotEmpty(t, message)
				} else {
					require.NoError(t, err)
				}
			}
		})
	}
}

func TestQualityProbeSIWCRecoveryRequiresCompletedResponse(t *testing.T) {
	const done = `data: {"type":"response.done","response":{"output_text":"21"}}`
	const completed = `data: {"type":"response.completed","response":{"status":"completed","output_text":"21"}}`
	for _, tc := range []struct {
		name    string
		paused  bool
		stream  string
		success bool
	}{
		{"active accepts done", false, done, true},
		{"paused rejects done", true, done, false},
		{"paused rejects incomplete completion", true, `data: {"type":"response.completed","response":{"status":"incomplete","output_text":"21"}}`, false},
		{"paused rejects truncated answer", true, `data: {"type":"response.output_text.delta","delta":"21"}`, false},
		{"paused accepts completion", true, completed, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := testAccountTestSIWCAccount()
			if tc.paused {
				account.Schedulable = false
				account.Extra = map[string]any{domain.AccountAutoEnableSourceExtraKey: domain.AccountPauseSourceSIWCUsageLimit}
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(withQualityProbe(t.Context(), "default"), "POST", "/", nil)
			err := (&AccountTestService{}).processOpenAIStreamForAccount(c, strings.NewReader(tc.stream+"\n\n"), account)
			require.Equal(t, tc.success, err == nil)
			require.Equal(t, tc.success, strings.Contains(rec.Body.String(), `"success":true`))
		})
	}
}
