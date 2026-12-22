package authguard

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type fakeCipher struct {
	mu     sync.Mutex
	next   int
	values map[string]string
}

func newFakeCipher() *fakeCipher {
	return &fakeCipher{values: make(map[string]string)}
}

func (c *fakeCipher) Encrypt(value string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.next++
	key := fmt.Sprintf("cipher-%d", c.next)
	c.values[key] = value
	return key, nil
}

func (c *fakeCipher) Decrypt(value string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	plain, ok := c.values[value]
	if !ok {
		return "", errors.New("ciphertext not found")
	}
	return plain, nil
}

type fakeAccounts struct {
	Accounts
	mu            sync.Mutex
	accounts      map[int64]*domain.Account
	nextID        int64
	authorizeErr  error
	validateErr   error
	prepareErr    error
	inspectReason string
	inspectErr    error
	afterErr      error
	afterCalls    int
	prepared      []*domain.Account
}

func newFakeAccounts() *fakeAccounts {
	return &fakeAccounts{accounts: make(map[int64]*domain.Account), nextID: 1000}
}

func cloneAccount(account *domain.Account) *domain.Account {
	if account == nil {
		return nil
	}
	copy := *account
	copy.Credentials = maps.Clone(account.Credentials)
	copy.Extra = maps.Clone(account.Extra)
	if account.ProxyID != nil {
		id := *account.ProxyID
		copy.ProxyID = &id
	}
	return &copy
}

func (a *fakeAccounts) Get(_ context.Context, id int64) (*domain.Account, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	account, ok := a.accounts[id]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneAccount(account), nil
}

func (a *fakeAccounts) PrepareCreate(_ context.Context, _ int64, _ AccountDraft, credentials map[string]any) (*domain.Account, []domain.AccountGroup, error) {
	if a.prepareErr != nil {
		return nil, nil, a.prepareErr
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.nextID++
	account := &domain.Account{
		ID: a.nextID, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true, Credentials: maps.Clone(credentials),
	}
	a.prepared = append(a.prepared, cloneAccount(account))
	return cloneAccount(account), nil, nil
}

func (a *fakeAccounts) AuthorizeActor(context.Context, int64) error { return a.authorizeErr }
func (a *fakeAccounts) ValidateDraft(context.Context, int64, AccountDraft) error {
	return a.validateErr
}

func (a *fakeAccounts) Inspect(_ context.Context, account *domain.Account) (*domain.Account, string, error) {
	return account, a.inspectReason, a.inspectErr
}

func (a *fakeAccounts) AfterCommit(context.Context, *domain.Account) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.afterCalls++
	return a.afterErr
}

type fakeAuthorizer struct {
	Authorizer
	mu             sync.Mutex
	result         ExternalResult
	authorizeErr   error
	authorizeFn    func(Login) (ExternalResult, error)
	authorizeCalls []Login
	authorizeCtx   context.Context
	cancelErr      error
	cancelFn       func(context.Context, StoredSettings, string, string) error
	cancelCalls    []fakeCancelCall
}

type fakeCancelCall struct {
	Ctx      context.Context
	Settings StoredSettings
	Key      string
	ID       string
}

func newFakeAuthorizer() *fakeAuthorizer {
	return &fakeAuthorizer{}
}

func (a *fakeAuthorizer) Authorize(ctx context.Context, _ StoredSettings, _ string, login Login) (ExternalResult, error) {
	a.mu.Lock()
	a.authorizeCalls = append(a.authorizeCalls, login)
	a.authorizeCtx = ctx
	fn := a.authorizeFn
	result, err := a.result, a.authorizeErr
	a.mu.Unlock()
	if fn != nil {
		return fn(login)
	}
	return result, err
}

func (a *fakeAuthorizer) Cancel(ctx context.Context, settings StoredSettings, key, id string) error {
	a.mu.Lock()
	a.cancelCalls = append(a.cancelCalls, fakeCancelCall{Ctx: ctx, Settings: settings, Key: key, ID: id})
	fn, err := a.cancelFn, a.cancelErr
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, settings, key, id)
	}
	return err
}

type fakeStore struct {
	Store
	mu                   sync.Mutex
	settings             StoredSettings
	registrations        map[string]Registration
	jobs                 map[string]Job
	registrationBy       map[string]string
	accountReg           map[int64]string
	completeCalls        int
	captureCalls         int
	claimInspectionCalls int
	listFilters          []ListFilter
	completeFn           func(CommitPlan) (CommitResult, error)
}

func newFakeStore(settings StoredSettings) *fakeStore {
	return &fakeStore{
		settings: settings, registrations: make(map[string]Registration), jobs: make(map[string]Job),
		registrationBy: make(map[string]string), accountReg: make(map[int64]string),
	}
}

func (s *fakeStore) LoadSettings(context.Context) (StoredSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings, nil
}

func (s *fakeStore) SaveSettings(_ context.Context, expected int64, settings StoredSettings) (StoredSettings, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settings.Version != expected {
		return StoredSettings{}, ErrConflict
	}
	s.settings = settings
	return settings, nil
}

func (s *fakeStore) CreateRegistration(_ context.Context, registration Registration, job Job) (Registration, Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := fmt.Sprintf("%d:%s", registration.CreatorID, registration.ClientItemID)
	if priorID, ok := s.registrationBy[key]; ok {
		return s.registrations[priorID], s.projectJobLocked(s.lastJobLocked(priorID)), nil
	}
	s.registrations[registration.ID] = registration
	s.jobs[job.ID] = job
	s.registrationBy[key] = registration.ID
	if registration.AccountID != nil {
		s.accountReg[*registration.AccountID] = registration.ID
	}
	return registration, s.projectJobLocked(job), nil
}

func (s *fakeStore) lastJobLocked(registrationID string) Job {
	var found Job
	for _, job := range s.jobs {
		if job.RegistrationID == registrationID && (found.ID == "" || job.CreatedAt.After(found.CreatedAt)) {
			found = job
		}
	}
	return found
}

func (s *fakeStore) GetRegistration(_ context.Context, id string) (Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	reg, ok := s.registrations[id]
	if !ok {
		return Registration{}, ErrNotFound
	}
	return reg, nil
}

func (s *fakeStore) GetRegistrationByAccount(_ context.Context, accountID int64) (Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.accountReg[accountID]
	if !ok {
		return Registration{}, ErrNotFound
	}
	return s.registrations[id], nil
}

func (s *fakeStore) ListRegistrations(_ context.Context, filter ListFilter) (RegistrationPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listFilters = append(s.listFilters, filter)
	items := make([]Registration, 0, len(s.registrations))
	for _, registration := range s.registrations {
		items = append(items, registration)
	}
	return RegistrationPage{Items: items, Total: int64(len(items)), Page: 1, PageSize: len(items)}, nil
}

func (s *fakeStore) UpdateRegistration(_ context.Context, registration Registration, expected int64) (Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.registrations[registration.ID]
	if !ok {
		return Registration{}, ErrNotFound
	}
	if current.Revision != expected {
		return Registration{}, ErrConflict
	}
	s.registrations[registration.ID] = registration
	return registration, nil
}

func (s *fakeStore) Queue(_ context.Context, job Job) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A queued/running/retry job or a challenge whose remote cancellation is
	// still pending owns this registration. Reusing it prevents manual retry
	// from launching a second external login while the old session is cleaned.
	if existing := s.activeOrPendingLocked(job.RegistrationID); existing.ID != "" {
		return s.projectJobLocked(existing), nil
	}
	s.jobs[job.ID] = job
	return s.projectJobLocked(job), nil
}

func (s *fakeStore) GetJob(_ context.Context, id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	return s.projectJobLocked(job), nil
}

func (s *fakeStore) Cancel(_ context.Context, id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	// sync is an idempotent post-commit checkpoint and is never cancelled.
	if job.Stage != "sync" && (job.Active() || job.ChallengeCiphertext != "") {
		job.Status, job.Stage = "cancelled", "done"
		job.Reason = "cancelled"
		if job.ChallengeCiphertext != "" {
			// A pending remote session must remain visibly retryable until the
			// encrypted handle is successfully cleared by ClearChallenge.
			job.Reason = "external_cancel_pending"
		}
		job.BaselineCiphertext = ""
		job.LeaseToken, job.LeaseUntil = "", nil
		s.jobs[id] = job
	}
	return s.projectJobLocked(job), nil
}

func (s *fakeStore) SaveChallenge(_ context.Context, job Job) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.jobs[job.ID]
	if !ok {
		return Job{}, ErrNotFound
	}
	if current.Status == "cancelled" || current.Status == "superseded" {
		// Cancellation/supersession wins locally. Keep the late remote handle so
		// the caller can still cancel the already-created external session.
		current.ChallengeCiphertext = job.ChallengeCiphertext
		current.BaselineCiphertext = ""
		if current.Status == "cancelled" {
			current.Reason = "external_cancel_pending"
		}
		current.LeaseToken, current.LeaseUntil = "", nil
		s.jobs[job.ID] = current
		return s.projectJobLocked(current), nil
	}
	if current.Status != "running" || current.Stage != "authorize" ||
		current.LeaseToken != job.LeaseToken || current.ConfigVersion != job.ConfigVersion ||
		current.SecretVersion != job.SecretVersion {
		return Job{}, ErrLeaseLost
	}
	job.Status, job.Stage = "action_required", "done"
	job.BaselineCiphertext = ""
	job.LeaseToken, job.LeaseUntil = "", nil
	s.jobs[job.ID] = job
	return s.projectJobLocked(job), nil
}

func (s *fakeStore) ClearChallenge(_ context.Context, id, expectedCipher string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	job, ok := s.jobs[id]
	if !ok {
		return Job{}, ErrNotFound
	}
	if job.ChallengeCiphertext != expectedCipher {
		return s.projectJobLocked(job), ErrConflict
	}
	job.ChallengeCiphertext = ""
	if job.Status == "cancelled" {
		job.Reason = "cancelled"
	}
	s.jobs[id] = job
	return s.projectJobLocked(job), nil
}

func (s *fakeStore) activeOrPendingLocked(registrationID string) Job {
	var found Job
	for _, candidate := range s.jobs {
		if candidate.RegistrationID != registrationID ||
			!(candidate.Active() || candidate.ChallengeCiphertext != "") {
			continue
		}
		if found.ID == "" || candidate.ChallengeCiphertext != "" && found.ChallengeCiphertext == "" ||
			(candidate.ChallengeCiphertext != "") == (found.ChallengeCiphertext != "") && candidate.CreatedAt.After(found.CreatedAt) {
			found = candidate
		}
	}
	return found
}

func (s *fakeStore) projectJobLocked(job Job) Job {
	job.CanCancel = (job.Active() && job.Stage != "sync") || job.ChallengeCiphertext != ""
	return job
}

func (s *fakeStore) Claim(_ context.Context, leaseToken string, now time.Time) (Job, Registration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, job := range s.jobs {
		if !job.Active() || job.NextRunAt.After(now) {
			continue
		}
		reg, ok := s.registrations[job.RegistrationID]
		if !ok {
			continue
		}
		until := now.Add(time.Minute)
		job.Status = "running"
		job.LeaseToken, job.LeaseUntil = leaseToken, &until
		s.jobs[id] = job
		return s.projectJobLocked(job), reg, nil
	}
	return Job{}, Registration{}, ErrNotFound
}

func (s *fakeStore) SaveJob(_ context.Context, job Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, ok := s.jobs[job.ID]
	if !ok {
		return ErrNotFound
	}
	if current.Status == "cancelled" {
		// A remote-cancel failure keeps the local terminal state but publishes
		// the fixed retry reason while retaining the encrypted handle.
		if job.ChallengeCiphertext != "" && job.Reason == "external_cancel_pending" {
			current.Reason = job.Reason
			current.ChallengeCiphertext = job.ChallengeCiphertext
			s.jobs[job.ID] = current
		}
		return nil
	}
	s.jobs[job.ID] = job
	return nil
}

func (s *fakeStore) Complete(_ context.Context, job Job, plan CommitPlan) (CommitResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	registration, ok := s.registrations[job.RegistrationID]
	if !ok {
		return CommitResult{}, ErrNotFound
	}
	currentJob, ok := s.jobs[job.ID]
	if !ok || currentJob.Status != "running" || currentJob.Stage != "authorize" ||
		currentJob.LeaseToken != job.LeaseToken || currentJob.SecretVersion != job.SecretVersion ||
		currentJob.ConfigVersion != job.ConfigVersion {
		return CommitResult{}, ErrLeaseLost
	}
	if !registration.Enabled || registration.Revision != job.SecretVersion ||
		s.settings.TrustVersion != job.ConfigVersion {
		return CommitResult{}, ErrSuperseded
	}
	if plan.Account == nil {
		return CommitResult{}, ErrConflict
	}
	result := CommitResult{AccountID: plan.Account.ID}
	if s.completeFn != nil {
		var err error
		result, err = s.completeFn(plan)
		if err != nil {
			return CommitResult{}, err
		}
	}
	s.completeCalls++
	registration.Revision++
	registration.AccountID = &result.AccountID
	s.registrations[registration.ID] = registration
	currentJob.Stage, currentJob.Status = "sync", "running"
	currentJob.AccountID = &result.AccountID
	currentJob.BaselineCiphertext = ""
	s.jobs[job.ID] = currentJob
	return result, nil
}

func (s *fakeStore) CaptureFailure(_ context.Context, _ *domain.Account, _ string, job Job) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captureCalls++
	s.jobs[job.ID] = job
	return true, nil
}

func (s *fakeStore) ClaimInspection(context.Context, time.Time, time.Time) (Registration, error) {
	s.mu.Lock()
	s.claimInspectionCalls++
	s.mu.Unlock()
	return Registration{}, ErrNotFound
}

func (s *fakeStore) RecordInspection(context.Context, string, int64, time.Time, string) error {
	return nil
}

func defaultSettings(t *testing.T, cipher *fakeCipher) StoredSettings {
	t.Helper()
	envelope, err := json.Marshal(struct {
		Purpose string `json:"purpose"`
		Value   any    `json:"value"`
	}{Purpose: "service-key", Value: "service-key"})
	require.NoError(t, err)
	key, err := cipher.Encrypt(string(envelope))
	require.NoError(t, err)
	settings := DefaultSettings()
	settings.Enabled = true
	settings.AutoRecover = true
	settings.EndpointURL = "https://auth.example.test/authorize"
	settings.KeyCiphertext = key
	settings.TrustVersion = 1
	settings.MaxAttempts = 3
	return settings
}

func newTestService(t *testing.T) (*Service, *fakeStore, *fakeAuthorizer, *fakeAccounts, *fakeCipher) {
	t.Helper()
	cipher := newFakeCipher()
	store := newFakeStore(defaultSettings(t, cipher))
	authorizer := newFakeAuthorizer()
	accounts := newFakeAccounts()
	service := NewService(store, authorizer, accounts, cipher, true)
	return service, store, authorizer, accounts, cipher
}

func oauthAccount(id int64) *domain.Account {
	return &domain.Account{
		ID: id, Name: "existing", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true,
		Credentials: map[string]any{
			"email": "user@example.com", "chatgpt_account_id": "workspace-1",
			"chatgpt_user_id": "user-1", "access_token": "old-access", "refresh_token": "old-refresh",
		},
	}
}

func validImportRequest() ImportRequest {
	return ImportRequest{
		ClientRequestID: uuid.NewString(),
		Entries: []ImportEntry{{
			Login: Login{
				Email: " USER@EXAMPLE.COM ", Password: "  password with spaces  ",
				TOTPSecret: " jbsw y3dp ehpk 3pxp === ",
			},
			Name: " imported ",
		}},
		Options: AccountDraft{Name: "default"},
	}
}

func importExisting(t *testing.T, service *Service, accounts *fakeAccounts, request ImportRequest) (Registration, Job) {
	t.Helper()
	id := int64(42)
	accounts.accounts[id] = oauthAccount(id)
	request.Entries[0].AccountID = &id
	results, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Empty(t, results[0].Reason)
	require.NotNil(t, results[0].Registration)
	require.NotNil(t, results[0].Job)
	return *results[0].Registration, *results[0].Job
}

func makeAccessToken(email, workspace, user string) string {
	payload, _ := json.Marshal(map[string]any{
		"iss": "https://auth.openai.com", "sub": "subject", "client_id": "client-1",
		"exp":                            time.Now().Add(time.Hour).Unix(),
		"https://api.openai.com/profile": map[string]any{"email": email},
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": workspace, "chatgpt_user_id": user,
			"chatgpt_plan_type": "pro", "poid": "org-1",
		},
	})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func makeAccessTokenWithClaims(issuer, email, workspace, user string, expiry time.Time, clientID, organization string) string {
	payload, _ := json.Marshal(map[string]any{
		"iss": issuer, "sub": "subject", "client_id": clientID, "exp": expiry.Unix(),
		"https://api.openai.com/profile": map[string]any{"email": email},
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": workspace, "chatgpt_user_id": user,
			"chatgpt_plan_type": "pro", "poid": organization,
		},
	})
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
}

func configureSuccessfulExternal(authorizer *fakeAuthorizer, email string) {
	authorizer.result = ExternalResult{Credentials: map[string]any{
		"access_token":  makeAccessToken(email, "workspace-1", "user-1"),
		"refresh_token": "new-refresh", "id_token": "new-id",
	}}
}

func due(store *fakeStore, jobID string) Job {
	store.mu.Lock()
	defer store.mu.Unlock()
	job := store.jobs[jobID]
	job.NextRunAt = time.Now().Add(-time.Second)
	store.jobs[jobID] = job
	return job
}

func TestImportIsIdempotentPreservesPasswordWhitespaceAndHidesSecrets(t *testing.T) {
	service, store, _, accounts, cipher := newTestService(t)
	request := validImportRequest()
	registration, job := importExisting(t, service, accounts, request)
	require.NotEmpty(t, registration.LoginCiphertext)
	require.NotEmpty(t, job.BaselineCiphertext)

	var login Login
	require.NoError(t, service.open("login:"+registration.ID, registration.LoginCiphertext, &login))
	require.Equal(t, "user@example.com", login.Email)
	require.Equal(t, "  password with spaces  ", login.Password)
	require.Equal(t, "JBSWY3DPEHPK3PXP", login.TOTPSecret)

	encoded, err := json.Marshal(registration)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "password with spaces")
	require.NotContains(t, string(encoded), "JBSWY3DPEHPK3PXP")
	require.NotContains(t, string(encoded), registration.LoginCiphertext)

	again, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	require.Equal(t, registration.ID, again[0].Registration.ID)
	require.Equal(t, job.ID, again[0].Job.ID)
	require.Len(t, store.registrations, 1)

	request.Entries[0].Password = "different password"
	conflict, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	require.Equal(t, "conflict", conflict[0].Reason)
	require.NotNil(t, cipher)
}

func TestImportReturnsPerEntryValidationAndWorkspaceErrors(t *testing.T) {
	service, _, _, accounts, _ := newTestService(t)
	id := int64(42)
	accounts.accounts[id] = oauthAccount(id)
	request := validImportRequest()
	request.Entries = append(request.Entries,
		ImportEntry{Login: Login{Email: "not-an-email", Password: "pw", TOTPSecret: "JBSWY3DPEHPK3PXP"}},
		ImportEntry{Login: Login{
			Email: "other@example.com", Password: "pw", TOTPSecret: "JBSWY3DPEHPK3PXP", ExpectedWorkspaceID: "wrong-workspace",
		}, AccountID: &id},
	)
	results, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	require.Len(t, results, 3)
	require.Empty(t, results[0].Reason)
	require.Equal(t, "invalid_email", results[1].Reason)
	require.Equal(t, "workspace_mismatch", results[2].Reason)
}

func TestSaveSettingsRequiresKeyWhenTrustTargetChangesAndAdvancesTrustVersion(t *testing.T) {
	service, store, _, _, cipher := newTestService(t)
	current := store.settings
	input := UpdateSettings{Settings: current.Settings}
	input.EndpointURL = "https://new-auth.example.test/authorize"
	input.Key = ""
	_, err := service.SaveSettings(context.Background(), input)
	require.EqualError(t, err, "service_key_required")

	newKey, err := cipher.Encrypt("new-service-key")
	require.NoError(t, err)
	_ = newKey
	input.Key = "new-service-key"
	saved, err := service.SaveSettings(context.Background(), input)
	require.NoError(t, err)
	require.Equal(t, current.Version+1, saved.Version)
	require.Equal(t, current.TrustVersion+1, store.settings.TrustVersion)
	require.True(t, saved.HasKey)
	require.True(t, saved.EncryptionReady)
}

func TestWorkerCompletesAuthorizeAndSyncInOneRun(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	registration, job := importExisting(t, service, accounts, validImportRequest())
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		accounts.accounts[42] = cloneAccount(plan.Account)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}
	configureSuccessfulExternal(authorizer, registration.Email)

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", current.Status)
	require.Equal(t, "completed", current.Reason)
	require.Equal(t, 1, store.completeCalls)
	require.Equal(t, 1, accounts.afterCalls)
	updatedRegistration, err := store.GetRegistration(context.Background(), registration.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), updatedRegistration.Revision)
	updated, err := accounts.Get(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, "new-refresh", updated.GetCredential("refresh_token"))
	require.Equal(t, "new-id", updated.GetCredential("id_token"))
}

func TestWorkerRejectsCandidateBeforeCommit(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.result = ExternalResult{Credentials: map[string]any{
		"access_token":  makeAccessToken("other@example.com", "workspace-1", "user-1"),
		"refresh_token": "new-refresh", "id_token": "new-id",
	}}
	require.NoError(t, service.runNext(context.Background()))
	current, _ := store.GetJob(context.Background(), job.ID)
	require.Equal(t, "identity_mismatch", current.Reason)
	require.Zero(t, store.completeCalls)
	unchanged, _ := accounts.Get(context.Background(), 42)
	require.Equal(t, "old-refresh", unchanged.GetCredential("refresh_token"))
}

func TestWorkerDoesNotReauthorizeAfterSuccessfulCommitWhenSyncFails(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	registration, job := importExisting(t, service, accounts, validImportRequest())
	configureSuccessfulExternal(authorizer, "user@example.com")
	accounts.afterErr = errors.New("cache unavailable")
	require.NoError(t, service.runNext(context.Background()))
	waiting, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "sync", waiting.Stage)
	require.Equal(t, "running", waiting.Status)
	require.Equal(t, "cache_sync_pending", waiting.Reason)
	require.Empty(t, waiting.BaselineCiphertext)

	accounts.afterErr = nil
	due(store, job.ID)
	require.NoError(t, service.runNext(context.Background()))
	done, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", done.Status)
	require.Equal(t, 1, store.completeCalls)
	require.Len(t, authorizer.authorizeCalls, 1)
	require.Equal(t, registration.ID, done.RegistrationID)
}

func TestWorkerClassifiesExternalAuthorizationErrors(t *testing.T) {
	for _, test := range []struct {
		reason    string
		retryable bool
		status    string
	}{
		{"service_key_invalid", false, "action_required"},
		{"external_busy", true, "retry_wait"},
	} {
		t.Run(test.reason, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			_, job := importExisting(t, service, accounts, validImportRequest())
			authorizer.authorizeErr = &ExternalError{Reason: test.reason, Retryable: test.retryable}
			require.NoError(t, service.runNext(context.Background()))
			current, err := store.GetJob(context.Background(), job.ID)
			require.NoError(t, err)
			require.Equal(t, test.status, current.Status)
			require.Equal(t, test.reason, current.Reason)
			if test.retryable {
				due(store, job.ID)
				require.NoError(t, service.runNext(context.Background()))
				require.Len(t, authorizer.authorizeCalls, 2)
			}
		})
	}
}

func TestWorkerSupersedesCredentialOrProxyChanges(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(*domain.Account)
	}{
		{name: "credentials", mut: func(account *domain.Account) {
			account.Credentials["refresh_token"] = "changed-refresh"
		}},
		{name: "proxy", mut: func(account *domain.Account) {
			proxyID := int64(999)
			account.ProxyID = &proxyID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			_, job := importExisting(t, service, accounts, validImportRequest())
			configureSuccessfulExternal(authorizer, "user@example.com")
			authorizer.authorizeFn = func(Login) (ExternalResult, error) {
				accounts.mu.Lock()
				tc.mut(accounts.accounts[42])
				accounts.mu.Unlock()
				return authorizer.result, nil
			}
			require.NoError(t, service.runNext(context.Background()))
			current, _ := store.GetJob(context.Background(), job.ID)
			require.Equal(t, "superseded", current.Status)
			require.Equal(t, "credentials_changed", current.Reason)
			require.Zero(t, store.completeCalls)
		})
	}
}

func TestWorkerRejectsConfigurationOrLoginChangedDuringAuthorization(t *testing.T) {
	for _, change := range []string{"connection", "login"} {
		t.Run(change, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			reg, job := importExisting(t, service, accounts, validImportRequest())
			configureSuccessfulExternal(authorizer, reg.Email)
			result := authorizer.result
			authorizer.authorizeFn = func(Login) (ExternalResult, error) {
				store.mu.Lock()
				defer store.mu.Unlock()
				if change == "connection" {
					store.settings.TrustVersion++
				} else {
					changed := store.registrations[reg.ID]
					changed.Revision++
					store.registrations[reg.ID] = changed
				}
				return result, nil
			}

			require.NoError(t, service.runNext(context.Background()))
			current, err := store.GetJob(context.Background(), job.ID)
			require.NoError(t, err)
			require.Equal(t, "superseded", current.Status)
			require.Zero(t, store.completeCalls)
			require.Equal(t, "old-refresh", accounts.accounts[42].GetCredential("refresh_token"))
		})
	}
}

func TestWorkerRetriesOnlySyncAfterCacheFailure(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	configureSuccessfulExternal(authorizer, "user@example.com")
	accounts.afterErr = errors.New("cache unavailable")
	require.NoError(t, service.runNext(context.Background()))
	current, _ := store.GetJob(context.Background(), job.ID)
	require.Equal(t, "sync", current.Stage)
	require.Equal(t, "cache_sync_pending", current.Reason)
	accounts.afterErr = nil
	due(store, job.ID)
	require.NoError(t, service.runNext(context.Background()))
	current, _ = store.GetJob(context.Background(), job.ID)
	require.Equal(t, "succeeded", current.Status)
	require.Equal(t, "completed", current.Reason)
	require.Equal(t, 1, store.completeCalls)
	require.Len(t, authorizer.authorizeCalls, 1)
}

func TestSyncCheckpointSurvivesSettingsRegistrationAndActorChanges(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	registration, job := importExisting(t, service, accounts, validImportRequest())
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		accounts.mu.Lock()
		defer accounts.mu.Unlock()
		accounts.accounts[42] = cloneAccount(plan.Account)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}
	configureSuccessfulExternal(authorizer, registration.Email)
	accounts.afterErr = errors.New("cache unavailable")
	require.NoError(t, service.runNext(context.Background()))
	current, _ := store.GetJob(context.Background(), job.ID)
	require.Equal(t, "sync", current.Stage)
	require.Equal(t, "cache_sync_pending", current.Reason)

	store.mu.Lock()
	store.settings.Enabled = false
	store.settings.TrustVersion++
	registrationState := store.registrations[registration.ID]
	registrationState.Revision++
	store.registrations[registration.ID] = registrationState
	store.mu.Unlock()
	accounts.authorizeErr = errors.New("actor changed")
	accounts.afterErr = nil
	due(store, job.ID)
	require.NoError(t, service.runNext(context.Background()))
	current, _ = store.GetJob(context.Background(), job.ID)
	require.Equal(t, "succeeded", current.Status)
	require.Equal(t, "completed", current.Reason)
	require.Equal(t, 2, accounts.afterCalls)
}

func TestTickDisabledSkipsInspectionButStillRunsSyncCheckpoint(t *testing.T) {
	service, store, _, accounts, _ := newTestService(t)
	registration, job := importExisting(t, service, accounts, validImportRequest())
	store.mu.Lock()
	store.settings.Enabled = false
	store.settings.InspectionEnabled = true
	store.settings.Concurrency = 1
	current := store.jobs[job.ID]
	current.Stage, current.Status, current.AccountID = "sync", "running", ptrInt64(42)
	current.NextRunAt = time.Now().Add(-time.Second)
	store.jobs[job.ID] = current
	store.mu.Unlock()

	service.tick(context.Background())
	service.wg.Wait()
	current, _ = store.GetJob(context.Background(), job.ID)
	require.Equal(t, "succeeded", current.Status)
	require.Equal(t, 1, accounts.afterCalls)
	require.Zero(t, store.claimInspectionCalls)
	require.Equal(t, registration.ID, current.RegistrationID)
}

func TestNewImportPrepareCreateCommitsThroughComplete(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	request := validImportRequest()
	results, err := service.Import(context.Background(), 7, request)
	require.NoError(t, err)
	registration := *results[0].Registration
	require.Nil(t, registration.AccountID)
	require.Empty(t, accounts.accounts)

	configureSuccessfulExternal(authorizer, registration.Email)
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		require.NotNil(t, plan.Account)
		require.NotEmpty(t, accounts.prepared)
		accounts.accounts[plan.Account.ID] = cloneAccount(plan.Account)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}
	require.NoError(t, service.runNext(context.Background()))
	require.Len(t, accounts.prepared, 1)
	require.Equal(t, 1, store.completeCalls)
	require.Len(t, accounts.accounts, 1)
	current, err := store.GetJob(context.Background(), results[0].Job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", current.Status)
}

func TestNewImportCommitsWithoutRequiringExistingBusinessRoute(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	results, err := service.Import(context.Background(), 7, validImportRequest())
	require.NoError(t, err)
	registration, job := *results[0].Registration, *results[0].Job
	configureSuccessfulExternal(authorizer, registration.Email)
	store.completeFn = func(plan CommitPlan) (CommitResult, error) {
		require.Nil(t, plan.Expected)
		require.Nil(t, plan.Account.ProxyID)
		require.Nil(t, plan.Account.EgressBinding)
		accounts.accounts[plan.Account.ID] = cloneAccount(plan.Account)
		return CommitResult{AccountID: plan.Account.ID}, nil
	}

	require.NoError(t, service.runNext(context.Background()))

	completed, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "succeeded", completed.Status)
	require.Equal(t, 1, store.completeCalls)
	require.Equal(t, 1, accounts.afterCalls)
}

func TestFailureWithDisabledOrUnstableGlobalServiceCapturesTerminalPause(t *testing.T) {
	for _, tc := range []struct {
		name      string
		enabled   bool
		stableKey bool
	}{
		{name: "disabled", enabled: false, stableKey: true},
		{name: "unstable key", enabled: true, stableKey: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, store, authorizer, accounts, _ := newTestService(t)
			_, _ = importExisting(t, service, accounts, validImportRequest())
			store.settings.Enabled = tc.enabled
			service.stableKey = tc.stableKey
			handled, err := service.HandleAuthorizationFailure(
				context.Background(), accounts.accounts[42], "token_revoked",
			)
			require.NoError(t, err)
			require.True(t, handled)
			require.Equal(t, 1, store.captureCalls)
			require.Empty(t, authorizer.authorizeCalls)
			var captured Job
			for _, job := range store.jobs {
				if job.Kind == "automatic" {
					captured = job
				}
			}
			require.Equal(t, "action_required", captured.Status)
			require.Equal(t, "done", captured.Stage)
			require.Equal(t, "token_revoked", captured.Reason)
		})
	}
}

func TestCandidateRejectsIdentityWorkspaceIssuerExpiryAndRefreshFailures(t *testing.T) {
	baseLogin := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	baseResult := func(token string) ExternalResult {
		return ExternalResult{
			Credentials: map[string]any{"access_token": token, "refresh_token": "refresh", "id_token": "id"},
		}
	}
	tests := []struct {
		name   string
		login  Login
		token  string
		result ExternalResult
	}{
		{name: "email mismatch", login: baseLogin, token: makeAccessToken("other@example.com", "workspace-1", "user-1")},
		{name: "workspace mismatch", login: baseLogin, token: makeAccessToken("user@example.com", "workspace-2", "user-1")},
		{name: "issuer mismatch", login: baseLogin, token: makeAccessTokenWithClaims("https://issuer.invalid", "user@example.com", "workspace-1", "user-1", time.Now().Add(time.Hour), "client-1", "org-1")},
		{name: "expired", login: baseLogin, token: makeAccessTokenWithClaims("https://auth.openai.com", "user@example.com", "workspace-1", "user-1", time.Now().Add(-time.Hour), "client-1", "org-1")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := candidate(tc.login, nil, baseResult(tc.token))
			require.Error(t, err)
		})
	}
	missingRefresh := baseResult(makeAccessToken("user@example.com", "workspace-1", "user-1"))
	delete(missingRefresh.Credentials, "refresh_token")
	_, err := candidate(baseLogin, nil, missingRefresh)
	require.Error(t, err)
}

func TestCandidateRequiresIDTokenAndPreservesExistingOnInvalidResult(t *testing.T) {
	login := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	token := makeAccessToken(login.Email, "workspace-1", "user-1")
	expected := oauthAccount(42)
	expected.Credentials["id_token"] = "old-id"

	for _, tc := range []struct {
		name  string
		value any
	}{
		{name: "missing", value: nil},
		{name: "empty", value: ""},
		{name: "wrong type", value: 123},
		{name: "too large", value: strings.Repeat("x", 128*1024+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			credentials := map[string]any{
				"access_token": token, "refresh_token": "refresh",
			}
			if tc.value != nil {
				credentials["id_token"] = tc.value
			}
			_, err := candidate(login, expected, ExternalResult{
				Credentials: credentials,
			})
			require.Error(t, err)
			require.Equal(t, "old-id", expected.GetCredential("id_token"))
		})
	}

	account, err := candidate(login, expected, ExternalResult{
		Credentials: map[string]any{
			"access_token": token, "refresh_token": "refresh", "id_token": " new-id ",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "new-id", account.GetCredential("id_token"))
}

func TestCandidateCopiesClientIDAndPreservesExistingOrganizationWhenClaimMissing(t *testing.T) {
	login := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	token := makeAccessTokenWithClaims("https://auth.openai.com", login.Email, "workspace-1", "user-1", time.Now().Add(time.Hour), "client-1", "")
	expected := oauthAccount(42)
	expected.Credentials["organization_id"] = "legacy-org"
	result := ExternalResult{
		Credentials: map[string]any{
			"access_token": token, "refresh_token": "refresh", "id_token": "id", "client_id": "client-1",
		},
	}
	account, err := candidate(login, expected, result)
	require.NoError(t, err)
	require.Equal(t, "client-1", account.GetCredential("client_id"))
	require.Equal(t, "legacy-org", account.GetCredential("organization_id"))
}

func TestCandidateRejectsMaxInt64TokenVersionOverflow(t *testing.T) {
	login := Login{Email: "user@example.com", ExpectedWorkspaceID: "workspace-1"}
	expected := oauthAccount(42)
	expected.Credentials["_token_version"] = strconv.FormatInt(math.MaxInt64, 10)
	result := ExternalResult{
		Credentials: map[string]any{
			"access_token":  makeAccessToken(login.Email, "workspace-1", "user-1"),
			"refresh_token": "refresh", "id_token": "id",
		},
	}
	_, err := candidate(login, expected, result)
	require.Error(t, err)
}

func TestAutomaticFailureStopsWhenAutoRecoverOffButManualJobCanRun(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	store.settings.AutoRecover = false
	registration, job := importExisting(t, service, accounts, validImportRequest())
	store.mu.Lock()
	initial := store.jobs[job.ID]
	initial.Status, initial.Stage = "succeeded", "done"
	store.jobs[job.ID] = initial
	store.mu.Unlock()
	handled, err := service.HandleAuthorizationFailure(context.Background(), accounts.accounts[42], "token_revoked")
	require.NoError(t, err)
	require.True(t, handled)
	require.Equal(t, 1, store.captureCalls)
	var captured Job
	for _, candidate := range store.jobs {
		if candidate.RegistrationID == registration.ID && candidate.Kind == "automatic" {
			captured = candidate
		}
	}
	require.Equal(t, "action_required", captured.Status)
	require.Equal(t, "done", captured.Stage)
	require.Empty(t, captured.BaselineCiphertext)

	configureSuccessfulExternal(authorizer, registration.Email)
	manual, err := service.Retry(context.Background(), registration.ID)
	require.NoError(t, err)
	require.Equal(t, "manual", manual.Kind)
	require.NoError(t, service.runNext(context.Background()))
	current, _ := store.GetJob(context.Background(), manual.ID)
	require.Equal(t, "succeeded", current.Status)
}

func TestUnknownAuthorizationResultStopsWithoutRetryingPost(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.authorizeErr = errors.New("lost response")
	require.NoError(t, service.runNext(context.Background()))
	current, _ := store.GetJob(context.Background(), job.ID)
	require.Equal(t, "action_required", current.Status)
	require.Equal(t, "service_unavailable", current.Reason)
	require.Len(t, authorizer.authorizeCalls, 1)
}

func TestAuthorizeReceivesJobDeadline(t *testing.T) {
	service, _, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	authorizer.authorizeFn = func(Login) (ExternalResult, error) {
		authorizer.mu.Lock()
		ctx := authorizer.authorizeCtx
		authorizer.mu.Unlock()
		require.NotNil(t, ctx)
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		require.WithinDuration(t, job.Deadline, deadline, 100*time.Millisecond)
		return ExternalResult{}, errors.New("lost response")
	}
	require.NoError(t, service.runNext(context.Background()))
}

func TestExpiredAuthorizationLeaseDoesNotRepeatUnknownLogin(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	store.mu.Lock()
	job.Status = "running"
	job.Deadline = time.Now().Add(-time.Minute)
	store.jobs[job.ID] = job
	store.mu.Unlock()

	require.NoError(t, service.runNext(context.Background()))
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "action_required", current.Status)
	require.Equal(t, "deadline_exceeded", current.Reason)
	require.Empty(t, authorizer.authorizeCalls)
}

func TestCancelDuringAuthorizationDoesNotPersistLateResult(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, job := importExisting(t, service, accounts, validImportRequest())
	entered := make(chan struct{})
	release := make(chan struct{})
	authorizer.authorizeFn = func(Login) (ExternalResult, error) {
		close(entered)
		<-release
		return ExternalResult{Credentials: map[string]any{
			"access_token":  makeAccessToken("user@example.com", "workspace-1", "user-1"),
			"refresh_token": "late-refresh", "id_token": "late-id",
		}}, nil
	}
	done := make(chan error, 1)
	go func() { done <- service.runNext(context.Background()) }()
	<-entered
	_, err := service.Cancel(context.Background(), job.ID)
	require.NoError(t, err)
	close(release)
	require.ErrorIs(t, <-done, ErrLeaseLost)
	current, err := store.GetJob(context.Background(), job.ID)
	require.NoError(t, err)
	require.Equal(t, "cancelled", current.Status)
	require.Zero(t, store.completeCalls)
	unchanged, err := accounts.Get(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, "old-refresh", unchanged.GetCredential("refresh_token"))
}

func TestTickDoesNotBlockOnExternalAuthorization(t *testing.T) {
	service, store, authorizer, accounts, _ := newTestService(t)
	_, _ = importExisting(t, service, accounts, validImportRequest())
	store.settings.Concurrency = 1
	entered := make(chan struct{})
	release := make(chan struct{})
	authorizer.authorizeFn = func(Login) (ExternalResult, error) {
		close(entered)
		<-release
		return ExternalResult{}, errors.New("external busy")
	}
	start := time.Now()
	service.tick(context.Background())
	require.Less(t, time.Since(start), 500*time.Millisecond)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("authorization worker did not start")
	}
	service.tick(context.Background())
	close(release)
	service.wg.Wait()
	require.Len(t, authorizer.authorizeCalls, 1)
}

func TestWorkerPermissionFailureAndTerminalExternalFailure(t *testing.T) {
	t.Run("permission", func(t *testing.T) {
		service, store, _, accounts, _ := newTestService(t)
		_, job := importExisting(t, service, accounts, validImportRequest())
		accounts.authorizeErr = errors.New("actor gone")
		require.NoError(t, service.runNext(context.Background()))
		current, _ := store.GetJob(context.Background(), job.ID)
		require.Equal(t, "actor_permission_changed", current.Reason)
		require.Equal(t, "action_required", current.Status)
	})
	t.Run("terminal external failure", func(t *testing.T) {
		service, store, authorizer, accounts, _ := newTestService(t)
		_, job := importExisting(t, service, accounts, validImportRequest())
		authorizer.authorizeErr = &ExternalError{Reason: "account_disabled", Retryable: true}
		require.NoError(t, service.runNext(context.Background()))
		current, _ := store.GetJob(context.Background(), job.ID)
		require.Equal(t, "action_required", current.Status)
		require.Equal(t, "account_disabled", current.Reason)
		require.Equal(t, 1, job.Attempt)
	})
}

func TestEncryptionPurposeCannotCrossRead(t *testing.T) {
	service, _, _, accounts, _ := newTestService(t)
	registration, _ := importExisting(t, service, accounts, validImportRequest())
	var login Login
	require.Error(t, service.open("baseline:"+registration.ID, registration.LoginCiphertext, &login))
}

func ptrInt64(value int64) *int64 { return &value }

func TestReasonAndProjectionRemainClosed(t *testing.T) {
	require.Equal(t, "authorization_failed", Reason("remote prose containing secrets"))
	raw, err := json.Marshal(Job{
		ID: "visible-job", Reason: "completed",
		BaselineCiphertext: "baseline-secret",
		LeaseToken:         "lease-secret",
	})
	require.NoError(t, err)
	require.Contains(t, string(raw), "visible-job")
	for _, secret := range []string{"baseline-secret", "lease-secret"} {
		require.NotContains(t, string(raw), secret)
	}
}
