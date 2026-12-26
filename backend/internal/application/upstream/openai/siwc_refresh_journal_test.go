package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	sharedopenai "github.com/DR-lin-eng/sub2api-no2api/internal/shared/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil/siwcfixture"
	"github.com/stretchr/testify/require"
)

// siwcJournalRepo models the repository boundary as a JSON-backed document:
// every read and successful CAS gets an independent credentials map. This
// catches accidental mutation of a stale snapshot in the journal flow.
type siwcJournalRepo struct {
	ports.AccountRepository

	mu          sync.Mutex
	account     *domain.Account
	casCalls    int
	failFromCAS int
	failErr     error
}

func newSIWCJournalRepo(account *domain.Account) *siwcJournalRepo {
	return &siwcJournalRepo{account: cloneSIWCJournalAccount(account)}
}

func (r *siwcJournalRepo) GetByID(_ context.Context, id int64) (*domain.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account == nil || r.account.ID != id {
		return nil, errors.New("account not found")
	}
	return cloneSIWCJournalAccount(r.account), nil
}

func (r *siwcJournalRepo) UpdateOpenAIOAuthCredentialsIfUnchanged(
	_ context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	credentials map[string]any,
) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.casCalls++
	if r.failFromCAS > 0 && r.casCalls >= r.failFromCAS {
		if r.failErr == nil {
			r.failErr = errors.New("injected CAS persistence failure")
		}
		return false, r.failErr
	}
	if r.account == nil || r.account.ID != id ||
		!reflect.DeepEqual(r.account.Credentials, expectedCredentials) ||
		!reflect.DeepEqual(r.account.ProxyID, expectedProxyID) {
		return false, nil
	}
	r.account.Credentials = cloneSIWCCredentials(credentials)
	return true, nil
}

func (r *siwcJournalRepo) snapshot() *domain.Account {
	r.mu.Lock()
	defer r.mu.Unlock()
	return cloneSIWCJournalAccount(r.account)
}

type siwcJournalEncryptor struct {
	mu       sync.Mutex
	values   map[string]string
	encCalls int
}

func (e *siwcJournalEncryptor) Encrypt(plaintext string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.values == nil {
		e.values = make(map[string]string)
	}
	e.encCalls++
	key := fmt.Sprintf("receipt-%d", e.encCalls)
	e.values[key] = plaintext
	return key, nil
}

func (e *siwcJournalEncryptor) Decrypt(ciphertext string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	value, ok := e.values[ciphertext]
	if !ok {
		return "", errors.New("receipt not found")
	}
	return value, nil
}

type rejectingSIWCIdentityVerifier struct{ err error }

func (v rejectingSIWCIdentityVerifier) Verify(context.Context, string, string, string, string) (*sharedopenai.SIWCVerifiedIdentity, error) {
	return nil, v.err
}

type blockingSIWCRefreshClient struct {
	openaiOAuthClientStateStub
	mu                sync.Mutex
	calls             int
	refreshes         []string
	entered           chan struct{}
	release           chan struct{}
	token             *sharedopenai.TokenResponse
	refreshErr        error
	returnAfterCancel bool
}

func (c *blockingSIWCRefreshClient) RefreshSIWCToken(ctx context.Context, refreshToken, _ string, _ string) (*sharedopenai.TokenResponse, error) {
	c.mu.Lock()
	c.calls++
	c.refreshes = append(c.refreshes, refreshToken)
	call := c.calls
	c.mu.Unlock()
	if call == 1 && c.entered != nil {
		close(c.entered)
	}
	if c.refreshErr != nil {
		return nil, c.refreshErr
	}
	if c.release != nil {
		select {
		case <-c.release:
		case <-ctx.Done():
			if !c.returnAfterCancel {
				return nil, ctx.Err()
			}
		}
	}
	if c.returnAfterCancel && ctx.Err() != nil {
		return c.token, nil
	}
	return c.token, nil
}

func (c *blockingSIWCRefreshClient) ExchangeSIWCCode(context.Context, string, string, string, string, string) (*sharedopenai.TokenResponse, error) {
	return c.token, nil
}

func (c *blockingSIWCRefreshClient) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func newDurableSIWCService(
	t *testing.T,
	client ports.OpenAIOAuthClient,
	repo *siwcJournalRepo,
	secrets *siwcJournalEncryptor,
	verifier sharedopenai.SIWCIdentityVerifier,
) *OpenAIOAuthService {
	t.Helper()
	svc := NewOpenAIOAuthService(nil, client)
	svc.SetSIWCIdentityVerifier(verifier)
	svc.SetSIWCRefreshStorage(repo, secrets, nil)
	t.Cleanup(svc.Stop)
	return svc
}

func newDurableSIWCAccount(identity *siwcfixture.Fixture) *domain.Account {
	return &domain.Account{
		ID:       901,
		Platform: domain.PlatformOpenAI,
		Type:     domain.AccountTypeOAuth,
		Status:   domain.StatusActive,
		Credentials: map[string]any{
			"auth_mode":     domain.OpenAIAuthModeSIWC,
			"client_id":     "oaiapp_issued",
			"refresh_token": "old-refresh-token",
			"access_token":  "old-access-token",
			"id_token":      identity.IDToken(""),
			"email":         "siwc@example.com",
			"scope":         sharedopenai.SIWCScope,
			"siwc_subject":  "subject-siwc",
			"device_id":     "device-901",
			"siwc_host_id":  "host-901",
		},
	}
}

func cloneSIWCCredentials(credentials map[string]any) map[string]any {
	if credentials == nil {
		return nil
	}
	var clone map[string]any
	if err := jsonCloneSIWC(credentials, &clone); err != nil {
		panic(err)
	}
	return clone
}

func jsonCloneSIWC(value any, target any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func cloneSIWCJournalAccount(account *domain.Account) *domain.Account {
	if account == nil {
		return nil
	}
	clone := *account
	clone.Credentials = cloneSIWCCredentials(account.Credentials)
	if account.ProxyID != nil {
		proxyID := *account.ProxyID
		clone.ProxyID = &proxyID
	}
	return &clone
}

func TestSIWCRefreshJournalConcurrentClaimSendsOnce(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{
		entered: make(chan struct{}), release: make(chan struct{}),
		token: &sharedopenai.TokenResponse{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope},
	}
	svc1 := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	svc2 := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	a1, a2 := cloneSIWCJournalAccount(baseline), cloneSIWCJournalAccount(baseline)
	first := make(chan error, 1)
	go func() { _, err := svc1.RefreshAccountToken(context.Background(), a1); first <- err }()
	select {
	case <-client.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh POST did not start")
	}
	_, secondErr := svc2.RefreshAccountToken(context.Background(), a2)
	require.ErrorContains(t, secondErr, "outcome is unknown")
	close(client.release)
	require.NoError(t, <-first)
	require.Equal(t, 1, client.callCount())
	require.Equal(t, "new-refresh", repo.snapshot().GetCredential("refresh_token"))
}

func TestSIWCRefreshJournalTimeoutThenRestartDoesNotReplay(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	secrets := &siwcJournalEncryptor{}
	firstClient := &blockingSIWCRefreshClient{
		token:      &sharedopenai.TokenResponse{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope},
		refreshErr: context.DeadlineExceeded,
	}
	svc1 := newDurableSIWCService(t, firstClient, repo, secrets, identity.Verifier)
	_, err := svc1.RefreshAccountToken(context.Background(), baseline)
	require.ErrorContains(t, err, "outcome is unknown")
	require.Equal(t, 1, firstClient.callCount())

	secondClient := &blockingSIWCRefreshClient{token: firstClient.token}
	svc2 := newDurableSIWCService(t, secondClient, repo, secrets, identity.Verifier)
	_, err = svc2.RefreshAccountToken(context.Background(), cloneSIWCJournalAccount(baseline))
	require.ErrorContains(t, err, "outcome is unknown")
	require.Equal(t, 0, secondClient.callCount(), "restart must not replay the old rotating refresh token")
	require.Equal(t, "old-refresh-token", repo.snapshot().GetCredential("refresh_token"))
}

func TestSIWCRefreshJournalEncryptsReceiptBeforeIdentityValidation(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
		AccessToken: "new-access", RefreshToken: "new-refresh", IDToken: identity.IDToken(""), ExpiresIn: 3600, Scope: sharedopenai.SIWCScope,
	}}
	svc := newDurableSIWCService(t, client, repo, secrets, rejectingSIWCIdentityVerifier{err: errors.New("subject mismatch")})
	_, err := svc.RefreshAccountToken(context.Background(), baseline)
	require.ErrorContains(t, err, "identity")
	require.Equal(t, 1, secrets.encCalls)
	current := repo.snapshot()
	require.Equal(t, "old-refresh-token", current.GetCredential("refresh_token"))
	require.NotNil(t, current.Credentials[siwcRefreshJournalKey])
	journal, parseErr := readSIWCRefreshJournal(current)
	require.NoError(t, parseErr)
	require.NotEmpty(t, journal.Receipt)
}

func TestSIWCRefreshJournalJWKSUnavailableThenLocalRecovery(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{
		AccessToken: "new-access", RefreshToken: "new-refresh", IDToken: identity.IDToken(""), ExpiresIn: 3600, Scope: sharedopenai.SIWCScope,
	}}
	svc1 := newDurableSIWCService(t, client, repo, secrets, rejectingSIWCIdentityVerifier{err: errors.New("jwks unavailable")})
	_, err := svc1.RefreshAccountToken(context.Background(), baseline)
	require.ErrorContains(t, err, "identity")
	require.Equal(t, 1, client.callCount())

	svc2 := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	info, err := svc2.RefreshAccountToken(context.Background(), cloneSIWCJournalAccount(baseline))
	require.NoError(t, err)
	require.Equal(t, "new-refresh", info.RefreshToken)
	require.Equal(t, 1, client.callCount(), "receipt recovery is local and must not POST again")
	require.NotContains(t, repo.snapshot().Credentials, siwcRefreshJournalKey)
}

func TestSIWCRefreshJournalPublicationFailureRetainsReceipt(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	repo.failFromCAS = 3
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{token: &sharedopenai.TokenResponse{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope}}
	svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	_, err := svc.RefreshAccountToken(context.Background(), baseline)
	require.ErrorContains(t, err, "OPENAI_SIWC_REFRESH_PERSIST_PENDING")
	require.Equal(t, 1, client.callCount())
	journal, parseErr := readSIWCRefreshJournal(repo.snapshot())
	require.NoError(t, parseErr)
	require.NotEmpty(t, journal.Receipt, "publication failure must retain the encrypted receipt")
	require.Equal(t, "old-refresh-token", repo.snapshot().GetCredential("refresh_token"))
}

func TestSIWCRefreshJournalCallerCancellationStillPublishesReceivedRotation(t *testing.T) {
	identity := siwcfixture.New(t)
	baseline := newDurableSIWCAccount(identity)
	repo := newSIWCJournalRepo(baseline)
	secrets := &siwcJournalEncryptor{}
	client := &blockingSIWCRefreshClient{
		entered: make(chan struct{}), release: make(chan struct{}), returnAfterCancel: true,
		token: &sharedopenai.TokenResponse{AccessToken: "new-access", RefreshToken: "new-refresh", ExpiresIn: 3600, Scope: sharedopenai.SIWCScope},
	}
	svc := newDurableSIWCService(t, client, repo, secrets, identity.Verifier)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() { _, err := svc.RefreshAccountToken(ctx, baseline); result <- err }()
	select {
	case <-client.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh POST did not start")
	}
	cancel()
	require.NoError(t, <-result)
	require.Equal(t, "new-refresh", repo.snapshot().GetCredential("refresh_token"))
}
