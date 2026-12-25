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
type usageRecheckBatch map[*domain.Account][]*domain.Account

const usageIdleRefreshInterval = 30 * time.Minute

func usageGrantTime(a *domain.Account) time.Time {
	if ms := a.GetCredentialAsInt64("_oauth_granted_at"); ms > a.CreatedAt.UnixMilli() && ms > 0 {
		return time.UnixMilli(ms)
	}
	return a.CreatedAt
}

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
	stamp, _ := extra["codex_usage_updated_at"].(string)
	observed, _ := gatewayprotocol.ParseTime(stamp)
	if observed.Before(usageGrantTime(a)) || !observed.IsZero() && now.Sub(observed) >= usageIdleRefreshInterval {
		return true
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
		return observed.Before(*reset)
	}
	return false
}

// 冷却不推迟这段时间内新到期的窗口。
func usageRecheckBoundaryCrossed(targets []*domain.Account, last, now time.Time) bool {
	crossed := func(at time.Time) bool { return at.After(last) && !at.After(now) }
	for _, a := range targets {
		if reset := a.RateLimitResetAt; reset != nil && crossed(*reset) {
			return true
		}
		for _, window := range []string{"5h", "7d"} {
			if reset, ok := gatewayprotocol.OpenAICodexWindowResetAt(a.Extra, window); ok && crossed(reset) {
				return true
			}
		}
	}
	return false
}

type usageRecheckAttempt struct {
	at      time.Time
	grantAt time.Time
}

func (s *OpenAIUsageSyncService) recheckUsage(ctx context.Context, due usageRecheckBatch, lastAttempt map[int64]usageRecheckAttempt) error {
	repo, ok := s.quota.accountRepo.(gatewayprotocol.OpenAIUsageSnapshotRepository)
	if !ok {
		return nil
	}
	now := time.Now()
	maps.DeleteFunc(lastAttempt, func(_ int64, attempt usageRecheckAttempt) bool {
		return now.Sub(attempt.at) >= s.opts.retryMax
	})
	var group errgroup.Group
	group.SetLimit(4)
	for owner, targets := range due {
		if ctx.Err() != nil {
			break
		}
		// 上一批可能在重授权之后才排到旧账号，冷却必须跟随那一批实际使用的授权。
		now := time.Now()
		currentGrant := usageGrantTime(owner)
		if attempt, cooling := lastAttempt[owner.ID]; cooling &&
			now.Sub(attempt.at) < s.opts.retryMax && currentGrant.Equal(attempt.grantAt) &&
			!usageRecheckBoundaryCrossed(targets, attempt.at, now) {
			continue
		}
		lastAttempt[owner.ID] = usageRecheckAttempt{at: now, grantAt: currentGrant}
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
			for _, a := range targets {
				target.AccountID = a.ID
				if err := persistUsagePushSnapshot(callCtx, repo, target, usage); err != nil && ctx.Err() == nil {
					slog.Warn("openai_usage_sync.recheck_write_failed", "account_id", a.ID)
				}
			}
			return nil
		})
	}
	return group.Wait()
}
