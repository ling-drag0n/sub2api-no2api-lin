package admin

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestPrepareAccountForCreateOpenAIWSDefaults(t *testing.T) {
	create := func(accountType, authMode string, extra map[string]any) *domain.Account {
		t.Helper()
		account, _, err := (&adminServiceImpl{}).prepareAccountForCreate(t.Context(), &CreateAccountInput{
			Platform: domain.PlatformOpenAI, Type: accountType, SkipDefaultGroupBind: true,
			Credentials: map[string]any{"auth_mode": authMode}, Extra: extra,
		})
		require.NoError(t, err)
		return account
	}

	for _, kind := range []string{domain.AccountTypeOAuth, domain.AccountTypeAPIKey} {
		account := create(kind, "", nil)
		require.Equal(t, domain.OpenAIWSIngressModeCtxPool, account.ResolveOpenAIResponsesWebSocketV2Mode("off"), kind)
		require.True(t, account.IsOpenAIResponsesWebSocketV2Enabled(), kind)
		require.Equal(t, domain.OpenAIHTTPWSSessionModeOff, account.ResolveOpenAIHTTPWSSessionMode())
		if kind == domain.AccountTypeAPIKey {
			require.NotContains(t, account.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
		}
	}

	prewarm := create(domain.AccountTypeOAuth, "oauth", map[string]any{domain.CodexPrewarmContinuationExtraKey: true})
	require.Equal(t, domain.OpenAIHTTPWSSessionModeOff, prewarm.Extra[domain.OpenAIHTTPWSSessionModeExtraKey])
	require.True(t, prewarm.IsCodexPrewarmContinuationEnabled())

	const modeKey = "openai_oauth_responses_websockets_v2_mode"
	explicit := create(domain.AccountTypeOAuth, "oauth", map[string]any{
		modeKey: domain.OpenAIWSIngressModeOff, domain.OpenAIHTTPWSSessionModeExtraKey: domain.OpenAIHTTPWSSessionModeFullSession,
	})
	require.Equal(t, domain.OpenAIWSIngressModeOff, explicit.ResolveOpenAIResponsesWebSocketV2Mode("ctx_pool"))
	require.Equal(t, domain.OpenAIHTTPWSSessionModeFullSession, explicit.ResolveOpenAIHTTPWSSessionMode())
	for _, key := range []string{"openai_oauth_responses_websockets_v2_enabled", "responses_websockets_v2_enabled", "openai_ws_enabled"} {
		account := create(domain.AccountTypeOAuth, "oauth", map[string]any{key: false, domain.OpenAIWSSSEAccelerationExtraKey: true})
		require.NotContains(t, account.Extra, modeKey)
		require.Equal(t, false, account.Extra[key])
		require.Equal(t, domain.OpenAIHTTPWSSessionModeFirstTurn, account.ResolveOpenAIHTTPWSSessionMode())
	}
	agent := create(domain.AccountTypeOAuth, domain.OpenAIAuthModeAgentIdentity, nil)
	require.Equal(t, domain.OpenAIWSIngressModeOff, agent.Extra[modeKey])
	require.Equal(t, false, agent.Extra["openai_oauth_responses_websockets_v2_enabled"])
	require.NotContains(t, agent.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
	for _, special := range []string{"siwc", "personalAccessToken"} {
		account := create(domain.AccountTypeOAuth, special, nil)
		require.NotContains(t, account.Extra, modeKey)
		require.NotContains(t, account.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
	}
}

func TestBuildAccountForCreateHTTPWSAccelerationUsesFinalCredentials(t *testing.T) {
	for _, authMode := range []string{"oauth", "siwc", "agentIdentity", "personalAccessToken"} {
		t.Run(authMode, func(t *testing.T) {
			account, err := BuildAccountForCreate(&CreateAccountInput{
				Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Credentials: map[string]any{"auth_mode": authMode},
			}, map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true, "unrelated": "kept"})
			require.NoError(t, err)
			if authMode == "oauth" {
				require.Equal(t, true, account.Extra[domain.OpenAIWSSSEAccelerationExtraKey])
			} else {
				require.NotContains(t, account.Extra, domain.OpenAIWSSSEAccelerationExtraKey)
			}
			require.Equal(t, "kept", account.Extra["unrelated"])
		})
	}
}

func TestUpdateAccountHTTPWSAccelerationReplacesAndNormalizesExtra(t *testing.T) {
	for _, authMode := range []string{"oauth", "siwc", "agentIdentity", "personalAccessToken"} {
		t.Run(authMode, func(t *testing.T) {
			account := &domain.Account{
				ID: 9102, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: true,
				Credentials: map[string]any{"auth_mode": authMode},
				Extra:       map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true},
			}
			repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*domain.Account{account.ID: account}}
			svc := &adminServiceImpl{accountRepo: repo}
			updated, err := svc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
				Extra: map[string]any{domain.OpenAIWSSSEAccelerationExtraKey: true, "unrelated": "kept"},
			})
			require.NoError(t, err)
			if authMode == "oauth" {
				require.Equal(t, true, updated.Extra[domain.OpenAIWSSSEAccelerationExtraKey])
			} else {
				require.NotContains(t, updated.Extra, domain.OpenAIWSSSEAccelerationExtraKey)
			}
			require.Equal(t, "kept", updated.Extra["unrelated"])

			updated, err = svc.UpdateAccount(context.Background(), account.ID, &UpdateAccountInput{
				Extra: map[string]any{"unrelated": "kept"},
			})
			require.NoError(t, err)
			require.NotContains(t, updated.Extra, domain.OpenAIWSSSEAccelerationExtraKey, "omitting the key in a full editor update must turn the switch off")
		})
	}
}
