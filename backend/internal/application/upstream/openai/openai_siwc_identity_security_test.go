package openai

import (
	"context"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/stretchr/testify/require"
)

func TestSIWCDefaultServiceRejectsUnsignedIdentity(t *testing.T) {
	client := &siwcOAuthClientStub{}
	svc := NewOpenAIOAuthService(nil, client)
	t.Cleanup(svc.Stop)
	auth, err := svc.GenerateAuthURLWithFlow(context.Background(), nil, "", domain.PlatformOpenAI, OpenAIAuthFlowSIWC)
	require.NoError(t, err)
	session, ok := svc.sessionStore.Get(auth.SessionID)
	require.True(t, ok)
	client.token = &sharedopenai.TokenResponse{
		AccessToken: "opaque-at", RefreshToken: "rotating-rt", IDToken: siwcTestIDToken(t, session.Nonce),
		ExpiresIn: 3600, Scope: sharedopenai.SIWCScope,
	}
	_, err = svc.ExchangeCode(context.Background(), &OpenAIExchangeCodeInput{SessionID: auth.SessionID, Code: "fresh-code", State: session.State, ClientID: "oaiapp_issued"})
	require.Error(t, err, "a decoded payload and matching nonce do not verify an identity")
}

func TestSIWCVerifierUnavailableStopsBeforeConsumingCode(t *testing.T) {
	client := &siwcOAuthClientStub{}
	svc := NewOpenAIOAuthService(nil, client)
	svc.SetSIWCIdentityVerifier(nil)
	t.Cleanup(svc.Stop)
	auth, err := svc.GenerateAuthURLWithFlow(context.Background(), nil, "", domain.PlatformOpenAI, OpenAIAuthFlowSIWC)
	require.NoError(t, err)
	session, ok := svc.sessionStore.Get(auth.SessionID)
	require.True(t, ok)
	_, err = svc.ExchangeCode(context.Background(), &OpenAIExchangeCodeInput{
		SessionID: auth.SessionID, Code: "fresh-code", State: session.State, ClientID: "oaiapp_issued",
	})
	require.ErrorContains(t, err, "identity verification is unavailable")
	require.Zero(t, client.exchangeCalls)
	_, exists := svc.sessionStore.Get(auth.SessionID)
	require.True(t, exists, "a pre-send configuration failure must not consume the OAuth session")
}

func TestSIWCGenerationRejectsNonLoopbackRedirectBeforeStoringSession(t *testing.T) {
	svc := NewOpenAIOAuthService(nil, &siwcOAuthClientStub{})
	t.Cleanup(svc.Stop)
	for _, redirect := range []string{
		"https://example.invalid/auth/callback", "http://localhost:1455/auth/callback",
		"http://127.0.0.1:1455/callback", "http://127.0.0.1:1455/auth/callback?injected=yes",
	} {
		result, err := svc.GenerateAuthURLWithFlow(context.Background(), nil, redirect, domain.PlatformOpenAI, OpenAIAuthFlowSIWC)
		require.Error(t, err)
		require.Nil(t, result)
	}
}
