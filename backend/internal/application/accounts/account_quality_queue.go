package accounts

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/leaderlock"
)

// QualityProbeDue 只保存账号 ID 和下次复核时间。凭据、分组、题目都在执行时读取。
type QualityProbeDue struct {
	AccountID int64
	DueAt     time.Time
}

type QualityProbeQueue interface {
	Schedule(context.Context, []QualityProbeDue) error
	Due(context.Context, time.Time, int) ([]QualityProbeDue, error)
	Ack(context.Context, []QualityProbeDue) error
}

const qualityRecheckInterval = time.Minute

// 长冷却只在本地复核错过探测的账号，提前解除无需等原窗口或下一轮全量巡检。
func qualityRecheck(id int64, until, now time.Time) QualityProbeDue {
	if next := now.Add(qualityRecheckInterval); until.After(next) {
		until = next
	}
	return QualityProbeDue{AccountID: id, DueAt: until.UTC()}
}

// 凭据版本生成在事务提交前，不能用版本的时间戳推断答卷使用了哪一版凭据。
func qualityOAuthVersion(a *domain.Account) string {
	if v := a.GetCredentialAsInt64("_token_version"); a.IsOAuth() && v > 0 {
		return strconv.FormatInt(v, 10)
	}
	return ""
}

func qualityProbeVersionChanged(a *domain.Account) bool {
	version := qualityOAuthVersion(a)
	return version != "" && latestQualityEntry(a.Extra)["oauth_version"] != version
}

// 同一排期的重领与相邻轮次的合并共用凭据和策略判断。
func (s AccountQualitySettings) alreadyProbed(target *QualityProbeTarget, now, dueAt time.Time, trigger string) bool {
	a := &target.Account
	last := qualityAccountLastCheckedAt(a.Extra)
	if last == nil || (target.targeted && qualityProbeVersionChanged(a)) {
		return false
	}
	entry := latestQualityEntry(a.Extra)
	covered := target.targeted && !last.Before(dueAt)
	// 已完成的定点任务只等队列确认。自动恢复会改变策略指纹，不能因此重新发题。
	if covered && entry["targeted"] == true {
		return true
	}
	adjacent := now.Sub(*last) < qualityRecheckInterval &&
		(target.targeted || trigger == "scheduled" && entry["targeted"] == true)
	return (covered || adjacent) && entry["outcome"] != "error" && qualityStreakKey(a.Extra) == s.streakKey(target)
}

func (s *AccountQualityMonitoringService) scheduleRechecks(ctx context.Context, held []QualityProbeDue) {
	if s.probeQueue == nil || len(held) == 0 {
		return
	}
	if err := s.probeQueue.Schedule(ctx, held); err != nil {
		slog.Warn("quality_probe_defer_failed", "accounts", len(held), "error", err)
	}
}

// ScheduleNewAccountProbe 在账号创建或重新授权成功后排期，不在请求中发题。
func ScheduleNewAccountProbe(ctx context.Context, queue QualityProbeQueue, a *domain.Account) {
	now := time.Now().UTC()
	if queue == nil || !qualityProbeAccountActive(a, now) || a.ID <= 0 || a.IsCredentialShadow() || a.IsSyntheticUITest() || !qualityTextProbePlatformSupported(a.Platform) {
		return
	}
	// 同一授权的缓存同步重放，不重复发题，也不覆盖已排好的限流补测。
	if version := qualityOAuthVersion(a); version != "" && latestQualityEntry(a.Extra)["oauth_version"] == version {
		return
	}
	if err := queue.Schedule(ctx, []QualityProbeDue{{AccountID: a.ID, DueAt: now}}); err != nil {
		slog.Warn("quality_probe_enqueue_failed", "account_id", a.ID, "error", err)
	}
}

// 空队列只读一次 Redis。发现到期项后，在全量巡检的同一把锁内重新读取，避免跨 Worker 重测。
func (s *AccountQualityMonitoringService) runQueuedProbes() error {
	if s.probeQueue == nil || s.running.Load() {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.parentCtx, AccountQualityRunTimeout)
	defer cancel()
	if due, err := s.probeQueue.Due(ctx, time.Now(), 1); err != nil || len(due) == 0 {
		return err
	}
	if err := s.beginQualityRun(); err != nil {
		return nil
	}
	defer s.finishQualityRun()
	release, ok := leaderlock.TryAcquireSingletonLeaderLock(ctx, s.lockCache, s.db, accountQualityLeaderLockKey, s.instanceID, accountQualityLeaderLockTTL)
	if !ok {
		return nil
	}
	defer release()
	settings, err := s.GetSettings(ctx)
	if err != nil || !settings.Enabled {
		// 保留到期任务，重新开启后按最新配置处理。
		return err
	}
	now := time.Now().UTC()
	due, err := s.probeQueue.Due(ctx, now, max(32, settings.MaxConcurrent))
	if err != nil || len(due) == 0 {
		return err
	}
	if err := s.validateQualityGroups(ctx, settings); err != nil {
		return err
	}
	ids := make([]int64, len(due))
	byID := make(map[int64]time.Time, len(due))
	for i, item := range due {
		ids[i], byID[item.AccountID] = item.AccountID, item.DueAt
	}
	loaded, err := s.accountRepo.GetByIDs(ctx, ids)
	if err != nil {
		return err
	}
	accounts := make([]domain.Account, 0, len(loaded))
	for _, a := range loaded {
		accounts = append(accounts, *a)
	}
	ready, held := settings.planProbes(accounts, now, "targeted", byID)
	if len(held) > 0 {
		if err := s.probeQueue.Schedule(ctx, held); err != nil {
			return err
		}
	}
	// 每次只占用一个并发批次，其余账号保留在队列，给全量巡检让出执行机会。
	if len(ready) > settings.MaxConcurrent {
		for _, target := range ready[settings.MaxConcurrent:] {
			delete(byID, target.Account.ID)
		}
		ready = ready[:settings.MaxConcurrent]
		due = slices.DeleteFunc(due, func(item QualityProbeDue) bool {
			_, process := byID[item.AccountID]
			return !process
		})
	}
	if len(ready) > 0 {
		results := make([]appsettings.AccountInspectionAccountResult, len(ready))
		for i := range ready {
			results[i] = neutralAccountInspectionResult(&ready[i].Account, now)
		}
		if err := s.runQualityProbeQueue(ctx, ready, results, settings, nil); err != nil {
			return err
		}
	}
	return s.probeQueue.Ack(ctx, due)
}
