package accounts

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"golang.org/x/sync/errgroup"
)

// 恢复必须比较探测时的持证身份和停调来源，通用的开关写入不能代替此条件更新。
type AccountInspectionRecoveryRepository interface {
	ResumeAccountAfterInspection(context.Context, *domain.Account, time.Time) (bool, error)
}

func (s *AccountInspectionService) recoverInspectionAccounts(ctx context.Context, accounts []domain.Account, results []appsettings.AccountInspectionAccountResult, settings AccountInspectionSettings) {
	if s.recoveryRepo == nil || s.recoveryProbe == nil {
		return
	}
	var group errgroup.Group
	group.SetLimit(4)
	for i := range accounts {
		account, result := &accounts[i], &results[i]
		if ctx.Err() != nil {
			break
		}
		// 只复核巡检自己的停调。无流量不会直接恢复，仍有健康问题也不提前放行。
		if !account.InspectionAutoPaused() || !qualityProbeAccountActive(account, time.Now()) ||
			result.Status == "unknown" || (result.Status != "healthy" && !onlyReportedPerformance(result, settings.Performance)) {
			continue
		}
		result.Action = appsettings.AccountInspectionActionAlreadyDisabled
		requested, mapped, ok := qualityTextProbeModel(account, "")
		if !ok || !qualityProbeCooldown(ctx, account, requested, time.Now()).IsZero() {
			continue
		}
		group.Go(func() error {
			// 复用已有文本测试和冷却检查，不判题、不推进质量巡检的计数。
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			defer cancel()
			// 首字和完整完成分开约束，持续输出的正常长响应不按总耗时误判。
			firstOutputCtx, firstOutputCancel := context.WithCancelCause(probeCtx)
			firstOutputTimer := time.AfterFunc(time.Duration(settings.TTFTThresholdMs)*time.Millisecond, func() { firstOutputCancel(context.DeadlineExceeded) })
			defer firstOutputTimer.Stop()
			defer firstOutputCancel(nil)
			probeCtx = context.WithValue(firstOutputCtx, qualityFirstOutputTimerKey{}, firstOutputTimer)
			target := &QualityProbeTarget{Account: *account, RequestedModel: requested, MappedModel: mapped}
			probeCtx = context.WithValue(probeCtx, qualityProbeTargetKey{}, target)
			probe, err := s.recoveryProbe.RunQualityTestBackground(probeCtx, account.ID, requested, "Reply with OK.", "default")
			if errors.Is(err, errQualityProbeDeferred) {
				return nil
			}
			if err != nil || probe == nil || probe.Status != "success" || strings.TrimSpace(probe.ResponseText) == "" {
				result.Status = "unknown"
				result.Action = appsettings.AccountInspectionActionReported
				result.Reasons = append(result.Reasons, "recovery_probe_failed")
				return nil
			}
			if probeCtx.Err() != nil {
				return nil
			}
			// 探测期间撤销自动处理或改变阈值后，按下一轮的新策略重新判断。
			current, err := s.GetSettings(probeCtx)
			if err != nil || !reflect.DeepEqual(current, settings) {
				return nil
			}
			enabled, err := s.recoveryRepo.ResumeAccountAfterInspection(probeCtx, account, time.Now().UTC())
			if err != nil {
				result.Action = appsettings.AccountInspectionActionError
				return nil
			}
			if enabled {
				result.Schedulable = true
				result.Action = appsettings.AccountInspectionActionEnabled
			}
			return nil
		})
	}
	_ = group.Wait()
}
