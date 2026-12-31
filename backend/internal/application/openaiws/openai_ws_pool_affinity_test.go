package openaiws

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
)

func TestOpenAIWSConnPool_PreferredOrNewUsesOnlyUnusedMatchingPreDial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
		cfg.Gateway.OpenAIWS.MinIdlePerAccount = 2
		cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
		cfg.Gateway.OpenAIWS.QueueLimitPerConn = 1
		pool := NewOpenAIWSConnPool(cfg)
		defer pool.Close()
		dialer := &openAIWSCountingDialer{}
		pool.SetClientDialerForTest(dialer)
		req := OpenAIWSAcquireRequest{
			Account:            &domain.Account{ID: 132, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 2},
			WSURL:              "wss://example.com/v1/responses",
			ForceNewConn:       true,
			IndependentSession: "session-a",
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		first, err := pool.Acquire(ctx, req)
		require.NoError(t, err)
		synctest.Wait()
		require.Equal(t, 2, dialer.DialCount())
		req.PreferredConnID, req.ForceNewConn = first.ConnID(), false

		// 预拨连接尚未写入，但路由不同，仍应等原连接。
		other := req
		other.Headers = http.Header{gatewayprotocol.OpenAICodexRoutingHintHeader: {"model=other"}}
		short, stop := context.WithTimeout(ctx, time.Millisecond)
		defer stop()
		_, err = pool.Acquire(short, other)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		other = req
		other.IndependentSession = "session-b"
		short, stop = context.WithTimeout(ctx, time.Millisecond)
		defer stop()
		_, err = pool.Acquire(short, other)
		require.ErrorIs(t, err, context.DeadlineExceeded)

		spare, err := pool.Acquire(ctx, req)
		require.NoError(t, err)
		require.NotEqual(t, first.ConnID(), spare.ConnID())
		require.NoError(t, spare.WriteJSON(map[string]any{"type": "response.create"}, 0))
		spare.Release()

		// 即使没有提交 checkpoint，写过业务帧的备用连接也不再是空白连接。
		waiting, abort := context.WithCancel(ctx)
		defer abort()
		done := make(chan error, 1)
		go func() {
			_, err := pool.Acquire(waiting, req)
			done <- err
		}()
		synctest.Wait()
		_, err = pool.Acquire(ctx, req)
		require.ErrorIs(t, err, ErrOpenAIWSConnQueueFull)
		abort()
		require.ErrorIs(t, <-done, context.Canceled)

		first.Release()
		next, err := pool.Acquire(ctx, req)
		require.NoError(t, err)
		require.Equal(t, req.PreferredConnID, next.ConnID())
		next.Release()
		require.Equal(t, 2, dialer.DialCount())
	})
}

func TestOpenAIWSConnPool_StaleSessionDoesNotEvictAnotherSession(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 2
	cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 2
	pool := NewOpenAIWSConnPool(cfg)
	defer pool.Close()
	pool.SetClientDialerForTest(&openAIWSCountingDialer{})
	req := OpenAIWSAcquireRequest{
		Account: &domain.Account{ID: 132, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Concurrency: 2},
		WSURL:   "wss://example.com/v1/responses", ForceNewConn: true,
	}
	b, err := pool.Acquire(t.Context(), req)
	require.NoError(t, err)
	b.Release()
	a, err := pool.Acquire(t.Context(), req)
	require.NoError(t, err)
	a.Release()

	// 已丢失的绑定没有可置换的自有连接；不能挤走最早空闲的 B。
	req.ForceNewConn, req.IndependentSession, req.PreferredConnID = false, "session-a", "missing"
	_, err = pool.Acquire(t.Context(), req)
	require.ErrorIs(t, err, ErrOpenAIWSConnQueueFull)

	// A 自己的握手不兼容，只替换 A。
	req.PreferredConnID = a.ConnID()
	req.Headers = http.Header{"User-Agent": {"other-agent"}}
	rebuilt, err := pool.Acquire(t.Context(), req)
	require.NoError(t, err)
	require.False(t, rebuilt.Reused())
	rebuilt.Release()
	req.Headers, req.IndependentSession, req.ForcePreferredConn = nil, "", true
	req.PreferredConnID = b.ConnID()
	preserved, err := pool.Acquire(t.Context(), req)
	require.NoError(t, err)
	preserved.Release()
	req.PreferredConnID = a.ConnID()
	_, err = pool.Acquire(t.Context(), req)
	require.ErrorIs(t, err, ErrOpenAIWSPreferredConnUnavailable)
}
