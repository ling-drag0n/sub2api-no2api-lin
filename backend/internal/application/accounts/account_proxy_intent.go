package accounts

import (
	"context"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

// UpdateAccountWithProxyIntent 供普通编辑和 CRS 同步使用。读取账号后可能发生代理均分或
// 费率同步，只有请求明确指定了代理才改绑，不能把读取时的代理当作写入意图。
func UpdateAccountWithProxyIntent(ctx context.Context, repo ports.AccountRepository, account *domain.Account, proxyID *int64) error {
	if updater, ok := repo.(ports.AccountBillingSettingsRepository); ok {
		return updater.UpdateWithAccountBillingSettings(ctx, account, domain.AccountBillingSettingsUpdate{ProxyID: proxyID})
	}
	// 仅实现整实体更新的仓储沿用原有契约。
	if proxyID != nil {
		account.ProxyID = proxyID
		if *proxyID == 0 {
			account.ProxyID = nil
		}
		account.Proxy = nil
	}
	return repo.Update(ctx, account)
}
