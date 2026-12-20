package openaiws

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSConnPool_ProxyReassignmentIsolatesHandshakes(t *testing.T) {
	direct := platformegress.DirectRoute(false)
	first := platformegress.ExternalProxyRoute("http://user:old@127.0.0.1:18080")
	second := platformegress.ExternalProxyRoute("http://user:old@127.0.0.1:18081")
	rotated := platformegress.ExternalProxyRoute("http://user:new@127.0.0.1:18080")
	for _, tc := range []struct {
		name     string
		from, to platformegress.Route
	}{
		{"assign", direct, first},
		{"rebalance", first, second},
		{"rotate-credentials", first, rotated},
		{"remove", first, direct},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			pool := NewOpenAIWSConnPool(cfg)
			t.Cleanup(pool.Close)
			dialer := &openAIWSCountingDialer{}
			pool.SetClientDialerForTest(dialer)
			req := OpenAIWSAcquireRequest{
				Account:     &domain.Account{ID: 132, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey},
				WSURL:       "wss://upstream.invalid/v1/responses",
				Headers:     http.Header{"Authorization": {"Bearer test"}},
				EgressRoute: tc.from,
			}
			original, err := pool.Acquire(ctx, req)
			require.NoError(t, err)
			originalID := original.ConnID()
			original.Release()

			// 粘性请求也不得用已改绑前的连接；普通请求应腾出空闲槽并重新拨号。
			req.EgressRoute = tc.to
			req.PreferredConnID, req.ForcePreferredConn = originalID, true
			preferred, err := pool.Acquire(ctx, req)
			if preferred != nil {
				preferred.Release()
			}
			require.ErrorIs(t, err, ErrOpenAIWSPreferredConnUnavailable)
			req.ForcePreferredConn = false
			current, err := pool.Acquire(ctx, req)
			require.NoError(t, err)
			currentID := current.ConnID()
			current.Release()
			require.NotEqual(t, originalID, currentID)

			req.PreferredConnID = ""
			again, err := pool.Acquire(ctx, req)
			require.NoError(t, err)
			defer again.Release()
			require.Equal(t, currentID, again.ConnID())
			require.True(t, again.Reused())
			require.Equal(t, 2, dialer.DialCount())
		})
	}
}
