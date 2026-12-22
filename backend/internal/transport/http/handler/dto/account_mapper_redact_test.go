package dto

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/codexsimulation"
)

func TestAccountFromService_Effective429Cooldowns(t *testing.T) {
	initial := codexsimulation.PrewarmContinuationEnabled()
	t.Cleanup(func() { codexsimulation.SetPrewarmContinuationEnabled(initial) })
	codexsimulation.SetPrewarmContinuationEnabled(false)
	until := time.Now().Add(time.Hour)
	src := &domain.Account{
		Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		RateLimitResetAt: &until, TempUnschedulableUntil: &until,
		TempUnschedulableReason: `{"status_code":429}`,
	}
	serialized := func() map[string]any {
		t.Helper()
		got := AccountFromService(src)
		require.Equal(t, src.RateLimitResetAt, got.RateLimitResetAt)
		require.Equal(t, src.TempUnschedulableUntil, got.TempUnschedulableUntil)
		require.Equal(t, src.TempUnschedulableReason, got.TempUnschedulableReason)
		data, err := json.Marshal(got)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(data, &fields))
		return fields
	}

	normal := serialized()
	require.NotContains(t, normal, "rate_limit_ignored")
	require.NotContains(t, normal, "temp_unschedulable_ignored")
	models := map[string]any{
		"quota": map[string]any{"rate_limit_reset_at": until.Format(time.RFC3339), "reason": domain.OpenAIModelRateLimitReason + ":no_reset_time"},
		"rule":  map[string]any{"rate_limit_reset_at": until.Format(time.RFC3339), "reason": `{"status_code":429}`},
		"other": map[string]any{"rate_limit_reset_at": until.Format(time.RFC3339), "reason": domain.UpstreamModelNotFoundReason},
	}
	src.Extra = map[string]any{domain.ModelRateLimitsKey: models}
	require.NotContains(t, serialized(), "ignored_model_rate_limits")
	src.Extra[domain.CodexPrewarmContinuationExtraKey] = true
	enabled := serialized()
	require.Equal(t, true, enabled["rate_limit_ignored"])
	require.Equal(t, true, enabled["temp_unschedulable_ignored"])
	require.Equal(t, []any{"quota", "rule"}, enabled["ignored_model_rate_limits"])
	extra, ok := enabled["extra"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, models, extra[domain.ModelRateLimitsKey])

	delete(src.Extra, domain.CodexPrewarmContinuationExtraKey)
	codexsimulation.SetPrewarmContinuationEnabled(true)
	src.TempUnschedulableReason = `{"status_code":401}`
	forced := serialized()
	require.Equal(t, true, forced["rate_limit_ignored"])
	require.Equal(t, []any{"quota", "rule"}, forced["ignored_model_rate_limits"])
	require.NotContains(t, forced, "temp_unschedulable_ignored")
	src.Type = domain.AccountTypeAPIKey
	require.NotContains(t, serialized(), "rate_limit_ignored")
}

func TestAccountFromServiceShallow_QualityProbePauseIsReadOnly(t *testing.T) {
	src := &domain.Account{Extra: map[string]any{
		domain.AccountAutoEnableSourceExtraKey:    domain.AccountAutoEnableSourceQualityProbe,
		domain.AccountQualityAnswerStreakExtraKey: map[string]any{"passes": 1},
		domain.AccountQualityHistoryExtraKey:      []any{map[string]any{"answer_outcome": "passed"}},
		domain.AccountQualityPausedAtExtraKey:     "2026-12-20T10:30:00Z",
		domain.AccountQualityResumedAtExtraKey:    "2026-12-19T08:15:00Z",
	}}
	got := AccountFromServiceShallow(src)
	require.True(t, got.QualityAutoPaused)
	require.NotContains(t, got.Extra, domain.AccountAutoEnableSourceExtraKey)
	require.NotContains(t, got.Extra, domain.AccountQualityAnswerStreakExtraKey)
	require.Contains(t, got.Extra, domain.AccountQualityHistoryExtraKey)
	require.Equal(t, "2026-12-20T10:30:00Z", got.Extra[domain.AccountQualityPausedAtExtraKey])
	require.Equal(t, "2026-12-19T08:15:00Z", got.Extra[domain.AccountQualityResumedAtExtraKey])
	src.Schedulable = true
	require.False(t, AccountFromServiceShallow(src).QualityAutoPaused)
	src.Schedulable = false
	src.Extra[domain.AccountAutoEnableSourceExtraKey] = domain.AccountAutoEnableSourceOpenAIOAuthFailure
	require.False(t, AccountFromServiceShallow(src).QualityAutoPaused)
}

func TestAccountFromServiceShallow_RedactsSensitiveCredentials(t *testing.T) {
	src := &service.Account{
		ID:       42,
		Name:     "demo",
		Platform: "anthropic",
		Type:     "oauth",
		Credentials: map[string]any{
			"access_token":  "at-secret",
			"refresh_token": "rt-secret",
			"id_token":      "id-secret",
			"api_key":       "sk-secret",
			"base_url":      "https://api.example.com",
			"model_mapping": map[string]any{"foo": "bar"},
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)

	// 敏感键不在 Credentials 里
	require.NotContains(t, got.Credentials, "access_token")
	require.NotContains(t, got.Credentials, "refresh_token")
	require.NotContains(t, got.Credentials, "id_token")
	require.NotContains(t, got.Credentials, "api_key")
	// 非敏感键保留
	require.Equal(t, "https://api.example.com", got.Credentials["base_url"])
	require.Equal(t, map[string]any{"foo": "bar"}, got.Credentials["model_mapping"])

	// 状态 map 标记敏感键存在
	require.True(t, got.CredentialsStatus["has_access_token"])
	require.True(t, got.CredentialsStatus["has_refresh_token"])
	require.True(t, got.CredentialsStatus["has_id_token"])
	require.True(t, got.CredentialsStatus["has_api_key"])

	// JSON 序列化校验：响应体里不会出现敏感子串
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "rt-secret")
	require.NotContains(t, string(raw), "at-secret")
	require.NotContains(t, string(raw), "sk-secret")
	require.NotContains(t, string(raw), "id-secret")
	// 状态标识应序列化进 JSON
	require.Contains(t, string(raw), "credentials_status")
	require.Contains(t, string(raw), "has_refresh_token")

	// 原始 service.Account 不应被改动
	require.Equal(t, "rt-secret", src.Credentials["refresh_token"])
}

func TestAccountFromServiceShallow_RedactsOllamaCloudManagedExtra(t *testing.T) {
	snapshot := map[string]any{
		"status":          service.OllamaCloudUsageStatusOK,
		"last_attempt_at": "2026-07-22T12:00:00Z",
		"next_refresh_at": "2026-07-22T13:00:00Z",
		"data":            map[string]any{"plan": "Pro"},
	}
	src := &service.Account{
		ID: 9, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://ollama.com", "api_key": "secret-key"},
		Extra: map[string]any{
			service.OllamaCloudUsageSessionExtraKey:     "ciphertext-secret",
			service.OllamaCloudUsageAutoRefreshExtraKey: true,
			service.OllamaCloudUsageSnapshotExtraKey:    snapshot,
			"ordinary":                                  "kept",
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotContains(t, got.Extra, service.OllamaCloudUsageSessionExtraKey)
	require.NotContains(t, got.Extra, service.OllamaCloudUsageAutoRefreshExtraKey)
	require.NotContains(t, got.Extra, service.OllamaCloudUsageSnapshotExtraKey)
	require.Equal(t, "kept", got.Extra["ordinary"])
	require.NotNil(t, got.OllamaCloudUsage)
	require.True(t, got.OllamaCloudUsage.Configured)
	require.True(t, got.OllamaCloudUsage.AutoRefreshEnabled)
	require.Equal(t, "Pro", got.OllamaCloudUsage.Snapshot.Data.Plan)

	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "ciphertext-secret")
	require.NotContains(t, string(raw), "secret-key")
	require.Contains(t, src.Extra, service.OllamaCloudUsageSessionExtraKey)
}

func TestAccountFromServiceShallow_NilCredentialsOmitsStatus(t *testing.T) {
	src := &service.Account{ID: 1, Name: "n", Platform: "anthropic", Type: "oauth"}
	got := AccountFromServiceShallow(src)
	require.NotNil(t, got)
	require.Nil(t, got.Credentials)
	require.Nil(t, got.CredentialsStatus)
}

func TestAccountFromServiceShallow_ExposesOpenAIAccountTLSProfile(t *testing.T) {
	src := &service.Account{
		ID:       77,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": -1,
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got.EnableTLSFingerprint)
	require.True(t, *got.EnableTLSFingerprint)
	require.NotNil(t, got.TLSFingerprintProfileID)
	require.Equal(t, int64(-1), *got.TLSFingerprintProfileID)
}

func TestAccountFromServiceShallow_ExposesOpenAIOAuthCustomRelay(t *testing.T) {
	src := &service.Account{
		ID:       79,
		Platform: service.PlatformOpenAI,
		Type:     service.AccountTypeOAuth,
		Extra: map[string]any{
			"custom_base_url_enabled": true,
			"custom_base_url":         "https://codex-relay.oaifree.com/backend-api/codex",
		},
	}

	got := AccountFromServiceShallow(src)
	require.NotNil(t, got.CustomBaseURLEnabled)
	require.True(t, *got.CustomBaseURLEnabled)
	require.NotNil(t, got.CustomBaseURL)
	require.Equal(t, "https://codex-relay.oaifree.com/backend-api/codex", *got.CustomBaseURL)
}

func TestAccountFromServiceShallow_ExposesSchedulingDisabledReason(t *testing.T) {
	src := &service.Account{
		ID:          88,
		Platform:    service.PlatformOpenAI,
		Status:      service.StatusActive,
		Schedulable: false,
		Extra: map[string]any{
			service.AccountSchedulingDisabledReasonExtraKey: "Automatically paused after consecutive upstream failures",
		},
	}

	got := AccountFromServiceShallow(src)
	require.Equal(t, "Automatically paused after consecutive upstream failures", got.SchedulingDisabledReason)
	require.NotContains(t, got.Extra, service.AccountSchedulingDisabledReasonExtraKey)
}
