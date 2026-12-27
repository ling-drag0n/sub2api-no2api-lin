package authguard

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/google/uuid"
)

// HandleAuthorizationFailure is a short, durable handoff. It never waits for an
// external login and never accepts raw response bodies as recovery evidence.
func (s *Service) HandleAuthorizationFailure(ctx context.Context, account *domain.Account, reason string) (bool, error) {
	if !SupportedAccount(account) {
		return false, nil
	}
	switch reason {
	case "authentication_failed", "token_revoked", "refresh_failed", "workspace_deactivated", "account_disabled":
	default:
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
	if !s.stableKey {
		now := time.Now().UTC()
		job := Job{
			ID: uuid.NewString(), RegistrationID: reg.ID, AccountID: reg.AccountID,
			Kind: "automatic", Trigger: reason, Status: "action_required", Stage: "done",
			Reason: reason, ConfigVersion: cfg.TrustVersion, SecretVersion: reg.Revision,
			Attempt: 1, NextRunAt: now, Deadline: now.Add(20 * time.Minute),
			CreatedAt: now, UpdatedAt: now,
		}
		return s.store.CaptureFailure(ctx, account, reason, job)
	}
	job, err := s.newJob(reg, cfg, "automatic", reason, account)
	if err != nil {
		return true, err
	}
	if !cfg.Enabled || !cfg.AutoRecover || !reg.AutoRecover ||
		reason == "workspace_deactivated" || reason == "account_disabled" {
		job.Status, job.Stage, job.Reason = "action_required", "done", reason
		job.BaselineCiphertext = ""
	}
	return s.store.CaptureFailure(ctx, account, reason, job)
}

func (s *Service) inspectOne(ctx context.Context, cfg StoredSettings) {
	now := time.Now().UTC()
	reg, err := s.store.ClaimInspection(ctx, now, now.Add(time.Duration(max(1, cfg.IntervalMinutes))*time.Minute))
	if err != nil {
		return
	}
	if err := s.inspectRegistration(ctx, reg); err != nil && !errors.Is(err, ErrConflict) {
		if errors.Is(err, ErrSuperseded) {
			return
		}
		slog.Warn("authorization_guard.inspection_failed", "registration_id", reg.ID)
	}
}

// 手动和定时检查共用探测、刷新失败交接与结果记录，不维护第二套失效规则。
func (s *Service) inspectRegistration(ctx context.Context, reg Registration) error {
	reason := "no_issue"
	var operationErr error
	if err := s.accounts.AuthorizeActor(ctx, reg.CreatorID); err != nil {
		reason = "actor_permission_changed"
	} else if reg.AccountID != nil {
		account, err := s.accounts.Get(ctx, *reg.AccountID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			reason = "inspection_failed"
			operationErr = err
		} else if errors.Is(err, ErrNotFound) || !SupportedAccount(account) {
			reason = "unsupported_account"
			if reg.Enabled {
				// An account that disappeared or changed type cannot recover through
				// this registration. Disable it once so the scheduler does not claim
				// the same stale row on every inspection interval.
				reg.Enabled = false
				reg.Revision++
				updated, disableErr := s.store.UpdateRegistration(ctx, reg, reg.Revision-1)
				if disableErr != nil {
					operationErr = disableErr
				} else {
					// RecordInspection must use the new revision after the terminal
					// disable, otherwise the repository correctly rejects the stale
					// observation update as a conflict.
					reg = updated
				}
			}
		} else {
			observed, inspectedReason, inspectErr := s.accounts.Inspect(ctx, account)
			reason = inspectedReason
			if inspectErr != nil {
				reason = "inspection_failed"
				operationErr = inspectErr
			} else if _, err := s.HandleAuthorizationFailure(ctx, observed, reason); err != nil {
				reason = "inspection_failed"
				operationErr = err
			}
		}
	}
	// 探测超时后仍给结果落库一个短窗口，失败才能按短间隔重检。
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.RecordInspection(recordCtx, reg.ID, reg.Revision, time.Now().UTC(), Reason(reason)); operationErr == nil {
		operationErr = err
	}
	return operationErr
}

// InspectNow probes one explicitly selected registration. It is independent of
// periodic inspection settings, but uses the same classifier and failure budget.
func (s *Service) InspectNow(ctx context.Context, id string) error {
	_, _, err := s.connection(ctx)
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
	return s.inspectRegistration(ctx, reg)
}
