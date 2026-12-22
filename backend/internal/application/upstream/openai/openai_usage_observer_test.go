package openai

import (
	"testing"
	"testing/synctest"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestManagedUsageObserverJoinsLaterBackgroundStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := normalUsageSyncAccount(41)
		repo := &usageSyncRepository{accounts: map[int64]*domain.Account{41: account}}
		svc := &OpenAIQuotaService{accountRepo: repo}
		svc.usageSyncManaged.Store(true)
		events, release, err := svc.SubscribeUsage(t.Context(), account.ID)
		require.NoError(t, err)
		defer release()
		synctest.Wait()
		require.Empty(t, svc.usagePushStreams, "an idle observer must not start an upstream request")
		require.Empty(t, events, "no snapshot must not fabricate quota data")

		require.NoError(t, repo.UpdateExtra(t.Context(), account.ID, map[string]any{
			openAIQuotaRateLimitSnapshotKey: &OpenAIRateLimitSnapshot{FetchedAt: 1},
		}))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Len(t, events, 1)
		// 故意不消费旧快照：切换到共享流时最新推送必须覆盖它，不能阻塞持锁写入。
		owner := make(chan OpenAIUsagePushEvent, 1)
		stream := &openAIUsagePushStream{
			identity:   usageSyncIdentity(account),
			background: true, listeners: map[chan OpenAIUsagePushEvent]struct{}{owner: {}},
			last: &OpenAIUsagePushEvent{Type: "quota", Transport: "websocket", Quota: &gatewayprotocol.OpenAIQuotaUsage{FetchedAt: 2}},
		}
		svc.usagePushMu.Lock()
		svc.usagePushStreams = map[int64]*openAIUsagePushStream{account.ID: stream}
		svc.usagePushMu.Unlock()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Len(t, stream.listeners, 2)
		require.Len(t, events, 1)
		require.Equal(t, *stream.last, <-events)

		require.NoError(t, repo.UpdateExtra(t.Context(), account.ID, map[string]any{
			openAIQuotaRateLimitSnapshotKey: &OpenAIRateLimitSnapshot{FetchedAt: 3},
		}))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Empty(t, events, "the database observer must stop after joining")
		release()
		require.Len(t, stream.listeners, 1)
		require.Contains(t, stream.listeners, owner)
	})
}

func TestManagedUsageObserverRespectsStreamCapacityOnHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		account := normalUsageSyncAccount(41)
		repo := &usageSyncRepository{accounts: map[int64]*domain.Account{41: account}}
		svc := &OpenAIQuotaService{accountRepo: repo}
		svc.usageSyncManaged.Store(true)
		events, release, err := svc.SubscribeUsage(t.Context(), account.ID)
		require.NoError(t, err)
		defer release()
		stream := &openAIUsagePushStream{identity: usageSyncIdentity(account), background: true, listeners: make(map[chan OpenAIUsagePushEvent]struct{})}
		for range 17 {
			stream.listeners[make(chan OpenAIUsagePushEvent, 1)] = struct{}{}
		}
		svc.usagePushMu.Lock()
		svc.usagePushStreams = map[int64]*openAIUsagePushStream{account.ID: stream}
		svc.usagePushMu.Unlock()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Len(t, events, 1)
		require.Equal(t, "fallback", (<-events).Type)
		require.Len(t, stream.listeners, 17)
		_, _, err = svc.SubscribeUsage(t.Context(), account.ID)
		require.ErrorContains(t, err, "too many usage observers")
	})
}

func TestManagedUsageObserverDoesNotReplayReplacedAccount(t *testing.T) {
	f := newUsageSyncFixture(t)
	f.syncer.opts.scanInterval = 30 * time.Second
	now := time.Now()
	f.repo.accounts[41].LastUsedAt = &now
	f.syncer.Start()
	require.Eventually(t, func() bool {
		f.quota.usagePushMu.Lock()
		defer f.quota.usagePushMu.Unlock()
		stream := f.quota.usagePushStreams[41]
		return stream != nil && stream.last != nil && stream.last.Transport == "websocket"
	}, 3*time.Second, 10*time.Millisecond)
	original, stopOriginal, err := f.quota.SubscribeUsage(t.Context(), 41)
	require.NoError(t, err)
	defer stopOriginal()
	require.Len(t, original, 1)
	require.Equal(t, "websocket", (<-original).Transport)

	// 同一行更换授权，后台尚未重建。旧流和未标明身份的历史快照均不能回放。
	f.repo.mu.Lock()
	f.repo.accounts[41].Credentials = map[string]any{"chatgpt_account_id": "other", "chatgpt_user_id": "other"}
	f.repo.mu.Unlock()
	events, release, err := f.quota.SubscribeUsage(t.Context(), 41)
	require.NoError(t, err)
	defer release()
	require.Empty(t, events)
	f.quota.usagePushMu.Lock()
	listeners := len(f.quota.usagePushStreams[41].listeners)
	f.quota.usagePushMu.Unlock()
	require.Equal(t, 2, listeners, "only the background owner and original observer stay on the old stream")
	require.EqualValues(t, 1, f.connCount.Load())
	f.syncer.Stop()
	require.Len(t, original, 1)
	require.Equal(t, OpenAIUsagePushEvent{Type: "fallback", Transport: "polling"}, <-original)
	require.Empty(t, events, "releasing the old owner must not interrupt the new observer")
}

func TestManagedUsageObserverWaitsForMatchingShadowOwnerAndRoute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		current, shadow := normalUsageSyncAccount(42), normalUsageSyncAccount(43)
		current.Proxy = &domain.Proxy{ID: 71, Protocol: "http", Host: "localhost", Port: 8000}
		current.ProxyID = &current.Proxy.ID
		shadow.ParentAccountID = &current.ID
		shadow.Credentials = nil
		repo := &usageSyncRepository{accounts: map[int64]*domain.Account{current.ID: current, shadow.ID: shadow}}
		svc := &OpenAIQuotaService{accountRepo: repo, usagePushStreams: make(map[int64]*openAIUsagePushStream)}
		svc.usageSyncManaged.Store(true)
		install := func(owner *domain.Account) *openAIUsagePushStream {
			stream := &openAIUsagePushStream{
				identity:   usageSyncIdentity(owner),
				background: true,
				listeners:  make(map[chan OpenAIUsagePushEvent]struct{}),
				last:       &OpenAIUsagePushEvent{Type: "quota", Transport: "websocket", Quota: &gatewayprotocol.OpenAIQuotaUsage{FetchedAt: 2}},
			}
			svc.usagePushMu.Lock()
			svc.usagePushStreams[shadow.ID] = stream
			svc.usagePushMu.Unlock()
			return stream
		}
		events, release, err := svc.SubscribeUsage(t.Context(), shadow.ID)
		require.NoError(t, err)
		defer release()
		synctest.Wait()

		// 两个母账号的凭据相同，但不能复用另一条绑定的流。
		require.NoError(t, repo.UpdateExtra(t.Context(), shadow.ID, map[string]any{
			openAIQuotaRateLimitSnapshotKey: &OpenAIRateLimitSnapshot{FetchedAt: 1},
		}))
		old := *current
		old.ID = 41
		stream := install(&old)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Empty(t, events)
		require.Empty(t, stream.listeners)

		svc.usagePushMu.Lock()
		delete(svc.usagePushStreams, shadow.ID)
		svc.usagePushMu.Unlock()
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Empty(t, events, "old anonymous snapshot must stay hidden while the owner restarts")

		old = *current
		old.Proxy = &domain.Proxy{ID: 71, Protocol: "http", Host: "localhost", Port: 8001}
		stream = install(&old)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Empty(t, events)
		require.Empty(t, stream.listeners)

		stream = install(current)
		time.Sleep(5 * time.Second)
		synctest.Wait()
		require.Len(t, events, 1)
		require.Equal(t, *stream.last, <-events)
		release()
		require.Empty(t, stream.listeners)
		current.Status = domain.StatusError
		_, _, err = svc.SubscribeUsage(t.Context(), shadow.ID)
		require.ErrorContains(t, err, "active accounts")
	})
}
