package tokenrefresh

import (
	"context"
	"errors"

	refresh "github.com/DR-lin-eng/sub2api-no2api/internal/application/upstream/refresh"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
)

// RefreshDurably preserves the provider rate admission around the durable
// intent/receipt operation. Embedding OAuthRefreshExecutor alone does not
// promote DurableOAuthRefreshExecutor, so this forwarding method is required
// for SIWC accounts in the production coordinator.
func (e *rateLimitedOAuthRefreshExecutor) RefreshDurably(ctx context.Context, account *domain.Account) (*domain.OAuthRefreshResult, error) {
	if e == nil || e.OAuthRefreshExecutor == nil {
		return nil, &refresh.ProviderConfigurationRefreshError{Err: errors.New("OAuth refresh executor is not configured")}
	}
	release := func() {}
	if e.acquireRate != nil {
		var err error
		release, err = e.acquireRate(ctx)
		if err != nil {
			return nil, err
		}
	}
	defer release()
	durable, ok := e.OAuthRefreshExecutor.(ports.DurableOAuthRefreshExecutor)
	if !ok {
		return nil, &refresh.ProviderConfigurationRefreshError{Err: errors.New("durable OAuth refresh executor is not configured")}
	}
	return durable.RefreshDurably(ctx, account)
}
