package domain

import (
	"errors"
	"math"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/maputil"
)

var (
	ErrOAuthRefreshAccountRereadFailed = errors.New("oauth refresh account reread failed")
	ErrOAuthRefreshAccountStateChanged = errors.New("oauth refresh account state changed")
	ErrOAuthRefreshCredentialPersist   = errors.New("oauth refresh credential persistence failed")
)

// OAuthTokensChanged 只看授权令牌，过期时间等元数据变化不代表换了授权。
func (a *Account) OAuthTokensChanged(credentials map[string]any) bool {
	access, _ := credentials["access_token"].(string)
	refresh, _ := credentials["refresh_token"].(string)
	return a == nil || (access != "" && access != a.GetCredential("access_token")) ||
		(refresh != "" && refresh != a.GetCredential("refresh_token"))
}

// StampOAuthGrant 由服务端为完整授权标记版本；重交相同凭据不产生新版本。
// a 是提交前的账号，首次授权时为 nil。返回值表示本次是否换了授权。
func (a *Account) StampOAuthGrant(credentials map[string]any, now time.Time) (bool, error) {
	previous := int64(0)
	if a != nil {
		previous = a.GetCredentialAsInt64("_token_version")
	}
	// 完整重授权和后台换令牌都会更新 _token_version，只有前者需要重新首查额度。
	if a != nil && a.IsOpenAIOAuth() {
		delete(credentials, "_oauth_granted_at")
		if granted := a.GetCredentialAsInt64("_oauth_granted_at"); granted > 0 {
			credentials["_oauth_granted_at"] = granted
		}
	}
	if !a.OAuthTokensChanged(credentials) {
		delete(credentials, "_token_version")
		if previous > 0 {
			credentials["_token_version"] = previous
		}
		return false, nil
	}
	if previous == math.MaxInt64 {
		return false, errors.New("invalid OAuth token version")
	}
	credentials["_token_version"] = max(now.UnixMilli(), previous+1)
	if a != nil && a.IsOpenAIOAuth() {
		credentials["_oauth_granted_at"] = now.UnixMilli()
	}
	return true, nil
}

// OAuthRefreshResult 统一刷新结果
type OAuthRefreshResult struct {
	Refreshed      bool           // 实际执行了刷新
	NewCredentials map[string]any // 刷新后的 credentials（nil 表示未刷新）
	Account        *Account       // 成功时为最新 account；刷新错误时为实际尝试的凭据快照
	LockHeld       bool           // 锁被其他 worker 持有（未执行刷新）
}

func SnapshotOAuthRefreshAccount(account *Account) *Account {
	if account == nil {
		return nil
	}
	snapshot := *account
	snapshot.Credentials = maputil.ShallowCopyMap(account.Credentials)
	if account.ProxyID != nil {
		proxyID := *account.ProxyID
		snapshot.ProxyID = &proxyID
	}
	return &snapshot
}

// MergeCredentials 将旧 credentials 中不存在于新 map 的字段保留到新 map 中
func MergeCredentials(oldCreds, newCreds map[string]any) map[string]any {
	if newCreds == nil {
		newCreds = make(map[string]any)
	}
	for k, v := range oldCreds {
		if _, exists := newCreds[k]; !exists {
			newCreds[k] = v
		}
	}
	return newCreds
}
