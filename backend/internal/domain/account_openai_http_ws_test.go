package domain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountResolveOpenAIHTTPWSSessionMode(t *testing.T) {
	tests := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{name: "default off", want: OpenAIHTTPWSSessionModeOff},
		{name: "legacy enabled keeps first turn", extra: map[string]any{OpenAIWSSSEAccelerationExtraKey: true}, want: OpenAIHTTPWSSessionModeFirstTurn},
		{name: "legacy disabled", extra: map[string]any{OpenAIWSSSEAccelerationExtraKey: false}, want: OpenAIHTTPWSSessionModeOff},
		{name: "explicit first turn", extra: map[string]any{OpenAIHTTPWSSessionModeExtraKey: OpenAIHTTPWSSessionModeFirstTurn}, want: OpenAIHTTPWSSessionModeFirstTurn},
		{name: "full session opt in", extra: map[string]any{OpenAIHTTPWSSessionModeExtraKey: " FULL_SESSION "}, want: OpenAIHTTPWSSessionModeFullSession},
		{name: "explicit off overrides legacy", extra: map[string]any{OpenAIHTTPWSSessionModeExtraKey: OpenAIHTTPWSSessionModeOff, OpenAIWSSSEAccelerationExtraKey: true}, want: OpenAIHTTPWSSessionModeOff},
		{name: "explicit full session overrides legacy disabled", extra: map[string]any{OpenAIHTTPWSSessionModeExtraKey: OpenAIHTTPWSSessionModeFullSession, OpenAIWSSSEAccelerationExtraKey: false}, want: OpenAIHTTPWSSessionModeFullSession},
		{name: "unknown mode", extra: map[string]any{OpenAIHTTPWSSessionModeExtraKey: "typo", OpenAIWSSSEAccelerationExtraKey: true}, want: OpenAIHTTPWSSessionModeOff},
		{name: "invalid mode type", extra: map[string]any{OpenAIHTTPWSSessionModeExtraKey: true, OpenAIWSSSEAccelerationExtraKey: true}, want: OpenAIHTTPWSSessionModeOff},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: tt.extra}
			require.Equal(t, tt.want, account.ResolveOpenAIHTTPWSSessionMode())
		})
	}
}

func TestAccountResolveOpenAIHTTPWSSessionModeSIWCRequiresExplicitMode(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": "siwc"},
		Extra:       map[string]any{OpenAIWSSSEAccelerationExtraKey: true},
	}
	require.Equal(t, OpenAIHTTPWSSessionModeOff, account.ResolveOpenAIHTTPWSSessionMode())
	for _, mode := range []string{OpenAIHTTPWSSessionModeFirstTurn, OpenAIHTTPWSSessionModeFullSession, OpenAIHTTPWSSessionModeOff} {
		account.Extra[OpenAIHTTPWSSessionModeExtraKey] = mode
		require.Equal(t, mode, account.ResolveOpenAIHTTPWSSessionMode())
		require.False(t, account.IsCodexPrewarmContinuationEnabled())
	}
}

func TestAccountResolveOpenAIHTTPWSSessionModeExcludesUnsupportedAccounts(t *testing.T) {
	parentID := int64(1)
	for _, account := range []*Account{
		nil,
		{Platform: PlatformAnthropic, Type: AccountTypeOAuth},
		{Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: &parentID},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{OpenAIAuthModeCredentialKey: OpenAIAuthModeAgentIdentity}},
		{Platform: PlatformOpenAI, Type: AccountTypeOAuth, Credentials: map[string]any{OpenAIAuthModeCredentialKey: OpenAIAuthModePersonalAccessToken}},
	} {
		if account != nil {
			account.Extra = map[string]any{OpenAIHTTPWSSessionModeExtraKey: OpenAIHTTPWSSessionModeFullSession, OpenAIWSSSEAccelerationExtraKey: true}
		}
		require.Equal(t, OpenAIHTTPWSSessionModeOff, account.ResolveOpenAIHTTPWSSessionMode())
	}
}
