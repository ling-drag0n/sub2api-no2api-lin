package openai

import (
	"context"
	"net/url"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

type siwcRegistrationExchangeClient struct {
	siwcOAuthClientStub
	beforeExchange func()
	exchangeErr    error
}

func (c *siwcRegistrationExchangeClient) ExchangeSIWCCode(ctx context.Context, code, verifier, redirect, proxy, clientID string) (*sharedopenai.TokenResponse, error) {
	if c.beforeExchange != nil {
		c.beforeExchange()
	}
	if c.exchangeErr != nil {
		c.exchangeCalls++
		return nil, c.exchangeErr
	}
	return c.siwcOAuthClientStub.ExchangeSIWCCode(ctx, code, verifier, redirect, proxy, clientID)
}

func TestSIWCRegistrationSurvivesUnknownCodeExchange(t *testing.T) {
	ctx := context.Background()
	runtime, store := newTestSIWCRuntime(t)
	client := &siwcRegistrationExchangeClient{exchangeErr: context.DeadlineExceeded}
	svc := NewOpenAIOAuthService(nil, client)
	svc.siwcRegistration = runtime
	t.Cleanup(svc.Stop)
	first, err := svc.GenerateSIWCAuthURLWithRegistration(ctx, nil, "", nil, "")
	require.NoError(t, err)
	require.NotEmpty(t, first.RegistrationID)
	session, ok := svc.sessionStore.Get(first.SessionID)
	require.True(t, ok)
	client.beforeExchange = func() {
		record, loadErr := runtime.Load(ctx, first.RegistrationID)
		require.NoError(t, loadErr, "issued client must be durable before the one-shot POST")
		require.Equal(t, "oaiapp_issued", record.IssuedClientID)
		require.Equal(t, session.HostID, record.HostID)
	}
	callback := session.RedirectURI + "?" + url.Values{"code": {"code"}, "state": {session.State}, "client_id": {"oaiapp_issued"}}.Encode()
	_, err = svc.ExchangeCode(ctx, &OpenAIExchangeCodeInput{SessionID: first.SessionID, Code: callback})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	_, ok = svc.sessionStore.Get(first.SessionID)
	require.False(t, ok, "unknown code exchange outcome must not replay the session")

	// A new process uses the same settings and host path, but fresh PKCE/nonce.
	restartedRuntime, err := NewSIWCRegistrationRuntime(store, testSIWCEncryptor{}, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	require.NoError(t, err)
	restarted := NewOpenAIOAuthService(nil, client)
	restarted.siwcRegistration = restartedRuntime
	t.Cleanup(restarted.Stop)
	retry, err := restarted.GenerateSIWCAuthURLWithRegistration(ctx, nil, "", nil, first.RegistrationID)
	require.NoError(t, err)
	auth, err := url.Parse(retry.AuthURL)
	require.NoError(t, err)
	require.Equal(t, "oaiapp_issued", auth.Query().Get("client_id"))
	require.Equal(t, session.HostID, auth.Query().Get("ext_agent_host_id"))
	require.Empty(t, auth.Query().Get("agent_name_hint"))
	nextSession, ok := restarted.sessionStore.Get(retry.SessionID)
	require.True(t, ok)
	require.NotEqual(t, session.State, nextSession.State)
	require.NotEqual(t, session.Nonce, nextSession.Nonce)
	require.NotEqual(t, session.CodeVerifier, nextSession.CodeVerifier)
	require.Equal(t, 1, client.exchangeCalls)
}

func TestSIWCReturningAuthorizationBindsOriginalSubject(t *testing.T) {
	for _, expectedSubject := range []string{"subject-siwc", "another-subject"} {
		t.Run(expectedSubject, func(t *testing.T) {
			ctx := context.Background()
			identity := siwcfixture.New(t)
			runtime, _ := newTestSIWCRuntime(t)
			hostID, err := runtime.HostID(ctx)
			require.NoError(t, err)
			account := &domain.Account{ID: 701, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC, "client_id": "oaiapp_issued", "siwc_host_id": hostID, "siwc_subject": expectedSubject, "id_token": "retained-id-token", "email": "siwc@example.com"}}
			client := &siwcOAuthClientStub{}
			svc := NewOpenAIOAuthService(nil, client)
			svc.siwcRegistration = runtime
			svc.SetSIWCIdentityVerifier(identity.Verifier)
			t.Cleanup(svc.Stop)
			result, err := svc.GenerateSIWCAuthURLForAccount(ctx, nil, account)
			require.NoError(t, err)
			authURL, err := url.Parse(result.AuthURL)
			require.NoError(t, err)
			require.Equal(t, "retained-id-token", authURL.Query().Get("id_token_hint"))
			require.Equal(t, "siwc@example.com", authURL.Query().Get("login_hint"))
			session, ok := svc.sessionStore.Get(result.SessionID)
			require.True(t, ok)
			require.Equal(t, expectedSubject, session.ExpectedSubject)
			require.Equal(t, account.ID, session.AccountID)
			client.token = &sharedopenai.TokenResponse{AccessToken: "at", RefreshToken: "rt", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope, IDToken: identity.IDToken(session.Nonce)}
			// Returning callbacks may omit client_id.
			callback := session.RedirectURI + "?" + url.Values{"code": {"code"}, "state": {session.State}}.Encode()
			info, err := svc.ExchangeCode(ctx, &OpenAIExchangeCodeInput{SessionID: result.SessionID, Code: callback})
			if expectedSubject != "subject-siwc" {
				require.Error(t, err)
				require.Nil(t, info)
				return
			}
			require.NoError(t, err)
			require.Equal(t, hostID, info.HostID)
			require.Equal(t, result.RegistrationID, info.SIWCRegistrationID)
			record, err := runtime.Load(ctx, result.RegistrationID)
			require.NoError(t, err)
			require.Equal(t, account.ID, *record.AccountID)
			require.Equal(t, expectedSubject, record.ExpectedSubject)
		})
	}
}

func TestSIWCProductionProviderWiresDurableBoundaries(t *testing.T) {
	store := newTestSIWCRegistrationStore()
	secrets := &siwcJournalEncryptor{}
	account := &domain.Account{ID: 702, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth}
	repo := newSIWCJournalRepo(account)
	svc, err := ProvideOpenAIOAuthService(nil, &siwcOAuthClientStub{}, nil, sharedopenai.NewSessionStore(),
		nil, repo, secrets, nil, store, fixedSIWCHostIdentity{id: "urn:uuid:123e4567-e89b-42d3-a456-426614174000"})
	require.NoError(t, err)
	t.Cleanup(svc.Stop)
	require.NotNil(t, svc.siwcIdentityVerifier)
	require.NotNil(t, svc.siwcRegistration)
	require.Same(t, repo, svc.siwcAccounts)
	require.Same(t, secrets, svc.siwcSecrets)
	first, err := svc.GenerateSIWCAuthURLForAccount(context.Background(), nil, nil)
	require.NoError(t, err)
	second, err := svc.GenerateSIWCAuthURLForAccount(context.Background(), nil, nil)
	require.NoError(t, err)
	one, _ := svc.sessionStore.Get(first.SessionID)
	two, _ := svc.sessionStore.Get(second.SessionID)
	require.Equal(t, one.HostID, two.HostID)
	require.NotEqual(t, one.Nonce, two.Nonce)
}

func TestSIWCRefreshRequiresDurableAccountBeforeNetwork(t *testing.T) {
	client := &siwcOAuthClientStub{}
	svc := NewOpenAIOAuthService(nil, client)
	t.Cleanup(svc.Stop)
	account := &domain.Account{Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": domain.OpenAIAuthModeSIWC, "client_id": "oaiapp_issued", "refresh_token": "rt", "siwc_subject": "subject-siwc"}}
	_, err := svc.RefreshAccountToken(context.Background(), account)
	require.Error(t, err)
	require.Zero(t, client.refreshCalls)
}
