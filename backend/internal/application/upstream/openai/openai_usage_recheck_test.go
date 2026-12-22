package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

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
		due[a] = []int64{id}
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
	require.NoError(t, f.syncer.recheckUsage(t.Context(), due, make(map[int64]time.Time)))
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
