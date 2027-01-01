package domain

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/codexsimulation"
	"github.com/stretchr/testify/require"
)

var benchmarkCodexPrewarmContinuationEnabled bool

func TestAccount_IsCodexPrewarmContinuationEnabled(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
		want    bool
	}{
		{
			name: "enabled for OpenAI OAuth",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
				Extra:    map[string]any{CodexPrewarmContinuationExtraKey: true},
			},
			want: true,
		},
		{
			name: "disabled for OpenAI API key",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra:    map[string]any{CodexPrewarmContinuationExtraKey: true},
			},
		},
		{
			name: "disabled for SIWC despite account override",
			account: &Account{
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Credentials: map[string]any{"auth_mode": OpenAIAuthModeSIWC},
				Extra:       map[string]any{CodexPrewarmContinuationExtraKey: true},
			},
		},
		{
			name: "disabled for non OpenAI OAuth",
			account: &Account{
				Platform: PlatformAnthropic,
				Type:     AccountTypeOAuth,
				Extra:    map[string]any{CodexPrewarmContinuationExtraKey: true},
			},
		},
		{
			name: "disabled for malformed value",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
				Extra:    map[string]any{CodexPrewarmContinuationExtraKey: "true"},
			},
		},
		{name: "disabled for nil account", account: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.account.IsCodexPrewarmContinuationEnabled(); got != tc.want {
				t.Fatalf("IsCodexPrewarmContinuationEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAccount_IsCodexPrewarmContinuationEnabledHonorsGlobalForce(t *testing.T) {
	codexsimulation.SetPrewarmContinuationEnabled(true)
	t.Cleanup(func() { codexsimulation.SetPrewarmContinuationEnabled(false) })
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.True(t, account.IsCodexPrewarmContinuationEnabled())
	apiKey := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.False(t, apiKey.IsCodexPrewarmContinuationEnabled())
	siwc := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{"auth_mode": OpenAIAuthModeSIWC}}
	require.False(t, siwc.IsCodexPrewarmContinuationEnabled(), "global Codex force must not change SIWC transport or quota policy")
}

func BenchmarkAccount_IsCodexPrewarmContinuationEnabled(b *testing.B) {
	accounts := map[string]*Account{
		"disabled": {
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Extra:    map[string]any{"other_setting": true},
		},
		"enabled": {
			Platform: PlatformOpenAI,
			Type:     AccountTypeOAuth,
			Extra:    map[string]any{CodexPrewarmContinuationExtraKey: true},
		},
	}

	for name, account := range accounts {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				benchmarkCodexPrewarmContinuationEnabled = account.IsCodexPrewarmContinuationEnabled()
			}
		})
	}
}

func TestAccount_CodexPrewarmContinuationDoesNotBypassLocal429Blocks(t *testing.T) {
	future := time.Now().Add(time.Hour)
	enabledExtra := map[string]any{CodexPrewarmContinuationExtraKey: true}
	newAccount := func() *Account {
		return &Account{
			Platform:    PlatformOpenAI,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       enabledExtra,
		}
	}

	t.Run("account rate limit blocks", func(t *testing.T) {
		account := newAccount()
		account.RateLimitResetAt = &future
		require.False(t, account.IsSchedulable())
	})

	t.Run("429 temp state blocks", func(t *testing.T) {
		account := newAccount()
		account.TempUnschedulableUntil = &future
		account.TempUnschedulableReason = `{"status_code":429,"error_message":"limited"}`
		require.False(t, account.IsSchedulable())
	})

	t.Run("401 temp state still blocks", func(t *testing.T) {
		account := newAccount()
		account.TempUnschedulableUntil = &future
		account.TempUnschedulableReason = `{"status_code":401,"error_message":"unauthorized"}`
		require.False(t, account.IsSchedulable())
	})

	t.Run("malformed temp state still blocks", func(t *testing.T) {
		account := newAccount()
		account.TempUnschedulableUntil = &future
		account.TempUnschedulableReason = "rate limited"
		require.False(t, account.IsSchedulable())
	})

	t.Run("overload still blocks", func(t *testing.T) {
		account := newAccount()
		account.OverloadUntil = &future
		require.False(t, account.IsSchedulable())
	})

	t.Run("disabled switch keeps rate limit block", func(t *testing.T) {
		account := newAccount()
		account.Extra = map[string]any{}
		account.RateLimitResetAt = &future
		require.False(t, account.IsSchedulable())
	})
}

func TestAccount_CodexPrewarmContinuationDoesNotBypass429ModelLimits(t *testing.T) {
	resetAt := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	tests := []struct {
		name   string
		reason string
	}{
		{name: "Codex quota 429", reason: OpenAIModelRateLimitReason},
		{name: "Codex fallback 429", reason: OpenAIModelRateLimitReason + ":no_reset_time"},
		{name: "custom temp 429", reason: `{"status_code":429}`},
		{name: "model not found", reason: UpstreamModelNotFoundReason},
		{name: "plan gated", reason: UpstreamCodexPlanGatedModelReason},
		{name: "custom temp 503", reason: `{"status_code":503}`},
		{name: "unknown legacy reason"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				Platform:    PlatformOpenAI,
				Type:        AccountTypeOAuth,
				Status:      StatusActive,
				Schedulable: true,
				Extra: map[string]any{
					CodexPrewarmContinuationExtraKey: true,
					ModelRateLimitsKey: map[string]any{
						"gpt-5.5": map[string]any{
							"rate_limit_reset_at": resetAt,
							"reason":              tc.reason,
						},
					},
				},
			}
			require.False(t, account.IsSchedulableForModelWithContext(context.Background(), "gpt-5.5"))
			require.Positive(t, account.GetModelRateLimitRemainingTime("gpt-5.5"))
			require.True(t, account.IsSchedulableForModelWithContext(context.Background(), "gpt-5.4"))
		})
	}
}

func BenchmarkAccount_IsSchedulableCodex429Cooldown(b *testing.B) {
	future := time.Now().Add(time.Hour)
	accounts := map[string]*Account{
		"account_rate_limit": {
			Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
			RateLimitResetAt: &future,
			Extra:            map[string]any{CodexPrewarmContinuationExtraKey: true},
		},
		"temp_429": {
			Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
			TempUnschedulableUntil:  &future,
			TempUnschedulableReason: `{"status_code":429}`,
			Extra:                   map[string]any{CodexPrewarmContinuationExtraKey: true},
		},
	}

	for name, account := range accounts {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				benchmarkCodexPrewarmContinuationEnabled = account.IsSchedulable()
			}
		})
	}
}
