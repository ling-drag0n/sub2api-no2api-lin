package repository

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestSchedulerMetadataPreservesHTTPWSSessionMode(t *testing.T) {
	for _, mode := range []string{domain.OpenAIHTTPWSSessionModeOff, domain.OpenAIHTTPWSSessionModeFirstTurn, domain.OpenAIHTTPWSSessionModeFullSession} {
		t.Run(mode, func(t *testing.T) {
			account := domain.Account{
				ID: 1, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Extra: map[string]any{domain.OpenAIHTTPWSSessionModeExtraKey: mode, domain.OpenAIWSSSEAccelerationExtraKey: true},
			}
			_, metadata, err := marshalSchedulerCacheAccount(account)
			require.NoError(t, err)
			decoded, err := decodeCachedAccount(metadata)
			require.NoError(t, err)
			require.Equal(t, mode, decoded.ResolveOpenAIHTTPWSSessionMode())
		})
	}
}
