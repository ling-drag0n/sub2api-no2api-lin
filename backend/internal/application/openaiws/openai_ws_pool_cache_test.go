package openaiws

import (
	"context"
	"net/http"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
)

func TestCacheObservationUsesPhysicalHandshake(t *testing.T) {
	pool := NewOpenAIWSConnPool(&config.Config{})
	t.Cleanup(pool.Close)
	pool.SetClientDialerForTest(&openAIWSFakeDialer{})
	headers := make(http.Header)
	headers.Set("session_id", "planned")
	conn, err := pool.DialConn(t.Context(), OpenAIWSAcquireRequest{
		Account: &domain.Account{ID: 91, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth},
		WSURL:   "wss://example.com/v1/responses",
		Headers: headers,
		HeadersFactory: func(_ context.Context, h http.Header) (http.Header, error) {
			h.Set("session_id", "sent")
			return h, nil
		},
	})
	require.NoError(t, err)
	t.Cleanup(conn.close)
	lease := &OpenAIWSConnLease{conn: conn}
	headers.Set("session_id", "prepared-next-turn")
	require.NotEqual(t, OutboundSessionDigest(headers), lease.OutboundSessionDigest())
	headers.Set("session_id", "sent")
	require.NotEmpty(t, lease.OutboundSessionDigest())
	require.Equal(t, OutboundSessionDigest(headers), lease.OutboundSessionDigest())
}
