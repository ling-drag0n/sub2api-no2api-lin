//go:build integration

package repository

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type authGuardIntegrationFixture struct {
	ctx      context.Context
	client   *dbent.Client
	store    *authorizationGuardStore
	accounts *accountRepository
	user     *service.User
	prefix   string
	account  *service.Account
}

func newAuthGuardIntegrationFixture(t *testing.T, withAccount bool) *authGuardIntegrationFixture {
	t.Helper()
	ctx := context.Background()
	client := testEntClient(t)
	prefix := fmt.Sprintf("authguard-it-%d-", time.Now().UnixNano())
	user := mustCreateUser(t, client, &service.User{
		Email:        prefix + "owner@example.com",
		PasswordHash: "integration-fixture",
		Role:         service.RoleAdmin,
		Status:       service.StatusActive,
	})
	accounts := newAccountRepositoryWithSQL(client, integrationDB, nil)
	fixture := &authGuardIntegrationFixture{
		ctx: ctx, client: client, accounts: accounts, user: user, prefix: prefix,
		store: newAuthorizationGuardStoreWithSQL(client, integrationDB, accounts),
	}
	if withAccount {
		fixture.account = mustCreateAccount(t, client, &service.Account{
			Name:        prefix + "account",
			Platform:    domain.PlatformOpenAI,
			Type:        domain.AccountTypeOAuth,
			Status:      domain.StatusActive,
			Schedulable: true,
			EgressMode:  platformegress.ModeDirect,
			Credentials: map[string]any{
				"access_token":       "old-access",
				"refresh_token":      "old-refresh",
				"chatgpt_account_id": "workspace-1",
			},
			Extra: map[string]any{"fixture": "original"},
		})
	}
	t.Cleanup(func() {
		cleanupCtx := context.Background()
		_, _ = integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM external_authorization_registrations WHERE creator_id = $1
		`, fixture.user.ID)
		_, _ = integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM scheduler_outbox
			 WHERE account_id IN (
				SELECT id FROM accounts WHERE name LIKE $1
			 )
		`, fixture.prefix+"%")
		_, _ = integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM account_groups
			 WHERE account_id IN (
				SELECT id FROM accounts WHERE name LIKE $1
			 )
		`, fixture.prefix+"%")
		_, _ = integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM accounts WHERE name LIKE $1
		`, fixture.prefix+"%")
		// Proxy selection tests share this database; remove only this fixture's
		// proxies after their referencing accounts have been deleted.
		_, err := integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM proxies WHERE name LIKE $1
		`, fixture.prefix+"%")
		require.NoError(t, err)
		_, _ = integrationDB.ExecContext(cleanupCtx, `
			DELETE FROM users WHERE id = $1
		`, fixture.user.ID)
	})
	return fixture
}

func TestAuthorizationGuardIntegration_FixtureCleansProxies(t *testing.T) {
	var proxyID int64
	t.Run("bound proxy", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		proxy := mustCreateProxy(t, f.client, &service.Proxy{Name: f.prefix + "proxy"})
		proxyID = proxy.ID
		require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).SetProxyID(proxyID).Exec(f.ctx))
	})
	var remaining int
	require.NoError(t, integrationDB.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM proxies WHERE id=$1`, proxyID).Scan(&remaining))
	require.Zero(t, remaining, "authorization guard fixtures must not affect later proxy selection tests")
}

func (f *authGuardIntegrationFixture) createRegistration(
	t *testing.T,
	accountID *int64,
	item, kind, status, stage string,
) (authguard.Registration, authguard.Job) {
	t.Helper()
	now := time.Now().UTC()
	registration := authguard.Registration{
		ID:              uuid.NewString(),
		AccountID:       accountID,
		ClientAccountID: accountID,
		Email:           f.prefix + "owner@example.com",
		Name:            f.prefix + item,
		Enabled:         true,
		AutoRecover:     true,
		Revision:        1,
		CreatorID:       f.user.ID,
		ClientItemID:    item,
		LoginCiphertext: "encrypted-login-fixture",
		Draft:           authguard.AccountDraft{Name: f.prefix + item},
	}
	job := authguard.Job{
		ID:             uuid.NewString(),
		RegistrationID: registration.ID,
		AccountID:      accountID,
		Kind:           kind,
		Trigger:        kind,
		Status:         status,
		Stage:          stage,
		ConfigVersion:  1,
		SecretVersion:  1,
		Attempt:        1,
		NextRunAt:      now.Add(-time.Second),
		Deadline:       now.Add(20 * time.Minute),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	savedRegistration, savedJob, err := f.store.CreateRegistration(f.ctx, registration, job)
	require.NoError(t, err)
	return savedRegistration, savedJob
}

func (f *authGuardIntegrationFixture) claimAuthorize(t *testing.T, registrationID string) authguard.Job {
	t.Helper()
	claimed, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, registrationID, claimed.RegistrationID)
	claimed.Status = "running"
	claimed.Stage = "authorize"
	claimed.NextRunAt = time.Now().UTC().Add(-time.Second)
	require.NoError(t, f.store.SaveJob(f.ctx, claimed, "authorize"))
	claimed, _, err = f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, "authorize", claimed.Stage)
	return claimed
}

func (f *authGuardIntegrationFixture) newCandidate(account *service.Account, access string) *domain.Account {
	candidate := &domain.Account{
		ID:            account.ID,
		Name:          account.Name,
		Platform:      domain.PlatformOpenAI,
		Type:          domain.AccountTypeOAuth,
		Status:        domain.StatusActive,
		Schedulable:   true,
		EgressMode:    account.EgressMode,
		EgressBinding: account.EgressBinding,
		ProxyID:       account.ProxyID,
		Proxy:         account.Proxy,
		Credentials: map[string]any{
			"access_token":       access,
			"refresh_token":      "new-refresh",
			"chatgpt_account_id": "workspace-1",
		},
		Extra: map[string]any{"candidate": "only"},
	}
	return candidate
}

func authGuardIntegrationAccountState(t *testing.T, ctx context.Context, client *dbent.Client, id int64) (string, bool, map[string]any, *string) {
	t.Helper()
	row, err := client.Account.Query().Where(dbaccount.IDEQ(id)).Only(ctx)
	require.NoError(t, err)
	return row.Status, row.Schedulable, row.Credentials, row.Notes
}

func TestAuthorizationGuardIntegration_ClaimSaveJobAndConcurrentClaim(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	registration, _ := f.createRegistration(t, nil, "claim", "import", "queued", "authorize")

	first, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
	require.NoError(t, err)
	first.Status = "running"
	first.Stage = "authorize"
	first.NextRunAt = time.Now().UTC().Add(-time.Second)
	require.NoError(t, f.store.SaveJob(f.ctx, first, "authorize"))

	second, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "authorize", second.Stage)

	registration2, _ := f.createRegistration(t, nil, "claim-concurrent", "import", "queued", "authorize")
	stores := []*authorizationGuardStore{
		f.store,
		newAuthorizationGuardStoreWithSQL(f.client, integrationDB, f.accounts),
	}
	start := make(chan struct{})
	results := make(chan error, len(stores))
	for _, store := range stores {
		store := store
		go func() {
			<-start
			_, _, claimErr := store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
			results <- claimErr
		}()
	}
	close(start)
	var successes int
	for range stores {
		if err := <-results; err == nil {
			successes++
		}
	}
	require.Equal(t, 1, successes, "SKIP LOCKED must allow one concurrent claimant")
	require.NotEqual(t, registration.ID, registration2.ID)
}

func TestAuthorizationGuardIntegration_AuthorizeLeaseCoversExternalRequestDeadline(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	_, job := f.createRegistration(t, nil, "authorize-lease", "import", "queued", "authorize")

	claimed, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
	require.NoError(t, err)
	require.Equal(t, job.ID, claimed.ID)
	require.NotNil(t, claimed.LeaseUntil)
	require.True(t, claimed.LeaseUntil.After(claimed.Deadline.Add(29*time.Second)),
		"authorize lease must outlive the bounded external request")
}

func TestAuthorizationGuardIntegration_InheritedRouteRecovery(t *testing.T) {
	for _, withBinding := range []bool{false, true} {
		name := "without IPv6 binding"
		if withBinding {
			name = "with active IPv6 binding"
		}
		t.Run(name, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			require.NoError(t, f.client.Account.UpdateOneID(accountID).SetEgressMode("inherit").Exec(f.ctx))
			if withBinding {
				subnet := fmt.Sprintf("2001:db8:%x:", accountID)
				pool, err := f.client.IPv6EgressPool.Create().
					SetName(f.prefix + "pool").SetCidr(subnet + ":/64").Save(f.ctx)
				require.NoError(t, err)
				t.Cleanup(func() {
					_, _ = integrationDB.ExecContext(f.ctx, `DELETE FROM account_egress_bindings WHERE account_id=$1`, accountID)
					_, _ = integrationDB.ExecContext(f.ctx, `DELETE FROM ipv6_egress_pools WHERE id=$1`, pool.ID)
				})
				_, err = f.client.AccountEgressBinding.Create().
					SetAccountID(accountID).SetPoolID(pool.ID).
					SetSourceIpv6(subnet + ":17").Save(f.ctx)
				require.NoError(t, err)
			}
			expected, err := f.accounts.GetByID(f.ctx, accountID)
			require.NoError(t, err)
			registration, _ := f.createRegistration(t, &accountID, "inherit", "import", "done", "done")
			now := time.Now().UTC()
			handled, err := f.store.CaptureFailure(f.ctx, expected, "refresh_failed", authguard.Job{
				ID: uuid.NewString(), RegistrationID: registration.ID, AccountID: &accountID,
				Kind: "automatic", Trigger: "refresh_failed", Status: "queued", Stage: "authorize",
				ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
				NextRunAt: now, Deadline: now.Add(20 * time.Minute),
			})
			require.NoError(t, err)
			require.True(t, handled)
			status, schedulable, _, _ := authGuardIntegrationAccountState(t, f.ctx, f.client, accountID)
			require.Equal(t, domain.StatusError, status)
			require.False(t, schedulable)

			job := f.claimAuthorize(t, registration.ID)
			result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
				Expected: expected, Account: f.newCandidate(expected, "inherited-recovery"),
			})
			require.NoError(t, err)
			require.True(t, result.Resumed)
			restored, err := f.accounts.GetByID(f.ctx, accountID)
			require.NoError(t, err)
			require.Equal(t, "inherited-recovery", restored.GetOpenAIAccessToken())
			require.True(t, restored.Schedulable)
		})
	}
}

func TestAuthorizationGuardIntegration_ConcurrentClaimUsesDistinctRegistrations(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	f.createRegistration(t, nil, "first", "import", "queued", "authorize")
	f.createRegistration(t, nil, "second", "import", "queued", "authorize")
	start := make(chan struct{})
	results := make(chan authguard.Job, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			job, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
			results <- job
			errs <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	require.NotEqual(t, first.ID, second.ID)
}

func TestAuthorizationGuardIntegration_ListIncludesLatestJobs(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	first, _ := f.createRegistration(t, nil, "list-first", "import", "succeeded", "done")
	second, secondJob := f.createRegistration(t, nil, "list-second", "import", "queued", "authorize")
	now := time.Now().UTC()
	latest, err := f.store.Queue(f.ctx, authguard.Job{
		ID: uuid.NewString(), RegistrationID: first.ID, Kind: "manual", Trigger: "manual",
		Status: "queued", Stage: "authorize", ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
		NextRunAt: now, Deadline: now.Add(20 * time.Minute),
	})
	require.NoError(t, err)
	page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 1, PageSize: 20, Search: f.prefix,
	})
	require.NoError(t, err)
	require.Equal(t, int64(2), page.Total)
	require.Len(t, page.Items, 2)
	expected := map[string]string{first.ID: latest.ID, second.ID: secondJob.ID}
	for _, item := range page.Items {
		require.NotNil(t, item.LastJob)
		require.Equal(t, expected[item.ID], item.LastJob.ID)
	}
}

func TestAuthorizationGuardIntegration_ListFiltersAccountIDsAndKeepsPendingJob(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	newAccount := func(name string) *service.Account {
		return mustCreateAccount(t, f.client, &service.Account{
			Name:        f.prefix + name,
			Platform:    domain.PlatformOpenAI,
			Type:        domain.AccountTypeOAuth,
			Status:      domain.StatusActive,
			Schedulable: true,
			EgressMode:  platformegress.ModeDirect,
			Credentials: map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh"},
			Extra:       map[string]any{"fixture": true},
		})
	}
	firstAccount := newAccount("bound-1")
	secondAccount := newAccount("bound-2")
	firstID, secondID := firstAccount.ID, secondAccount.ID
	first, _ := f.createRegistration(t, &firstID, "list-bound-1", "import", "succeeded", "done")
	second, _ := f.createRegistration(t, &secondID, "list-bound-2", "import", "succeeded", "done")
	third, _ := f.createRegistration(t, nil, "list-unbound", "import", "succeeded", "done")

	pending, err := f.store.Queue(f.ctx, authguard.Job{
		ID: uuid.NewString(), RegistrationID: first.ID, AccountID: &firstID,
		Kind: "manual", Trigger: "manual", Status: "action_required", Stage: "done",
		Reason: "additional_verification", ChallengeCiphertext: "fixture-pending-handle",
		ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
		NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
	})
	require.NoError(t, err)

	for _, test := range []struct {
		name string
		ids  []int64
		want int64
		id   *int64
	}{
		{name: "first account", ids: []int64{firstID}, want: 1, id: &firstID},
		{name: "second account", ids: []int64{secondID}, want: 1, id: &secondID},
		{name: "unknown account", ids: []int64{1 << 62}, want: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{
				Page: 1, PageSize: 20, AccountIDs: test.ids,
			})
			require.NoError(t, err)
			require.Equal(t, test.want, page.Total)
			require.Len(t, page.Items, int(test.want))
			if test.id != nil {
				require.NotNil(t, page.Items[0].AccountID)
				require.Equal(t, *test.id, *page.Items[0].AccountID)
			}
		})
	}

	page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 1, PageSize: 20, Search: f.prefix,
	})
	require.NoError(t, err)
	require.Equal(t, int64(3), page.Total)
	require.Len(t, page.Items, 3)
	byID := make(map[string]authguard.Registration, len(page.Items))
	for _, item := range page.Items {
		byID[item.ID] = item
	}
	require.Contains(t, byID, first.ID)
	require.Contains(t, byID, second.ID)
	require.Contains(t, byID, third.ID)
	require.NotNil(t, byID[first.ID].LastJob)
	require.Equal(t, pending.ID, byID[first.ID].LastJob.ID, "pending challenge must outrank historical jobs")

	page, err = f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 1, PageSize: 20, Search: f.prefix, Binding: "bound", Recovery: "on", JobStatus: "action_required",
	})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, pending.ID, page.Items[0].LastJob.ID)
}

func TestAuthorizationGuardIntegration_ListFiltersSortsAndClampsPages(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	newAccount := func(name string) *service.Account {
		return mustCreateAccount(t, f.client, &service.Account{
			Name:        f.prefix + name,
			Platform:    domain.PlatformOpenAI,
			Type:        domain.AccountTypeOAuth,
			Status:      domain.StatusActive,
			Schedulable: true,
			EgressMode:  platformegress.ModeDirect,
			Credentials: map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh"},
			Extra:       map[string]any{"fixture": true},
		})
	}
	firstAccount, secondAccount := newAccount("sort-first"), newAccount("sort-second")
	firstID, secondID := firstAccount.ID, secondAccount.ID
	first, _ := f.createRegistration(t, &firstID, "sort-first", "import", "succeeded", "done")
	second, _ := f.createRegistration(t, &secondID, "sort-second", "import", "succeeded", "done")
	third, _ := f.createRegistration(t, nil, "sort-third", "import", "succeeded", "done")
	update := func(reg authguard.Registration, email, name string, enabled, autoRecover bool) authguard.Registration {
		reg.Email, reg.Name, reg.Enabled, reg.AutoRecover = email, name, enabled, autoRecover
		updated, err := f.store.UpdateRegistration(f.ctx, reg, reg.Revision)
		require.NoError(t, err)
		return updated
	}
	first = update(first, f.prefix+"a@example.com", f.prefix+"alpha", true, true)
	second = update(second, f.prefix+"b@example.com", f.prefix+"beta", true, false)
	third = update(third, f.prefix+"c@example.com", f.prefix+"gamma", false, true)
	now := time.Now().UTC()
	_, err := f.store.Queue(f.ctx, authguard.Job{
		ID: uuid.NewString(), RegistrationID: first.ID, AccountID: &firstID,
		Kind: "manual", Trigger: "manual", Status: "queued", Stage: "authorize",
		ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
		NextRunAt: now, Deadline: now.Add(20 * time.Minute),
	})
	require.NoError(t, err)

	for _, tc := range []struct {
		name, search, recovery, binding, jobStatus string
		ids                                        []int64
		want                                       int64
	}{
		{name: "account id search", search: "#" + strconv.FormatInt(firstID, 10), want: 1},
		{name: "email search", search: second.Email, want: 1},
		{name: "bound", binding: "bound", want: 2},
		{name: "unbound", binding: "unbound", want: 1},
		{name: "recovery on", recovery: "on", want: 1},
		{name: "recovery off", recovery: "off", want: 1},
		{name: "disabled", recovery: "disabled", want: 1},
		{name: "queued job", jobStatus: "queued", want: 1},
		{name: "combined", recovery: "off", binding: "bound", jobStatus: "succeeded", want: 1},
		{name: "no match", recovery: "on", binding: "unbound", want: 0},
		{name: "account ids", ids: []int64{secondID}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{
				Page: 1, PageSize: 20, Search: cmp.Or(tc.search, f.prefix), Recovery: tc.recovery,
				Binding: tc.binding, JobStatus: tc.jobStatus, AccountIDs: tc.ids,
			})
			require.NoError(t, err)
			require.Equal(t, tc.want, page.Total)
			require.Len(t, page.Items, int(tc.want))
		})
	}

	page, err := f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 1, PageSize: 20, Search: f.prefix, SortBy: "email", SortOrder: "asc",
	})
	require.NoError(t, err)
	require.Len(t, page.Items, 3)
	require.Equal(t, []string{first.Email, second.Email, third.Email},
		[]string{page.Items[0].Email, page.Items[1].Email, page.Items[2].Email})
	require.NotNil(t, page.Items[0].LastJob)
	require.Equal(t, "queued", page.Items[0].LastJob.Status)

	page, err = f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 1, PageSize: 1, Search: f.prefix, SortBy: "job_status", SortOrder: "asc",
	})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, first.ID, page.Items[0].ID)
	require.Equal(t, "queued", page.Items[0].LastJob.Status)

	page, err = f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 1, PageSize: 1, Search: f.prefix, SortBy: "account_id", SortOrder: "desc",
	})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, second.ID, page.Items[0].ID)

	page, err = f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 2, PageSize: 1, Search: f.prefix, SortBy: "email", SortOrder: "asc",
	})
	require.NoError(t, err)
	require.Equal(t, 2, page.Page)
	require.Len(t, page.Items, 1)
	require.Equal(t, second.Email, page.Items[0].Email)

	page, err = f.store.ListRegistrations(f.ctx, authguard.ListFilter{
		Page: 99, PageSize: 1, Search: f.prefix, SortBy: "email", SortOrder: "asc",
	})
	require.NoError(t, err)
	require.Equal(t, 3, page.Page, "out-of-range pages clamp to the final page")
	require.Equal(t, third.Email, page.Items[0].Email)
}

func TestAuthorizationGuardIntegration_CompleteImportAndExistingState(t *testing.T) {
	t.Run("import creates account groups and scheduler outbox atomically", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, false)
		group := mustCreateGroup(t, f.client, &service.Group{
			Name:     f.prefix + "group",
			Platform: domain.PlatformOpenAI,
		})
		registration, _ := f.createRegistration(t, nil, "import", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)
		candidate := &domain.Account{
			Name:        f.prefix + "imported",
			Platform:    domain.PlatformOpenAI,
			Type:        domain.AccountTypeOAuth,
			Status:      domain.StatusActive,
			Schedulable: true,
			EgressMode:  platformegress.ModeDirect,
			Credentials: map[string]any{"access_token": "import-access", "refresh_token": "import-refresh"},
			Extra:       map[string]any{"imported": true},
		}
		result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Account: candidate,
			Groups:  []domain.AccountGroup{{GroupID: group.ID, Priority: 1}},
		})
		require.NoError(t, err)
		require.Positive(t, result.AccountID)
		var groupCount, outboxCount int
		require.NoError(t, integrationDB.QueryRowContext(f.ctx,
			`SELECT COUNT(*) FROM account_groups WHERE account_id=$1 AND group_id=$2`,
			result.AccountID, group.ID).Scan(&groupCount))
		require.NoError(t, integrationDB.QueryRowContext(f.ctx,
			`SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1 AND event_type=$2`,
			result.AccountID, domain.SchedulerOutboxEventAccountChanged).Scan(&outboxCount))
		require.Equal(t, 1, groupCount)
		require.Equal(t, 1, outboxCount)
		saved, err := f.store.GetJob(f.ctx, job.ID)
		require.NoError(t, err)
		require.Equal(t, "sync", saved.Stage)
	})

	t.Run("guard-owned pause resumes while manual pause remains", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		account := f.account
		accountID := account.ID
		registration, _ := f.createRegistration(t, &accountID, "resume", "import", "done", "done")
		failureJob := authguard.Job{
			ID: uuid.NewString(), RegistrationID: registration.ID, AccountID: &accountID,
			Kind: "automatic", Trigger: "refresh_failed", Status: "queued", Stage: "authorize",
			ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
			NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
		}
		handled, err := f.store.CaptureFailure(f.ctx, account, failureJob.Trigger, failureJob)
		require.NoError(t, err)
		require.True(t, handled)
		job := f.claimAuthorize(t, registration.ID)
		_, err = integrationDB.ExecContext(f.ctx, `
			UPDATE accounts
			   SET extra='{"admin":"keep","runtime":"new"}'::jsonb, notes='keep-note'
			 WHERE id=$1
		`, accountID)
		require.NoError(t, err)
		loadedBefore, err := f.client.Account.Get(f.ctx, accountID)
		require.NoError(t, err)
		require.NoError(t, f.client.Account.UpdateOneID(accountID).
			SetStatus(loadedBefore.Status).SetSchedulable(loadedBefore.Schedulable).Exec(f.ctx))
		candidate := f.newCandidate(account, "reauthorized-access")
		result, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{Expected: account, Account: candidate})
		require.NoError(t, err)
		require.True(t, result.Resumed)
		status, schedulable, _, _ := authGuardIntegrationAccountState(t, f.ctx, f.client, accountID)
		require.Equal(t, domain.StatusActive, status)
		require.True(t, schedulable)
		loadedAfter, err := f.client.Account.Get(f.ctx, accountID)
		require.NoError(t, err)
		require.Equal(t, "keep", loadedAfter.Extra["admin"])
		require.Equal(t, "new", loadedAfter.Extra["runtime"])
		require.Equal(t, false, loadedAfter.Extra["openai_long_context_billing_enabled"])
		require.NotNil(t, loadedAfter.Notes)
		require.Equal(t, "keep-note", *loadedAfter.Notes)
		var outboxCount int
		require.NoError(t, integrationDB.QueryRowContext(f.ctx,
			`SELECT COUNT(*) FROM scheduler_outbox WHERE account_id=$1 AND event_type=$2`,
			accountID, domain.SchedulerOutboxEventAccountChanged).Scan(&outboxCount))
		require.GreaterOrEqual(t, outboxCount, 1, "existing-account resume must publish a real scheduler event")
		require.NoError(t, f.client.Account.UpdateOneID(accountID).SetSchedulable(false).Exec(f.ctx))
		_, err = integrationDB.ExecContext(f.ctx, `
			UPDATE external_authorization_jobs
			   SET status='succeeded', stage='done', lease_token='', lease_until=NULL
			 WHERE registration_id=$1
		`, registration.ID)
		require.NoError(t, err)
		currentAccount, err := f.accounts.GetByID(f.ctx, accountID)
		require.NoError(t, err)
		manualRegistration := registration
		manualJob := authguard.Job{
			ID: uuid.NewString(), RegistrationID: manualRegistration.ID, AccountID: &accountID,
			Kind: "manual", Trigger: "manual", Status: "queued", Stage: "authorize",
			ConfigVersion: 1, SecretVersion: 2, Attempt: 1,
			NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
		}
		handled, err = f.store.CaptureFailure(f.ctx, currentAccount, "token_revoked", manualJob)
		require.NoError(t, err)
		require.True(t, handled)
		manualClaim := f.claimAuthorize(t, manualRegistration.ID)
		manualCandidate := f.newCandidate(currentAccount, "manual-recovery")
		manualResult, err := f.store.Complete(f.ctx, manualClaim, authguard.CommitPlan{
			Expected: currentAccount, Account: manualCandidate,
		})
		require.NoError(t, err)
		require.False(t, manualResult.Resumed)
		_, schedulable, _, _ = authGuardIntegrationAccountState(t, f.ctx, f.client, accountID)
		require.False(t, schedulable, "explicit manual pause must survive reauthorization")
	})
}

func TestAuthorizationGuardIntegration_CompleteCASAndSyncCancellation(t *testing.T) {
	cases := []struct {
		name string
		edit func(*testing.T, *authGuardIntegrationFixture, authguard.Job)
	}{
		{
			name: "credential changed",
			edit: func(t *testing.T, f *authGuardIntegrationFixture, _ authguard.Job) {
				require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).
					SetCredentials(map[string]any{"access_token": "changed"}).Exec(f.ctx))
			},
		},
		{
			name: "proxy changed",
			edit: func(t *testing.T, f *authGuardIntegrationFixture, _ authguard.Job) {
				proxy := mustCreateProxy(t, f.client, &service.Proxy{Name: f.prefix + "proxy"})
				require.NoError(t, f.client.Account.UpdateOneID(f.account.ID).
					SetProxyID(proxy.ID).Exec(f.ctx))
			},
		},
		{
			name: "registration secret revision changed",
			edit: func(t *testing.T, f *authGuardIntegrationFixture, job authguard.Job) {
				_, err := integrationDB.ExecContext(f.ctx,
					`UPDATE external_authorization_registrations SET revision=revision+1 WHERE id=$1`,
					job.RegistrationID)
				require.NoError(t, err)
			},
		},
		{
			name: "trust target changed",
			edit: func(t *testing.T, f *authGuardIntegrationFixture, _ authguard.Job) {
				_, err := integrationDB.ExecContext(f.ctx, `
					UPDATE settings
					   SET value=jsonb_set(value::jsonb, '{trust_version}', '99'::jsonb)::text
					 WHERE key=$1
				`, authguard.SettingKey)
				require.NoError(t, err)
				t.Cleanup(f.tRestoreTrustVersion)
			},
		},
		{
			name: "cancelled job",
			edit: func(t *testing.T, f *authGuardIntegrationFixture, job authguard.Job) {
				_, err := f.store.Cancel(f.ctx, job.ID)
				require.NoError(t, err)
			},
		},
		{
			name: "expired lease",
			edit: func(t *testing.T, f *authGuardIntegrationFixture, job authguard.Job) {
				_, err := integrationDB.ExecContext(f.ctx,
					`UPDATE external_authorization_jobs SET lease_until=NOW()-INTERVAL '1 minute' WHERE id=$1`,
					job.ID)
				require.NoError(t, err)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			registration, _ := f.createRegistration(t, &accountID, tc.name, "import", "queued", "authorize")
			job := f.claimAuthorize(t, registration.ID)
			tc.edit(t, f, job)
			_, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
				Expected: f.account, Account: f.newCandidate(f.account, "cas-candidate"),
			})
			require.Error(t, err)
			require.True(t,
				errors.Is(err, authguard.ErrSuperseded) ||
					errors.Is(err, authguard.ErrLeaseLost) ||
					errors.Is(err, authguard.ErrConflict),
				"unexpected CAS error: %v", err)
		})
	}

	t.Run("only sync may finish a deleted account after commit", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		accountID := f.account.ID
		reg, _ := f.createRegistration(t, &accountID, "sync-delete", "import", "queued", "authorize")
		job := f.claimAuthorize(t, reg.ID)
		_, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: f.account, Account: f.newCandidate(f.account, "sync-delete-access"),
		})
		require.NoError(t, err)
		job.Stage, job.Status, job.Reason = "done", "superseded", "unsupported_account"
		require.ErrorIs(t, f.store.SaveJob(f.ctx, job, "authorize"), authguard.ErrLeaseLost)
		_, err = integrationDB.ExecContext(f.ctx, "DELETE FROM accounts WHERE id=$1", accountID)
		require.NoError(t, err)
		// 账号在工作线程读取后被删除，保存旧快照也不能重新写入已清空的绑定。
		require.NoError(t, f.store.SaveJob(f.ctx, job, "sync"))
		saved, err := f.store.GetJob(f.ctx, job.ID)
		require.NoError(t, err)
		require.Nil(t, saved.AccountID)
		require.Equal(t, "done", saved.Stage)
		require.Equal(t, "superseded", saved.Status)
		require.Empty(t, saved.LeaseToken)
	})

	t.Run("sync checkpoint can be reclaimed and cannot be cancelled", func(t *testing.T) {
		f := newAuthGuardIntegrationFixture(t, true)
		accountID := f.account.ID
		registration, _ := f.createRegistration(t, &accountID, "sync", "import", "queued", "authorize")
		job := f.claimAuthorize(t, registration.ID)
		_, err := f.store.Complete(f.ctx, job, authguard.CommitPlan{
			Expected: f.account, Account: f.newCandidate(f.account, "sync-access"),
		})
		require.NoError(t, err)
		_, err = integrationDB.ExecContext(f.ctx, `
			UPDATE external_authorization_jobs
			   SET lease_until=NOW()-INTERVAL '1 minute', next_run_at=NOW()-INTERVAL '1 second'
			 WHERE id=$1
		`, job.ID)
		require.NoError(t, err)
		job.Stage = "sync"
		require.ErrorIs(t, f.store.SaveJob(f.ctx, job, "sync"), authguard.ErrLeaseLost)
		reclaimed, _, err := f.store.Claim(f.ctx, uuid.NewString(), time.Now().UTC())
		require.NoError(t, err)
		require.Equal(t, "sync", reclaimed.Stage)
		require.ErrorIs(t, f.store.SaveJob(f.ctx, job, "sync"), authguard.ErrLeaseLost)
		reclaimed.NextRunAt = time.Now().UTC().Add(time.Minute)
		require.NoError(t, f.store.SaveJob(f.ctx, reclaimed, "sync"))
		cancelled, err := f.store.Cancel(f.ctx, job.ID)
		require.NoError(t, err)
		require.Equal(t, "sync", cancelled.Stage)
		require.Equal(t, "running", cancelled.Status)
	})
}

func TestAuthorizationGuardIntegration_QueueConcurrentDoesNotAbortTransaction(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	registration, _ := f.createRegistration(t, nil, "queue", "import", "done", "done")
	stores := []*authorizationGuardStore{
		f.store,
		newAuthorizationGuardStoreWithSQL(f.client, integrationDB, f.accounts),
	}
	start := make(chan struct{})
	results := make(chan struct {
		job authguard.Job
		err error
	}, len(stores))
	for i, store := range stores {
		store := store
		go func() {
			<-start
			job, err := store.Queue(f.ctx, authguard.Job{
				ID: uuid.NewString(), RegistrationID: registration.ID, Kind: "manual", Trigger: "manual",
				Status: "queued", Stage: "authorize", ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
				NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
			})
			results <- struct {
				job authguard.Job
				err error
			}{job: job, err: err}
		}()
		_ = i
	}
	close(start)
	resultA, resultB := <-results, <-results
	require.NoError(t, resultA.err)
	require.NoError(t, resultB.err)
	require.Equal(t, resultA.job.ID, resultB.job.ID)
}

func TestAuthorizationGuardIntegration_CaptureFailureOwnsActiveManualAndImportJobs(t *testing.T) {
	for _, kind := range []string{"manual", "import"} {
		t.Run(kind, func(t *testing.T) {
			f := newAuthGuardIntegrationFixture(t, true)
			accountID := f.account.ID
			registration, _ := f.createRegistration(t, &accountID, kind, "import", "done", "done")
			activeJob, err := f.store.Queue(f.ctx, authguard.Job{
				ID: uuid.NewString(), RegistrationID: registration.ID, AccountID: &accountID,
				Kind: kind, Trigger: kind, Status: "queued", Stage: "authorize",
				ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
				NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
			})
			require.NoError(t, err)
			handled, err := f.store.CaptureFailure(f.ctx, f.account, "token_revoked", authguard.Job{
				ID: uuid.NewString(), RegistrationID: registration.ID, AccountID: &accountID,
				Kind: "automatic", Trigger: "token_revoked", Status: "queued", Stage: "authorize",
				ConfigVersion: 1, SecretVersion: 1, Attempt: 1,
				NextRunAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(20 * time.Minute),
			})
			require.NoError(t, err)
			require.True(t, handled)
			status, schedulable, _, _ := authGuardIntegrationAccountState(t, f.ctx, f.client, accountID)
			require.Equal(t, domain.StatusError, status)
			require.False(t, schedulable)
			var activeCount int
			require.NoError(t, integrationDB.QueryRowContext(f.ctx, `
				SELECT COUNT(*) FROM external_authorization_jobs
				 WHERE registration_id=$1 AND status IN ('queued','running','retry_wait')
			`, registration.ID).Scan(&activeCount))
			require.Equal(t, 1, activeCount)
			require.NotEmpty(t, activeJob.ID)
		})
	}
}

func (f *authGuardIntegrationFixture) tRestoreTrustVersion() {
	_, _ = integrationDB.ExecContext(f.ctx, `
		UPDATE settings
		   SET value=jsonb_set(value::jsonb, '{trust_version}', '1'::jsonb)::text
		 WHERE key=$1
	`, authguard.SettingKey)
}
