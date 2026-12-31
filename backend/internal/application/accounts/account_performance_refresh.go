package accounts

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

type performanceCandidateReader interface {
	ListOpenAIPerformanceCandidates(context.Context, int64, int) ([]domain.Account, error)
}

// 各网关进程单独维护只读评分，绝不在选号路径发起 SQL，也不在此执行巡检写操作。
func (s *AccountInspectionService) performanceScoreLoop() {
	defer s.wg.Done()
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		ctx, cancel := context.WithTimeout(s.parentCtx, 25*time.Second)
		err := s.refreshPerformanceScores(ctx)
		cancel()
		if err != nil && s.parentCtx.Err() == nil {
			slog.Warn("account_performance_refresh_failed", "error", err)
		}
		select {
		case <-s.parentCtx.Done():
			return
		case <-s.performanceWake:
		case <-ticker.C:
		}
	}
}

func (s *AccountInspectionService) refreshPerformanceScores(ctx context.Context) error {
	settings, err := s.GetSettings(ctx)
	if err != nil || !settings.Performance.SchedulingEnabled {
		gatewayprotocol.ClearAccountPerformanceScores()
		return err
	}
	if s.usageService == nil {
		return ErrAccountInspectionUnavailable
	}
	reader, ok := s.usageService.usageLogRepo.(performanceCandidateReader)
	if !ok {
		return errors.New("performance candidate reader unavailable")
	}
	now := time.Now().UTC()
	var scores gatewayprotocol.AccountPerformanceScoreBuilder
	var after int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		accounts, err := reader.ListOpenAIPerformanceCandidates(ctx, after, performanceBatchSize)
		if err != nil {
			return err
		}
		if len(accounts) == 0 {
			break
		}
		last := accounts[len(accounts)-1].ID
		if last <= after {
			return errors.New("performance candidate cursor did not advance")
		}
		evidence, err := s.performanceEvidence(ctx, accounts, settings.Performance.WindowMinutes, now)
		if err != nil {
			// 失败不延长快照寿命；旧增量在 90 秒内自行失效。
			return err
		}
		scores.AddPage(*settings.Performance, evidence, now)
		if len(accounts) < performanceBatchSize {
			break
		}
		after = last
	}
	s.performanceMu.Lock()
	defer s.performanceMu.Unlock()
	current, err := s.GetSettings(ctx)
	if err != nil || ctx.Err() != nil {
		gatewayprotocol.ClearAccountPerformanceScores()
		return errors.Join(err, ctx.Err())
	}
	if !reflect.DeepEqual(settings.Performance, current.Performance) {
		gatewayprotocol.ClearAccountPerformanceScores()
		return errors.New("performance policy changed during score refresh")
	}
	scores.Publish()
	return nil
}
