package openai

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"golang.org/x/sync/errgroup"
)

// 同一持证账号只查一次，母账号和 Spark 影子仍分别投影各自的额度桶。
type usageRecheckBatch map[*domain.Account][]int64

func usageRecheckDue(a *domain.Account, now time.Time) bool {
	if a.AutoPauseOnExpired && a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) {
		return false
	}
	extra := a.Extra
	// 旧版仅保存整包的行也能自行进入补查；正常账号不反序列化额度桶。
	if raw := extra[openAIQuotaRateLimitSnapshotKey]; raw != nil && extra["codex_5h_used_percent"] == nil && extra["codex_7d_used_percent"] == nil {
		var usage gatewayprotocol.OpenAIQuotaUsage
		if data, err := json.Marshal(raw); err == nil && json.Unmarshal(data, &usage) == nil && usage.FetchedAt > 0 {
			target := gatewayprotocol.OpenAIUsageSnapshotTarget{AccountID: a.ID, OwnerID: a.ID}
			if a.IsShadow() {
				target.OwnerID = *a.ParentAccountID
			}
			_, extra = projectCodexUsage(target, &usage)
		}
	}
	for _, window := range []string{"5h", "7d"} {
		reset, ok := gatewayprotocol.OpenAICodexWindowResetAt(extra, window)
		used, known := gatewayprotocol.ResolveAccountExtraNumber(extra, "codex_"+window+"_used_percent")
		if !ok && known && used >= 100 {
			return true // 满额但缺重置时间，需要向上游确认，而非永久停调。
		}
		if !ok || now.Before(reset) {
			continue
		}
		// 没有下一周期时上游会返回 reset_after_seconds=0，不重复刷新已确认的空窗口。
		observed, _ := gatewayprotocol.OpenAICodexWindowObservedAt(extra, window)
		if !known || used != 0 || observed.Unix() < reset.Unix() {
			return true
		}
	}
	if reset := a.RateLimitResetAt; reset != nil && !now.Before(*reset) {
		stamp, _ := a.Extra["codex_usage_updated_at"].(string)
		observed, _ := gatewayprotocol.ParseTime(stamp)
		return observed.Before(*reset)
	}
	return false
}

// 仅由定时扫描触发。前一批未结束时跳过本轮，不排队，不阻塞实时连接的建立和回收。
func (s *OpenAIUsageSyncService) recheckUsage(ctx context.Context, due usageRecheckBatch, retryAt map[int64]time.Time) error {
	repo, ok := s.quota.accountRepo.(usageSnapshotRepository)
	if !ok {
		return nil
	}
	now := time.Now()
	maps.DeleteFunc(retryAt, func(_ int64, t time.Time) bool { return !t.After(now) })
	var group errgroup.Group
	group.SetLimit(4)
	for owner, ids := range due {
		if ctx.Err() != nil {
			break
		}
		if _, cooling := retryAt[owner.ID]; cooling {
			continue
		}
		retryAt[owner.ID] = time.Now().Add(s.opts.retryMax)
		group.Go(func() error {
			callCtx, cancel := context.WithTimeout(ctx, openaiQuotaUpstreamTimeout)
			defer cancel()
			callCtx = context.WithValue(callCtx, usageExpectedOwnerKey{}, owner)
			usage, err := s.quota.queryQuotaWindows(callCtx, owner.ID)
			if err != nil {
				if ctx.Err() == nil {
					slog.Debug("openai_usage_sync.recheck_failed", "account_id", owner.ID)
				}
				return nil
			}
			target := usage.SnapshotTarget
			if usage.AccountID != "" && !strings.EqualFold(target.Workspace, usage.AccountID) ||
				usage.UserID != "" && target.User != "" && usage.UserID != target.User {
				return errUsageOwnerChanged
			}
			for _, id := range ids {
				target.AccountID = id
				if err := persistUsagePushSnapshot(callCtx, repo, target, usage); err != nil && ctx.Err() == nil {
					slog.Warn("openai_usage_sync.recheck_write_failed", "account_id", id)
				}
			}
			return nil
		})
	}
	return group.Wait()
}
