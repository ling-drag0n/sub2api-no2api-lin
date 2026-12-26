package authguard

import (
	"context"
	"errors"
	"maps"
	"sync"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type fakeSIWCOwner struct {
	mu                   sync.Mutex
	startCalls           int
	startAccount         *domain.Account
	startProxyID         *int64
	startRegistrationIDs []string
	exchangeCalls        int
	exchangeID           string
	exchangeURL          string
	exchangeProxyID      *int64
	session              *SIWCSession
	credentials          map[string]any
	startErr             error
	exchangeErr          error
	events               *[]string
}

func (f *fakeSIWCOwner) StartSIWC(_ context.Context, proxyID *int64, account *domain.Account, registrationID string) (*SIWCSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startCalls++
	f.startAccount = account
	if proxyID != nil {
		id := *proxyID
		f.startProxyID = &id
	}
	f.startRegistrationIDs = append(f.startRegistrationIDs, registrationID)
	if f.events != nil {
		*f.events = append(*f.events, "start")
	}
	if f.startErr != nil {
		return nil, f.startErr
	}
	return f.session, nil
}

func (f *fakeSIWCOwner) ExchangeSIWC(_ context.Context, sessionID, callbackURL string, proxyID *int64) (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exchangeCalls++
	f.exchangeID, f.exchangeURL = sessionID, callbackURL
	if proxyID != nil {
		id := *proxyID
		f.exchangeProxyID = &id
	}
	if f.events != nil {
		*f.events = append(*f.events, "exchange")
	}
	if f.exchangeErr != nil {
		return nil, f.exchangeErr
	}
	return maps.Clone(f.credentials), nil
}

func testSIWCWorkerSession() *SIWCSession {
	return &SIWCSession{
		SessionID:        "siwc-session-1",
		AuthorizationURL: "https://auth.openai.com/api/accounts/authorize?fixture=1",
		RedirectURI:      "http://127.0.0.1:1455/auth/callback",
	}
}

func testExistingSIWCAccount(id int64) *domain.Account {
	credentials := siwcCandidateCredentials()
	credentials["access_token"] = "old-opaque-access"
	credentials["refresh_token"] = "old-refresh"
	credentials["id_token"] = "old-id-token"
	return &domain.Account{
		ID: id, Name: "existing-siwc", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true, Credentials: credentials,
	}
}

func importSIWCRegistration(t *testing.T, service *Service, accounts *fakeAccounts, id int64, profile string) (Registration, Job) {
	t.Helper()
	accounts.accounts[id] = testExistingSIWCAccount(id)
	request := validImportRequest()
	request.Entries[0].AccountID = &id
	request.Entries[0].OAuthProfile = profile
	results, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	require.Empty(t, results[0].Reason)
	return *results[0].Registration, *results[0].Job
}

func TestSIWCWorkerReturningAccountRunsStartCallbackExchangeAndComplete(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	events := make([]string, 0, 4)
	owner := &fakeSIWCOwner{
		session:     testSIWCWorkerSession(),
		credentials: siwcCandidateCredentials(),
		events:      &events,
	}
	service.SetSIWCSessionOwner(owner)
	registration, job := importSIWCRegistration(t, service, accounts, 42, OAuthProfileSIWC)
	authorizer.authorizeFn = func(login Login) (ExternalResult, error) {
		require.NotNil(t, login.SIWCSession)
		require.Equal(t, owner.session.SessionID, login.SIWCSession.SessionID)
		events = append(events, "callback")
		return ExternalResult{
			OAuthProfile: OAuthProfileSIWC,
			SessionID:    owner.session.SessionID,
			CallbackURL:  "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture",
		}, nil
	}
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		events = append(events, "complete")
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		accounts.accounts[42] = cloneAccount(plan.Account)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", current.Status)
	require.Equal(t, []string{"start", "callback", "exchange", "complete"}, events)
	require.Equal(t, 1, owner.startCalls)
	require.Equal(t, 1, owner.exchangeCalls)
	require.Equal(t, owner.session.SessionID, owner.exchangeID)
	require.Contains(t, owner.exchangeURL, "callback")
	require.Equal(t, 1, store.completeCalls)
	require.Equal(t, registration.ID, current.RegistrationID)
}

func TestSIWCWorkerExistingAccountNilProxyDoesNotInheritDraftProxy(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	owner := &fakeSIWCOwner{
		session:     testSIWCWorkerSession(),
		credentials: siwcCandidateCredentials(),
	}
	service.SetSIWCSessionOwner(owner)

	accountID := int64(42)
	accounts.accounts[accountID] = testExistingSIWCAccount(accountID)
	draftProxyID := int64(17)
	request := validImportRequest()
	request.Options.ProxyID = &draftProxyID
	request.Entries[0].AccountID = &accountID
	request.Entries[0].OAuthProfile = OAuthProfileSIWC
	_, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)

	authorizer.authorizeFn = func(login Login) (ExternalResult, error) {
		return ExternalResult{
			OAuthProfile: OAuthProfileSIWC,
			SessionID:    owner.session.SessionID,
			CallbackURL:  "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture",
		}, nil
	}
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		return CommitResult{AccountID: plan.Account.ID}, nil
	}

	require.NoError(t, service.runNext(context.Background()))
	require.Nil(t, owner.startProxyID)
	require.Nil(t, owner.exchangeProxyID)
}

func TestSIWCWorkerNewAccountUsesDraftProxy(t *testing.T) {
	service, store, authorizer, _, _ := newTestService(t)
	owner := &fakeSIWCOwner{
		session:     testSIWCWorkerSession(),
		credentials: siwcCandidateCredentials(),
	}
	service.SetSIWCSessionOwner(owner)

	draftProxyID := int64(23)
	request := validImportRequest()
	request.Options.ProxyID = &draftProxyID
	request.Entries[0].OAuthProfile = OAuthProfileSIWC
	_, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)

	authorizer.authorizeFn = func(login Login) (ExternalResult, error) {
		return ExternalResult{
			OAuthProfile: OAuthProfileSIWC,
			SessionID:    owner.session.SessionID,
			CallbackURL:  "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture",
		}, nil
	}
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		return CommitResult{AccountID: plan.Account.ID}, nil
	}

	require.NoError(t, service.runNext(context.Background()))
	require.NotNil(t, owner.startProxyID)
	require.Equal(t, draftProxyID, *owner.startProxyID)
	require.NotNil(t, owner.exchangeProxyID)
	require.Equal(t, draftProxyID, *owner.exchangeProxyID)
}

func TestSIWCWorkerFirstAuthorizationCreatesAccountThroughOwner(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	events := make([]string, 0, 4)
	owner := &fakeSIWCOwner{
		session:     testSIWCWorkerSession(),
		credentials: siwcCandidateCredentials(),
		events:      &events,
	}
	service.SetSIWCSessionOwner(owner)
	request := validImportRequest()
	request.Entries[0].OAuthProfile = OAuthProfileSIWC
	results, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	registration, job := *results[0].Registration, *results[0].Job
	authorizer.authorizeFn = func(login Login) (ExternalResult, error) {
		require.NotNil(t, login.SIWCSession)
		events = append(events, "callback")
		return ExternalResult{OAuthProfile: OAuthProfileSIWC, SessionID: owner.session.SessionID, CallbackURL: "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture"}, nil
	}
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		events = append(events, "complete")
		require.Nil(t, plan.Expected)
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		accounts.accounts[plan.Account.ID] = cloneAccount(plan.Account)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", current.Status)
	require.Equal(t, []string{"start", "callback", "exchange", "complete"}, events)
	require.Nil(t, owner.startAccount)
	require.Equal(t, registration.ID, current.RegistrationID)
}

func TestSIWCWorkerOwnerMissingDoesNotCallExternalAuthorizer(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importSIWCRegistration(t, service, accounts, 42, OAuthProfileSIWC)

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", current.Status)
	require.Equal(t, "service_not_ready", current.Reason)
	require.Empty(t, authorizer.authorizeCalls)
	require.Zero(t, store.completeCalls)
}

func TestSIWCWorkerSubjectMismatchDoesNotCommit(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	ownerCredentials := siwcCandidateCredentials()
	ownerCredentials["siwc_subject"] = "new-subject"
	owner := &fakeSIWCOwner{session: testSIWCWorkerSession(), credentials: ownerCredentials}
	service.SetSIWCSessionOwner(owner)
	_, job := importSIWCRegistration(t, service, accounts, 42, OAuthProfileSIWC)
	authorizer.result = ExternalResult{OAuthProfile: OAuthProfileSIWC, SessionID: owner.session.SessionID, CallbackURL: "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture"}

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", current.Status)
	require.Equal(t, "identity_mismatch", current.Reason)
	require.Equal(t, 1, len(authorizer.authorizeCalls))
	require.Equal(t, 1, owner.exchangeCalls)
	require.Zero(t, store.completeCalls)
	unchanged, err := accounts.Get(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, "old-refresh", unchanged.GetCredential("refresh_token"))
}

func TestSIWCWorkerOwnerErrorDoesNotReplayOrCommit(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	owner := &fakeSIWCOwner{session: testSIWCWorkerSession(), startErr: errors.New("owner unavailable")}
	service.SetSIWCSessionOwner(owner)
	_, job := importSIWCRegistration(t, service, accounts, 42, OAuthProfileSIWC)

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", current.Status)
	require.Equal(t, "service_unavailable", current.Reason)
	require.Empty(t, authorizer.authorizeCalls)
	require.Zero(t, store.completeCalls)
	require.Equal(t, 1, owner.startCalls)
	require.Equal(t, 0, owner.exchangeCalls)
}

func TestSIWCWorkerRetryReusesPendingRegistrationID(t *testing.T) {
	service, store, authorizer, _, _ := newTestService(t)
	owner := &fakeSIWCOwner{
		session:     testSIWCWorkerSession(),
		credentials: siwcCandidateCredentials(),
		exchangeErr: errors.New("token exchange outcome unknown"),
	}
	service.SetSIWCSessionOwner(owner)
	request := validImportRequest()
	request.Entries[0].OAuthProfile = OAuthProfileSIWC
	results, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	registration, job := *results[0].Registration, *results[0].Job
	authorizer.authorizeFn = func(login Login) (ExternalResult, error) {
		require.NotNil(t, login.SIWCSession)
		return ExternalResult{
			OAuthProfile: OAuthProfileSIWC,
			SessionID:    owner.session.SessionID,
			CallbackURL:  "http://127.0.0.1:1455/auth/callback?code=fixture&state=fixture",
		}, nil
	}

	require.NoError(t, service.runNext(context.Background()))
	failed, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", failed.Status)

	owner.exchangeErr = nil
	_, err = service.Retry(context.Background(), registration.ID)
	require.NoError(t, err)
	require.NoError(t, service.runNext(context.Background()))
	require.Len(t, owner.startRegistrationIDs, 2)
	require.Equal(t, owner.startRegistrationIDs[0], owner.startRegistrationIDs[1])
	require.Equal(t, siwcRegistrationID(registration.ID, nil), owner.startRegistrationIDs[0])
}

func TestSIWCRegistrationIDScopesBoundAccountAfterFirstCommit(t *testing.T) {
	const registrationID = "registration-1"
	require.Equal(t, "authguard:registration-1:new", siwcRegistrationID(registrationID, nil))
	require.Equal(t, "authguard:registration-1:account:42", siwcRegistrationID(registrationID, &domain.Account{ID: 42}))
}
