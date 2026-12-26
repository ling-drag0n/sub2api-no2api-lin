package openai

import (
	"context"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/stretchr/testify/require"
)

func TestSIWCReturningCallbackUsesBoundClientID(t *testing.T) {
	session := &sharedopenai.OAuthSession{State: "bound-state", ClientID: "oaiapp_existing", RedirectURI: sharedopenai.SIWCRedirectURI}
	for _, returned := range []string{"", "oaiapp_existing"} {
		t.Run("client="+returned, func(t *testing.T) {
			values := url.Values{"code": {"fresh-code"}, "state": {session.State}}
			if returned != "" {
				values.Set("client_id", returned)
			}
			code, clientID, err := ParseSIWCCallback(&OpenAIExchangeCodeInput{Code: session.RedirectURI + "?" + values.Encode()}, session)
			require.NoError(t, err)
			require.Equal(t, "fresh-code", code)
			require.Equal(t, session.ClientID, clientID)
		})
	}
	_, _, err := ParseSIWCCallback(&OpenAIExchangeCodeInput{Code: "code", State: session.State, ClientID: "oaiapp_other"}, session)
	require.Error(t, err)
	callback := session.RedirectURI + "?code=fresh-code&state=" + session.State
	_, _, err = ParseSIWCCallback(&OpenAIExchangeCodeInput{Code: callback, ClientID: session.ClientID}, session)
	require.NoError(t, err, "an explicit matching client must also permit an omitted returning callback client")
	_, _, err = ParseSIWCCallback(&OpenAIExchangeCodeInput{Code: callback, ClientID: "oaiapp_other"}, session)
	require.Error(t, err)
}

func TestSIWCCallbackRequiresStateBeforeHandlingDenial(t *testing.T) {
	session := &sharedopenai.OAuthSession{State: "bound-state", ClientID: sharedopenai.SIWCDynamicClientID, RedirectURI: sharedopenai.SIWCRedirectURI}
	_, _, err := ParseSIWCCallback(&OpenAIExchangeCodeInput{Code: session.RedirectURI + "?error=access_denied&state=wrong"}, session)
	require.ErrorContains(t, err, "invalid oauth state")
}

func TestSIWCCallbackPreservesAccessDeniedReason(t *testing.T) {
	session := &sharedopenai.OAuthSession{State: "bound-state", ClientID: sharedopenai.SIWCDynamicClientID, RedirectURI: sharedopenai.SIWCRedirectURI}
	_, _, err := ParseSIWCCallback(&OpenAIExchangeCodeInput{
		Code: session.RedirectURI + "?error=access_denied&state=" + session.State,
	}, session)
	require.Equal(t, "OPENAI_SIWC_ACCESS_DENIED", infraerrors.Reason(err))
}

func TestSIWCCallbackDoesNotMisclassifyOtherCallbackErrors(t *testing.T) {
	session := &sharedopenai.OAuthSession{State: "bound-state", ClientID: sharedopenai.SIWCDynamicClientID, RedirectURI: sharedopenai.SIWCRedirectURI}
	_, _, err := ParseSIWCCallback(&OpenAIExchangeCodeInput{
		Code: session.RedirectURI + "?error=temporarily_unavailable&state=" + session.State,
	}, session)
	require.Equal(t, "OPENAI_SIWC_CALLBACK_ERROR", infraerrors.Reason(err))
}

func TestSIWCCallbackRejectsMalformedAndUnboundRegistrations(t *testing.T) {
	session := &sharedopenai.OAuthSession{State: "bound-state", ClientID: sharedopenai.SIWCDynamicClientID, RedirectURI: sharedopenai.SIWCRedirectURI}
	for _, callback := range []string{
		session.RedirectURI + "?code=code&state=bound-state",
		session.RedirectURI + "?code=code&state=bound-state&client_id=dynamic_agent_client",
		session.RedirectURI + "?code=code&state=bound-state&client_id=oaiapp_issued&client_id=oaiapp_other",
		session.RedirectURI + "?code=code&state=bound-state&error=&client_id=oaiapp_issued",
		"http://localhost:1455/auth/callback?code=code&state=bound-state&client_id=oaiapp_issued",
		session.RedirectURI + "?code=code&state=bound-state&client_id=oaiapp_issued#fragment",
	} {
		t.Run(callback, func(t *testing.T) {
			_, _, err := ParseSIWCCallback(&OpenAIExchangeCodeInput{Code: callback}, session)
			require.Error(t, err)
		})
	}
	_, _, err := ParseSIWCCallback(nil, session)
	require.Error(t, err)
	_, _, err = ParseSIWCCallback(&OpenAIExchangeCodeInput{}, nil)
	require.Error(t, err)
}

type blockingSIWCCodeClient struct {
	openaiOAuthClientStateStub
	mu      sync.Mutex
	calls   int
	entered chan struct{}
	release chan struct{}
}

func (c *blockingSIWCCodeClient) ExchangeSIWCCode(ctx context.Context, _, _, _, _, _ string) (*sharedopenai.TokenResponse, error) {
	c.mu.Lock()
	c.calls++
	if c.calls == 1 {
		close(c.entered)
	}
	c.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.release:
		return nil, context.DeadlineExceeded
	}
}

func (c *blockingSIWCCodeClient) RefreshSIWCToken(context.Context, string, string, string) (*sharedopenai.TokenResponse, error) {
	return nil, context.DeadlineExceeded
}

func TestSIWCConsumesSessionBeforeSendingCodeExactlyOnce(t *testing.T) {
	client := &blockingSIWCCodeClient{entered: make(chan struct{}), release: make(chan struct{})}
	svc := NewOpenAIOAuthService(nil, client)
	t.Cleanup(svc.Stop)
	auth, err := svc.GenerateAuthURLWithFlow(context.Background(), nil, "", domain.PlatformOpenAI, OpenAIAuthFlowSIWC)
	require.NoError(t, err)
	session, ok := svc.sessionStore.Get(auth.SessionID)
	require.True(t, ok)
	input := &OpenAIExchangeCodeInput{SessionID: auth.SessionID, Code: "fresh-code", State: session.State, ClientID: "oaiapp_issued"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, callErr := svc.ExchangeCode(ctx, input)
		done <- callErr
	}()
	select {
	case <-client.entered:
	case <-ctx.Done():
		t.Fatal("first code exchange did not start")
	}
	_, secondErr := svc.ExchangeCode(ctx, input)
	close(client.release)
	require.Error(t, secondErr)
	require.Error(t, <-done)
	client.mu.Lock()
	defer client.mu.Unlock()
	require.Equal(t, 1, client.calls, "a code with an unknown outcome must not be submitted again")
	_, exists := svc.sessionStore.Get(auth.SessionID)
	require.False(t, exists, "a failed exchange still consumes its one-time session")
}
