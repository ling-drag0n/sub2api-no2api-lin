package authguard

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// RequiresManualAuthorization 标识账号已无法通过重新授权恢复的终态。
func RequiresManualAuthorization(reason string) bool {
	return reason == "account_disabled" || reason == "workspace_deactivated"
}

// HandleAuthorizationFailure is a short, durable handoff. It never waits for an
// external login and never accepts raw response bodies as recovery evidence.
func (s *Service) HandleAuthorizationFailure(ctx context.Context, account *domain.Account, reason string) (bool, error) {
	// 令牌撤销只代表旧凭据失效，仍可使用已保存的登录资料重新授权。
	recoverable := reason == "authentication_failed" || reason == "refresh_failed" || reason == "token_revoked"
	if !SupportedAccount(account) || (!recoverable && !RequiresManualAuthorization(reason)) {
		return false, nil
	}
	cfg, loadErr := s.store.LoadSettings(ctx)
	if loadErr != nil {
		return false, loadErr
	}
	reg, err := s.store.GetRegistrationByAccount(ctx, account.ID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// An explicitly disabled registration leaves the legacy cleanup policy in
	// charge. A globally disabled service still owns enabled registrations:
	// persist an action_required handoff so the account is paused and retained.
	if !reg.Enabled {
		return false, nil
	}
	// 只为实际要执行的恢复任务保存凭据快照。
	var baseline *domain.Account
	if recoverable && s.stableKey && cfg.Enabled && cfg.AutoRecover && reg.AutoRecover {
		baseline = account
	}
	job, err := s.newJob(reg, cfg, "automatic", reason, baseline)
	if err != nil {
		return true, err
	}
	if baseline == nil {
		job.Status, job.Stage, job.Reason = "action_required", "done", reason
	}
	return s.store.CaptureFailure(ctx, account, reason, job)
}

func (s *Service) inspectOne(ctx context.Context, cfg StoredSettings) {
	now := time.Now().UTC()
	interval := time.Duration(max(1, cfg.IntervalMinutes)) * time.Minute
	reg, err := s.store.ClaimInspection(ctx, now, now.Add(interval))
	if err != nil {
		return
	}
	if err := s.inspectRegistration(ctx, reg, interval); err != nil && !errors.Is(err, ErrConflict) && !errors.Is(err, ErrSuperseded) {
		slog.Warn("authorization_guard.inspection_failed", "registration_id", reg.ID)
	}
}

// 手动和定时检查共用探测、刷新失败交接与结果记录，不维护第二套失效规则。
func (s *Service) inspectRegistration(ctx context.Context, reg Registration, interval time.Duration) error {
	reason := "no_issue"
	var operationErr error
	var retryAfter time.Duration
	if err := s.accounts.AuthorizeActor(ctx, reg.CreatorID); err != nil {
		reason = "actor_permission_changed"
	} else if reg.AccountID != nil {
		account, err := s.accounts.Get(ctx, *reg.AccountID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			reason = "inspection_failed"
			operationErr = err
		} else if errors.Is(err, ErrNotFound) || !SupportedAccount(account) {
			reason = "unsupported_account"
			reg.Enabled = false
			reg.Revision++
			reg, err = s.store.UpdateRegistration(ctx, reg, reg.Revision-1)
			if err != nil {
				return err
			}
		} else {
			observed, inspectedReason, delay, inspectErr := s.accounts.Inspect(ctx, account)
			reason, retryAfter = inspectedReason, delay
			// 未发出探测或账号已被接管，保留原检查结果和时间。
			if reason == "manual_pause_preserved" || errors.Is(inspectErr, domain.ErrAccountPauseSuperseded) {
				return nil
			}
			if inspectErr != nil {
				reason = "inspection_failed"
				operationErr = inspectErr
			} else if handled, err := s.HandleAuthorizationFailure(ctx, observed, reason); err != nil {
				reason = "inspection_failed"
				operationErr = err
			} else if handled {
				// 停调和原因已在凭据校验事务中处理，旧凭据的结果也在该事务中丢弃。
				return nil
			}
		}
	}
	// 探测超时后仍给结果落库一个短窗口。
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if reason == "inspection_failed" {
		interval = max(inspectionBackoff(reg), retryAfter)
	}
	checked := time.Now().UTC()
	if err := s.store.RecordInspection(recordCtx, reg, checked, checked.Add(interval), reason); operationErr == nil {
		operationErr = err
	}
	return operationErr
}

// 用上次实际安排的等待时间递进，排队延迟不计入失败次数。
func inspectionBackoff(reg Registration) time.Duration {
	if reg.LastReason != "inspection_failed" || reg.LastCheckedAt == nil {
		return time.Minute
	}
	previous := reg.NextInspectionAt.Sub(*reg.LastCheckedAt)
	for _, minutes := range []time.Duration{5, 15, 30} {
		if delay := minutes * time.Minute; previous < delay {
			return delay
		}
	}
	return time.Hour
}

// InspectNow probes one explicitly selected registration. It is independent of
// periodic inspection settings, but uses the same classifier and failure budget.
func (s *Service) InspectNow(ctx context.Context, id string) error {
	cfg, _, err := s.connection(ctx)
	if err != nil {
		return err
	}
	reg, err := s.store.GetRegistration(ctx, id)
	if err != nil {
		return err
	}
	if !reg.Enabled || reg.AccountID == nil {
		return ErrDisabled
	}
	return s.inspectRegistration(ctx, reg, time.Duration(max(1, cfg.IntervalMinutes))*time.Minute)
}
