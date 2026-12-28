package admin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/gateway"
	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	openaiupstream "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/openai"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

// AuthorizationGuardAccounts keeps administrative policy and existing OAuth
// transports outside the independent job state machine.
type AuthorizationGuardAccounts struct {
	admin      *adminServiceImpl
	accounts   ports.AccountRepository
	users      ports.UserRepository
	groups     ports.GroupRepository
	proxies    ports.ProxyRepository
	quota      *openaiupstream.OpenAIQuotaService
	tokenCache ports.OpenAITokenCache
	cache      ports.SchedulerCache
	gateway    *gateway.OpenAIGatewayService
}

func NewAuthorizationGuardAccounts(
	admin AdminService, accounts ports.AccountRepository, users ports.UserRepository,
	groups ports.GroupRepository, proxies ports.ProxyRepository,
	quota *openaiupstream.OpenAIQuotaService, tokenCache ports.OpenAITokenCache,
	cache ports.SchedulerCache, gatewayService *gateway.OpenAIGatewayService,
) (*AuthorizationGuardAccounts, error) {
	owner, ok := admin.(*adminServiceImpl)
	if !ok || owner == nil {
		return nil, errors.New("authorization guard requires account creation policy")
	}
	return &AuthorizationGuardAccounts{
		admin: owner, accounts: accounts, users: users, groups: groups, proxies: proxies,
		quota: quota, tokenCache: tokenCache, cache: cache, gateway: gatewayService,
	}, nil
}

func (a *AuthorizationGuardAccounts) Get(ctx context.Context, id int64) (*domain.Account, error) {
	account, err := a.accounts.GetByID(ctx, id)
	if errors.Is(err, domain.ErrAccountNotFound) {
		return nil, authguard.ErrNotFound
	}
	return account, err
}

func (a *AuthorizationGuardAccounts) AuthorizeActor(ctx context.Context, id int64) error {
	user, err := a.users.GetByID(ctx, id)
	if err != nil || user == nil || !user.IsActive() || user.DeletedAt != nil {
		return fmt.Errorf("actor_permission_changed")
	}
	if !user.IsAdmin() {
		return fmt.Errorf("actor_permission_changed")
	}
	return nil
}

func (a *AuthorizationGuardAccounts) ValidateDraft(ctx context.Context, actorID int64, draft authguard.AccountDraft) error {
	if err := a.AuthorizeActor(ctx, actorID); err != nil {
		return err
	}
	if err := authguard.ValidateDraft(draft); err != nil {
		return err
	}
	for _, id := range draft.GroupIDs {
		group, err := a.groups.GetByID(ctx, id)
		if err != nil || group == nil || !group.IsActive() {
			return fmt.Errorf("invalid_account_groups")
		}
	}
	if draft.ProxyID != nil {
		proxy, err := a.proxies.GetByID(ctx, *draft.ProxyID)
		if err != nil || proxy == nil || !proxy.IsActive() || proxy.IsExpired(time.Now()) {
			return fmt.Errorf("invalid_account_options")
		}
	}
	return nil
}

func normalizeAuthorizationGuardPriority(priority int) int {
	if priority == 0 {
		return 1
	}
	return priority
}

func (a *AuthorizationGuardAccounts) PrepareCreate(ctx context.Context, actorID int64, draft authguard.AccountDraft, credentials map[string]any) (*domain.Account, []domain.AccountGroup, error) {
	if err := a.ValidateDraft(ctx, actorID, draft); err != nil {
		return nil, nil, err
	}
	draft.Priority = normalizeAuthorizationGuardPriority(draft.Priority)
	input := &CreateAccountInput{
		Name: draft.Name, Notes: draft.Notes, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: credentials, ProxyID: draft.ProxyID, Concurrency: draft.Concurrency,
		Priority: draft.Priority, RateMultiplier: draft.RateMultiplier, GroupIDs: draft.GroupIDs,
		ExpiresAt: draft.ExpiresAt, AutoPauseOnExpired: draft.AutoPauseOnExpired,
		SkipMixedChannelCheck: draft.SkipMixedCheck,
	}
	account, groupIDs, err := a.admin.prepareAccountForCreate(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	if account.ProxyID != nil {
		account.Proxy, err = a.proxies.GetByID(ctx, *account.ProxyID)
		if err != nil || account.Proxy == nil {
			return nil, nil, fmt.Errorf("business proxy unavailable")
		}
	}
	groups := make([]domain.AccountGroup, len(groupIDs))
	for index, id := range groupIDs {
		groups[index] = domain.AccountGroup{GroupID: id, Priority: index + 1}
	}
	return account, groups, nil
}

func (a *AuthorizationGuardAccounts) Inspect(ctx context.Context, account *domain.Account) (*domain.Account, string, time.Duration, error) {
	// 因共享额度停调时未执行远程验证，不能把跳过巡检记为已恢复。
	if account.SIWCUsagePaused() {
		return account, domain.AccountPauseSourceSIWCUsageLimit, 0, nil
	}
	if account.AutoPauseOnExpired && account.ExpiresAt != nil && !account.ExpiresAt.After(time.Now()) {
		return account, "account_expired", 0, nil
	}
	if account.Status != domain.StatusActive && account.Status != domain.StatusError ||
		!account.Schedulable && account.Status != domain.StatusError {
		return account, "manual_pause_preserved", 0, nil
	}
	if a.quota == nil {
		return account, "", 0, fmt.Errorf("verification_unavailable")
	}
	observed, reason, err := a.quota.InspectGuardAuthorization(ctx, account)
	return observed, reason, gatewayprotocol.OpenAIAuthRetryAfter(err), err
}

func (a *AuthorizationGuardAccounts) AfterCommit(ctx context.Context, account *domain.Account) error {
	if a.tokenCache == nil || a.cache == nil {
		return fmt.Errorf("cache_sync_pending")
	}
	// The generic composite invalidator is best-effort and logs DEL failures.
	// Guard completion requires a durable sync retry on any cache failure.
	if err := a.tokenCache.DeleteAccessToken(ctx, domain.OpenAITokenCacheKey(account)); err != nil {
		return fmt.Errorf("cache_sync_pending")
	}
	if err := a.cache.SetAccount(ctx, account); err != nil {
		return fmt.Errorf("cache_sync_pending")
	}
	if a.gateway != nil && account.Status == domain.StatusActive {
		a.gateway.ClearRecoveredAuthorizationBlock(account)
	}
	a.admin.invalidatePlazaCache()
	a.admin.invalidateVideoOptIn()
	a.admin.ScheduleAccountGrantChecks(ctx, account)
	a.admin.scheduleAccountPrivacy(account)
	return nil
}
