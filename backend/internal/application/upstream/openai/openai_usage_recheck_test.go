package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestUsageRecheckGrantAndFreshness(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Millisecond)
	a := normalUsageSyncAccount(41)
	a.CreatedAt = now.Add(-time.Hour)
	require.True(t, usageRecheckDue(a, now), "已入库但没有额度的新账号需要首查")
	a.Extra = map[string]any{"codex_usage_updated_at": now.Add(-time.Minute).Format(time.RFC3339Nano)}
	a.Credentials["_token_version"] = now.UnixMilli()
	require.False(t, usageRecheckDue(a, now), "自动换令牌不改变首查时间")
	require.True(t, usageRecheckDue(a, now.Add(usageIdleRefreshInterval)))
	next := map[string]any{"access_token": "replacement"}
	changed, err := a.StampOAuthGrant(next, now)
	require.NoError(t, err)
	require.True(t, changed)
	a.Credentials = next
	require.True(t, usageRecheckDue(a, now))
	a.Extra["codex_usage_updated_at"] = now.Add(time.Millisecond).Format(time.RFC3339Nano)
	replay := map[string]any{"access_token": "replacement"}
	changed, err = a.StampOAuthGrant(replay, now.Add(time.Second))
	require.NoError(t, err)
	require.False(t, changed)
	require.Equal(t, now.UnixMilli(), replay["_oauth_granted_at"])
	require.False(t, usageRecheckDue(a, now.Add(time.Second)))
}

func TestUsageRecheckRespectsNewBoundariesDuringCooldown(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	owner := normalUsageSyncAccount(41)
	shadow := normalUsageSyncAccount(42)
	shadow.ParentAccountID = &owner.ID
	targets := []*domain.Account{shadow}
	last := now.Add(-time.Minute)
	shadow.Extra = map[string]any{"codex_7d_reset_at": now.Format(time.RFC3339)}
	require.True(t, usageRecheckBoundaryCrossed(targets, last, now), "影子周窗口在冷却内到期")
	require.False(t, usageRecheckBoundaryCrossed(targets, now, now.Add(time.Second)), "同一到期点不绕过退避")
	require.False(t, usageRecheckBoundaryCrossed(targets, last, now.Add(-time.Second)), "不提前重查")
	shadow.Extra = nil
	shadow.RateLimitResetAt = &now
	require.True(t, usageRecheckBoundaryCrossed(targets, last, now))
}

func TestUsageRecheckLateOldBatchCannotCoolDownNewGrant(t *testing.T) {
	f := newUsageSyncFixture(t)
	f.syncer.opts.retryMax = 5 * time.Minute
	owner := f.repo.accounts[41]
	now := time.Now()
	owner.CreatedAt = now.Add(-time.Hour)
	owner.Credentials["_oauth_granted_at"] = now.Add(-time.Second).UnixMilli()
	attempts := map[int64]usageRecheckAttempt{owner.ID: {at: now, grantAt: owner.CreatedAt}}
	due := usageRecheckBatch{owner: {owner}}
	require.NoError(t, f.syncer.recheckUsage(t.Context(), due, attempts))
	require.EqualValues(t, 1, f.httpCalls.Load(), "新授权早于旧批次的执行时间也要立即补查")
	owner.Credentials["_token_version"] = now.Add(time.Second).UnixMilli()
	require.NoError(t, f.syncer.recheckUsage(t.Context(), due, attempts))
	require.EqualValues(t, 1, f.httpCalls.Load(), "普通令牌轮换仍受冷却限制")
}

func TestUsageRecheckNewGrantWhilePreviousBatchIsRunning(t *testing.T) {
	f := newUsageSyncFixture(t)
	f.syncer.opts.scanInterval = time.Hour
	f.syncer.opts.retryMax = 5 * time.Minute
	a := f.repo.accounts[41]
	a.CreatedAt = time.Now().Add(-time.Minute)
	a.Schedulable = false
	started, release := make(chan struct{}), make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.httpCalls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"account_id":"acct-41","user_id":"user-41","rate_limit":{"primary_window":{"used_percent":13,"limit_window_seconds":18000}}}`)
	}))
	t.Cleanup(api.Close)
	f.quota.privacyClientFactory = newQuotaRedirectingFactory(api)
	f.syncer.Start()
	defer f.syncer.Stop()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("没有启动首查")
	}
	time.Sleep(5 * time.Millisecond)
	f.repo.mu.Lock()
	a.Credentials["_oauth_granted_at"] = time.Now().UnixMilli()
	f.repo.mu.Unlock()
	f.syncer.ScheduleQuotaRefresh()
	time.Sleep(150 * time.Millisecond)
	close(release)
	require.Eventually(t, func() bool { return f.httpCalls.Load() == 2 && f.repo.writes.Load() >= 1 }, 3*time.Second, 10*time.Millisecond)
	f.syncer.Stop()
	require.False(t, a.Schedulable)
	require.Nil(t, a.LastUsedAt)
	require.Zero(t, f.connCount.Load())
	require.False(t, usageRecheckDue(a, time.Now()))
}

func TestUsagePushPendingPreservesPartialWindows(t *testing.T) {
	target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: 41, OwnerID: 41}
	at := time.Now().UTC().Truncate(time.Second)
	var pending map[string]any
	for i, w := range []gatewayprotocol.OpenAIRateLimitWindow{
		{UsedPercent: 100, LimitWindowSeconds: 18000, ResetAfterSeconds: 1200},
		{UsedPercent: 85, LimitWindowSeconds: 604800, ResetAfterSeconds: 3000},
		{UsedPercent: 8, LimitWindowSeconds: 18000},
	} {
		var observed bool
		pending, observed = mergeUsagePushUpdates(pending, target, &gatewayprotocol.OpenAIQuotaUsage{
			FetchedAt: at.Unix(), ObservedAt: at.Add(time.Duration(i) * time.Millisecond),
			RateLimit: &gatewayprotocol.OpenAIRateLimit{PrimaryWindow: &w},
		})
		require.True(t, observed)
	}
	// 只有余额、心跳或不属于影子的窗口，不延长有效额度的静默时限。
	_, observed := mergeUsagePushUpdates(pending, target, &gatewayprotocol.OpenAIQuotaUsage{})
	require.False(t, observed)
	target.AccountID = 42
	_, observed = mergeUsagePushUpdates(pending, target, &gatewayprotocol.OpenAIQuotaUsage{
		RateLimit: &gatewayprotocol.OpenAIRateLimit{PrimaryWindow: &gatewayprotocol.OpenAIRateLimitWindow{LimitWindowSeconds: 18000}},
	})
	require.False(t, observed)
	require.Equal(t, 8.0, pending["codex_5h_used_percent"])
	require.Nil(t, pending["codex_5h_reset_at"])
	require.Equal(t, 85.0, pending["codex_7d_used_percent"])
	require.Equal(t, at.Add(3000*time.Second).Format(time.RFC3339), pending["codex_7d_reset_at"])
	require.Equal(t, at.Add(time.Millisecond).Format(time.RFC3339Nano), pending["codex_7d_observed_at"])
	require.Equal(t, at.Add(2*time.Millisecond).Format(time.RFC3339Nano), pending["codex_5h_observed_at"])
}

func TestUsageRecheckDue(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	before, after := now.Add(-time.Hour), now.Add(time.Hour)
	a := normalUsageSyncAccount(41)
	require.False(t, usageRecheckDue(a, now), "未使用的空账号不主动查询")
	a.Extra = map[string]any{"codex_rate_limit_snapshot": map[string]any{
		"fetched_at": before.Unix(),
		"rate_limit": map[string]any{"primary_window": map[string]any{
			"used_percent": 100, "limit_window_seconds": 18000, "reset_at": now.Unix(),
		}},
	}}
	require.True(t, usageRecheckDue(a, now), "仅保留历史整包时也能发现过期窗口")
	a.Extra = map[string]any{"codex_5h_used_percent": 100}
	require.True(t, usageRecheckDue(a, now), "缺失重置时间的满额也需要补查")
	a.Extra = nil
	a.RateLimitResetAt = &after
	require.False(t, usageRecheckDue(a, now))
	a.RateLimitResetAt = &before
	require.True(t, usageRecheckDue(a, now), "限流已到期但还没有额度采样")
	a.Extra = map[string]any{
		"codex_usage_updated_at": now.Format(time.RFC3339),
		"codex_5h_used_percent":  0,
		"codex_5h_reset_at":      now.Format(time.RFC3339),
	}
	require.False(t, usageRecheckDue(a, now), "已归零且无下次重置时间，不循环补查")
	a.Extra["codex_5h_used_percent"] = 100
	require.True(t, usageRecheckDue(a, now), "上游仍返回上一周期满额且未给出新边界，需要稍后重试")
	a.Extra["codex_5h_used_percent"] = 0
	a.Extra["codex_7d_used_percent"] = 100
	a.Extra["codex_7d_observed_at"] = before.Format(time.RFC3339)
	a.Extra["codex_5h_observed_at"] = now.Format(time.RFC3339)
	a.Extra["codex_7d_reset_at"] = after.Format(time.RFC3339)
	require.False(t, usageRecheckDue(a, now))
	require.True(t, usageRecheckDue(a, after), "5h 采样不掩盖 7d 到期")
	a.Extra["codex_7d_used_percent"] = 0
	require.True(t, usageRecheckDue(a, after), "旧窗口的零用量也不代表新窗口")
}

func TestOpenAIUsageBackgroundRechecksStoppedAccountsWithoutOpeningWS(t *testing.T) {
	f := newUsageSyncFixture(t)
	reset := time.Now().Add(-time.Minute)
	a := f.repo.accounts[41]
	a.Schedulable = false
	a.Extra = map[string]any{"codex_5h_used_percent": 100, "codex_5h_reset_at": reset.Format(time.RFC3339)}
	for id := int64(42); id <= 44; id++ {
		other := normalUsageSyncAccount(id)
		other.RateLimitResetAt = &reset
		f.repo.accounts[id] = other
	}
	f.repo.accounts[42].Status = domain.StatusError
	f.repo.accounts[43].Type = domain.AccountTypeAPIKey
	f.repo.accounts[44].AutoPauseOnExpired = true
	f.repo.accounts[44].ExpiresAt = &reset
	f.syncer.Start()
	require.Eventually(t, func() bool { return f.storedPercent() == 10 }, 2*time.Second, 5*time.Millisecond)
	require.Never(t, func() bool { return f.httpCalls.Load() > 1 }, 2*f.syncer.opts.retryMax, 10*time.Millisecond)
	f.syncer.Stop()
	require.EqualValues(t, 1, f.httpCalls.Load(), "只查额度，不查重置卡、用量详情或 WS 发现")
	require.Zero(t, f.connCount.Load())
	require.False(t, a.Schedulable)
	require.Nil(t, a.LastUsedAt)
}

func TestOpenAIUsageBackgroundPreservesEarlierBaselineReset(t *testing.T) {
	f := newUsageSyncFixture(t)
	f.firstResetSoon.Store(true)
	now := time.Now()
	f.repo.accounts[41].LastUsedAt = &now
	f.syncer.Start()
	require.Eventually(t, func() bool { return f.storedPercent() == 25 }, 2*time.Second, 5*time.Millisecond)
	events, release, err := f.quota.SubscribeUsage(t.Context(), 41)
	require.NoError(t, err)
	defer release()
	require.Eventually(t, func() bool {
		select {
		case event := <-events:
			return event.Transport == "websocket" && event.Quota != nil && event.Quota.RateLimit.PrimaryWindow.UsedPercent == 10
		default:
			return false
		}
	}, 4*time.Second, 10*time.Millisecond, "初始基线的更早边界必须触发刷新并推送给已有观察者")
	f.syncer.Stop()
	require.Equal(t, 10.0, f.storedPercent())
	require.EqualValues(t, 1, f.connCount.Load(), "补查不重建现有 WS")
}

func TestUsageRecheckFailuresDoNotStarveRemainingAccounts(t *testing.T) {
	f := newUsageSyncFixture(t)
	due := make(usageRecheckBatch)
	tokens := make(map[string]string)
	for id := int64(41); id <= 45; id++ {
		a := normalUsageSyncAccount(id)
		f.repo.accounts[id] = a
		tokens[domain.OpenAITokenCacheKey(a)] = "fixture-token"
		due[a] = []*domain.Account{a}
	}
	f.quota.tokenProvider = NewOpenAITokenProvider(f.repo, &stubQuotaTokenCache{tokens: tokens}, nil)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f.httpCalls.Add(1) <= 4 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"rate_limit":{"primary_window":{"used_percent":0,"limit_window_seconds":18000}}}`)
	}))
	defer api.Close()
	f.quota.privacyClientFactory = newQuotaRedirectingFactory(api)
	require.NoError(t, f.syncer.recheckUsage(t.Context(), due, make(map[int64]usageRecheckAttempt)))
	require.EqualValues(t, 5, f.httpCalls.Load())
	require.EqualValues(t, 1, f.repo.writes.Load())
}

func TestOpenAIUsageBackgroundRecheckRetriesAndSharesOwner(t *testing.T) {
	f := newUsageSyncFixture(t)
	reset := time.Now().Add(-time.Minute)
	owner := f.repo.accounts[41]
	owner.RateLimitResetAt = &reset
	shadow := normalUsageSyncAccount(42)
	shadow.ParentAccountID = &owner.ID
	shadow.RateLimitResetAt = &reset
	f.repo.accounts[42] = shadow
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if f.httpCalls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"code":"token_revoked"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"account_id":"acct-41","user_id":"user-41","rate_limit":{"primary_window":{"used_percent":0,"limit_window_seconds":18000,"reset_after_seconds":0}},"additional_rate_limits":[{"metered_feature":"codex_bengalfox","rate_limit":{"primary_window":{"used_percent":17,"limit_window_seconds":18000,"reset_after_seconds":900}}}]}`)
	}))
	t.Cleanup(api.Close)
	f.quota.privacyClientFactory = newQuotaRedirectingFactory(api)
	f.syncer.Start()
	require.Eventually(t, func() bool { return f.httpCalls.Load() == 1 }, 2*time.Second, 5*time.Millisecond)
	require.Never(t, func() bool { return f.httpCalls.Load() > 1 }, 2*f.syncer.opts.scanInterval, 5*time.Millisecond)
	require.Eventually(t, func() bool { return f.repo.writes.Load() == 2 }, 2*time.Second, 5*time.Millisecond)
	f.syncer.Stop()
	require.EqualValues(t, 2, f.httpCalls.Load())
	require.Equal(t, domain.StatusActive, owner.Status)
	require.Equal(t, 0.0, owner.Extra["codex_5h_used_percent"])
	require.Equal(t, 17.0, shadow.Extra["codex_5h_used_percent"])
}
