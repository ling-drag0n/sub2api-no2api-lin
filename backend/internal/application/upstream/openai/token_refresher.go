package openai

import (
	"context"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

// OpenAITokenRefresher 处理 OpenAI OAuth token刷新
type OpenAITokenRefresher struct {
	openaiOAuthService *OpenAIOAuthService
	accountRepo        ports.AccountRepository
}

// NewOpenAITokenRefresher 创建 OpenAI token刷新器
func NewOpenAITokenRefresher(openaiOAuthService *OpenAIOAuthService, accountRepo ports.AccountRepository) *OpenAITokenRefresher {
	return &OpenAITokenRefresher{
		openaiOAuthService: openaiOAuthService,
		accountRepo:        accountRepo,
	}
}

// CacheKey 返回用于分布式锁的缓存键
func (r *OpenAITokenRefresher) CacheKey(account *domain.Account) string {
	return domain.OpenAITokenCacheKey(account)
}

// CanRefresh 检查是否能处理此账号
func (r *OpenAITokenRefresher) CanRefresh(account *domain.Account) bool {
	if account.IsCredentialShadow() {
		return false
	}
	return account.Platform == domain.PlatformOpenAI && account.Type == domain.AccountTypeOAuth
}

// NeedsRefresh 检查token是否需要刷新
// expires_at 缺失且处于限流状态时需要刷新，防止限流期间 token 静默过期
func (r *OpenAITokenRefresher) NeedsRefresh(account *domain.Account, refreshWindow time.Duration) bool {
	if account.IsOpenAIPersonalAccessToken() {
		return false
	}
	if strings.TrimSpace(account.GetOpenAIRefreshToken()) == "" {
		return false
	}
	if account.IsOpenAISIWC() {
		if earliest := siwcRefreshNotBefore(account); earliest != nil && time.Now().Before(*earliest) {
			return false
		}
	}
	expiresAt := gatewayprotocol.OpenAIOAuthAccessTokenExpiresAt(account, account.GetOpenAIAccessToken())
	if expiresAt == nil {
		return account.IsRateLimited()
	}

	return time.Until(*expiresAt) <= refreshWindow
}

// An opaque optional schedule must not permanently freeze an expired grant.
// Retain its raw value, but fall back to the known access-token expiry when
// its encoding cannot be interpreted locally.
func siwcRefreshNotBefore(account *domain.Account) *time.Time {
	if account.GetCredential("earliest_refresh_at") == "" {
		return nil
	}
	if earliest := account.GetCredentialAsTime("earliest_refresh_at"); earliest != nil {
		return earliest
	}
	return gatewayprotocol.OpenAIOAuthAccessTokenExpiresAt(account, account.GetOpenAIAccessToken())
}

// Refresh 执行token刷新
// 保留原有credentials中的所有字段，只更新token相关字段
func (r *OpenAITokenRefresher) Refresh(ctx context.Context, account *domain.Account) (map[string]any, error) {
	tokenInfo, err := r.openaiOAuthService.RefreshAccountToken(ctx, account)
	if err != nil {
		return nil, err
	}

	// 使用服务提供的方法构建新凭证，并保留原有字段
	newCredentials := r.openaiOAuthService.BuildAccountCredentials(tokenInfo)
	newCredentials = domain.MergeCredentials(account.Credentials, newCredentials)
	newCredentials = NormalizeOpenAIPersonalAccessTokenCredentials(account, tokenInfo, newCredentials)

	return newCredentials, nil
}

func (r *OpenAITokenRefresher) RefreshDurably(ctx context.Context, account *domain.Account) (*domain.OAuthRefreshResult, error) {
	info, err := r.openaiOAuthService.RefreshAccountToken(ctx, account)
	if err != nil {
		return &domain.OAuthRefreshResult{Account: account}, err
	}
	if info.SIWCDurableAccount == nil {
		return nil, infraerrors.New(503, "OPENAI_SIWC_STORAGE_UNAVAILABLE", "SIWC refresh did not produce a durable account")
	}
	return &domain.OAuthRefreshResult{Refreshed: true, Account: info.SIWCDurableAccount, NewCredentials: info.SIWCDurableAccount.Credentials}, nil
}
