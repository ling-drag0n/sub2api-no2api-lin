package settings

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
)

func TestResolveOpenAIQuotaAutoPauseSettingsCombinesPersistedValues(t *testing.T) {
	values := map[string]string{
		domain.SettingKeyOpsAdvancedSettings:       `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.95,"default_threshold_7d":0.8}}`,
		domain.SettingKeyAccountInspectionSettings: `{"enabled":true,"auto_disable":true,"oauth_quota_check_enabled":true}`,
	}

	got := ResolveOpenAIQuotaAutoPauseSettings(values)
	if got.DefaultThreshold5h != 0.95 || got.DefaultThreshold7d != 0.8 || !got.PauseExhaustedOAuth {
		t.Fatalf("resolved settings = %+v, want thresholds 0.95/0.8 and quota pause enabled", got)
	}

	values[domain.SettingKeyAccountInspectionSettings] = `{"enabled":true,"auto_disable":false}`
	got = ResolveOpenAIQuotaAutoPauseSettings(values)
	if got.PauseExhaustedOAuth {
		t.Fatalf("resolved settings = %+v, want quota pause disabled by inspection policy", got)
	}
}

func TestRefreshOpenAIQuotaAutoPauseSettingsLoadsCompleteSnapshot(t *testing.T) {
	repo := testutil.NewRuntimeSettingRepoStub()
	repo.Values[domain.SettingKeyOpsAdvancedSettings] = `{"openai_account_quota_auto_pause":{"default_threshold_5h":0.7}}`
	repo.Values[domain.SettingKeyAccountInspectionSettings] = `{"enabled":true,"oauth_quota_check_enabled":true}`

	svc := NewSettingService(repo, &config.Config{})
	got := svc.WarmOpenAIQuotaAutoPauseSettings(context.Background())
	if got.DefaultThreshold5h != 0.7 || !got.PauseExhaustedOAuth {
		t.Fatalf("refreshed settings = %+v, want threshold 0.7 and quota pause enabled", got)
	}
}
