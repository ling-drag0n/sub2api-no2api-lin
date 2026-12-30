package authguard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/google/uuid"
)

func (s *Service) Start(workerEnabled bool) {
	if !workerEnabled {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.wg.Go(func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			s.tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (s *Service) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

func (s *Service) tick(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 35*time.Second)
	defer cancel()
	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	// 外部登录可持续数分钟；占用本地并发槽，不阻塞队列调度和定时巡检。
	for range max(0, min(cfg.Concurrency, cap(s.running))-len(s.running)) {
		s.running <- struct{}{}
		s.wg.Go(func() {
			defer func() { <-s.running }()
			jobCtx, cancelJob := context.WithTimeout(parent, 21*time.Minute)
			defer cancelJob()
			if err := s.runNext(jobCtx); err != nil && !errors.Is(err, ErrNotFound) &&
				!errors.Is(err, context.Canceled) && !errors.Is(err, ErrLeaseLost) {
				slog.Warn("authorization_guard.phase_failed")
			}
		})
	}
	if cfg.Enabled && cfg.InspectionEnabled && ctx.Err() == nil {
		s.inspectOne(ctx, cfg)
	}
}

func (s *Service) runNext(ctx context.Context) (returnErr error) {
	job, reg, err := s.store.Claim(ctx, uuid.NewString(), time.Now().UTC())
	if err != nil {
		return err
	}
	defer func() {
		// 中断的登录租约保留到授权截止时间。重启后转待处理，不重复发起
		// 结果未知的 POST；已提交账号的 sync 检查点则可以直接继续。
		if recover() != nil {
			slog.Error("authorization_guard.phase_panic", "job_id", job.ID)
			returnErr = fmt.Errorf("authorization guard phase interrupted")
		}
	}()
	// Complete commits the account credentials before cache publication. The
	// sync checkpoint is idempotent compensation and must remain runnable after
	// settings or registration versions advance.
	if job.Stage == "sync" {
		return s.synchronize(ctx, job)
	}
	if job.Kind == "automatic" {
		for _, reason := range []string{reg.LastReason, job.Trigger} {
			if RequiresManualAuthorization(reason) {
				return s.finish(ctx, job, "action_required", reason)
			}
		}
	}
	cfg, key, err := s.connection(ctx)
	if err != nil {
		return s.finish(ctx, job, "action_required", "service_not_ready")
	}
	if cfg.TrustVersion != job.ConfigVersion || reg.Revision != job.SecretVersion || !reg.Enabled ||
		job.Kind == "automatic" && (!cfg.AutoRecover || !reg.AutoRecover) {
		return s.finish(ctx, job, "superseded", "settings_changed")
	}
	if err := s.accounts.AuthorizeActor(ctx, reg.CreatorID); err != nil {
		return s.finish(ctx, job, "action_required", "actor_permission_changed")
	}
	if !time.Now().Before(job.Deadline) {
		return s.finish(ctx, job, "action_required", "deadline_exceeded")
	}
	if job.Stage != "authorize" {
		return s.finish(ctx, job, "action_required", "protocol_mismatch")
	}
	var login Login
	if err := s.open("login:"+reg.ID, reg.LoginCiphertext, &login); err != nil {
		return s.finish(ctx, job, "action_required", "encryption_unavailable")
	}
	profile, profileErr := NormalizeOAuthProfile(login.OAuthProfile)
	if profileErr != nil {
		return s.finish(ctx, job, "action_required", "protocol_mismatch")
	}
	var siwcOwner SIWCSessionOwner
	var siwcSession *SIWCSession
	var siwcAccount *domain.Account
	var siwcProxyID *int64
	if reg.AccountID != nil {
		siwcAccount, err = s.accounts.Get(ctx, *reg.AccountID)
		if err != nil || !SupportedAccount(siwcAccount) {
			return s.finish(ctx, job, "superseded", "unsupported_account")
		}
		profile, profileErr = ResolveOAuthProfile(login, siwcAccount)
		if profileErr != nil {
			return s.finish(ctx, job, "action_required", "protocol_mismatch")
		}
		login.OAuthProfile = profile
		// Existing accounts keep their own proxy assignment, including nil.
		siwcProxyID = siwcAccount.ProxyID
	} else {
		siwcProxyID = reg.Draft.ProxyID
	}
	if profile == OAuthProfileSIWC {
		siwcOwner = s.currentSIWCSessionOwner()
		if siwcOwner == nil {
			return s.finish(ctx, job, "action_required", "service_not_ready")
		}
		siwcSession, err = siwcOwner.StartSIWC(ctx, siwcProxyID, siwcAccount, siwcRegistrationID(reg.ID, siwcAccount))
		if err != nil || siwcSession == nil {
			return s.authorizationFailure(ctx, job, cfg, &ExternalError{Reason: "service_unavailable"})
		}
		login.SIWCSession = siwcSession
	}
	result, err := s.authorize(ctx, job, cfg, key, login)
	if err != nil {
		var external *ExternalError
		if errors.As(err, &external) && external.Challenge != nil {
			return s.saveChallenge(ctx, job, cfg, external)
		}
		return s.authorizationFailure(ctx, job, cfg, err)
	}
	if profile == OAuthProfileSIWC {
		if result.OAuthProfile != OAuthProfileSIWC || result.SessionID != siwcSession.SessionID ||
			strings.TrimSpace(result.CallbackURL) == "" {
			return s.finish(ctx, job, "action_required", "protocol_mismatch")
		}
		credentials, exchangeErr := siwcOwner.ExchangeSIWC(ctx, result.SessionID, result.CallbackURL, siwcProxyID)
		if exchangeErr != nil {
			return s.authorizationFailure(ctx, job, cfg, exchangeErr)
		}
		result.Credentials = credentials
		result.OAuthProfile = OAuthProfileSIWC
	}
	var expected *domain.Account
	if reg.AccountID != nil {
		expected, err = s.expectedAccount(ctx, job, reg)
		if err != nil {
			return s.finish(ctx, job, "superseded", "credentials_changed")
		}
	}
	account, err := candidate(login, expected, result)
	if err != nil {
		return s.finish(ctx, job, "action_required", Reason(err.Error()))
	}
	plan := CommitPlan{Expected: expected, Account: account}
	if reg.AccountID == nil {
		plan.Account, plan.Groups, err = s.accounts.PrepareCreate(ctx, reg.CreatorID, reg.Draft, account.Credentials)
		if err != nil {
			return s.finish(ctx, job, "action_required", "candidate_rejected")
		}
	}
	// 外部授权已完成；在同一任务里检查结果并提交，不再建立候选验证队列。
	committed, err := s.store.Complete(ctx, job, plan)
	if errors.Is(err, ErrSuperseded) || errors.Is(err, ErrConflict) {
		return s.finish(ctx, job, "superseded", "credentials_changed")
	}
	if err != nil {
		return s.reconcileCommitFailure(ctx, job, err)
	}
	// Complete already persisted this checkpoint atomically with the account.
	// A crash here resumes only cache publication, never another login.
	job.AccountID, job.Resumed, job.Stage = &committed.AccountID, committed.Resumed, "sync"
	job.BaselineCiphertext = ""
	return s.synchronize(ctx, job)
}

// A commit error can mean rollback or a lost success response. Inspect the
// durable job before deciding: sync resumes publication only; an uncommitted
// grant becomes an explicit storage failure, not a twenty-minute running job.
func (s *Service) reconcileCommitFailure(ctx context.Context, job Job, commitErr error) error {
	recoveryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	current, err := s.store.GetJob(recoveryCtx, job.ID)
	if err != nil {
		return commitErr
	}
	if current.Status != "running" || current.LeaseToken != job.LeaseToken {
		return ErrLeaseLost
	}
	switch current.Stage {
	case "sync":
		return s.synchronize(recoveryCtx, current)
	case "authorize":
		return s.finish(recoveryCtx, current, "action_required", "storage_unavailable")
	}
	return commitErr
}

// siwcRegistrationID scopes pending first-time and bound-account grants. A
// first-time grant has no account yet and must be reusable after an unknown
// code-exchange outcome. Once committed, the account's stored client_id is the
// source of truth and a separate namespace avoids conflicting with the old
// nil-account record under the same authguard registration.
func siwcRegistrationID(registrationID string, account *domain.Account) string {
	if account == nil {
		return "authguard:" + registrationID + ":new"
	}
	return fmt.Sprintf("authguard:%s:account:%d", registrationID, account.ID)
}

// 取消可能从另一实例提交；沿用数据库租约检查打断 HTTP，不建立额外消息系统。
func (s *Service) authorize(ctx context.Context, job Job, cfg StoredSettings, key string, login Login) (ExternalResult, error) {
	current, err := s.store.GetJob(ctx, job.ID)
	if err != nil {
		return ExternalResult{}, err
	}
	if current.Status != "running" || current.LeaseToken != job.LeaseToken {
		return ExternalResult{}, ErrLeaseLost
	}
	callCtx, cancel := context.WithDeadline(ctx, job.Deadline)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-callCtx.Done():
				return
			case <-ticker.C:
				checkCtx, stopCheck := context.WithTimeout(callCtx, 2*time.Second)
				current, err := s.store.GetJob(checkCtx, job.ID)
				stopCheck()
				if errors.Is(err, ErrNotFound) || err == nil &&
					(current.Status != "running" || current.LeaseToken != job.LeaseToken) {
					cancel()
					return
				}
			}
		}
	}()
	result, err := s.authorizer.Authorize(callCtx, cfg, key, login)
	cancel()
	<-stopped
	return result, err
}

func (s *Service) expectedAccount(ctx context.Context, job Job, reg Registration) (*domain.Account, error) {
	var expected domain.Account
	if err := s.open("baseline:"+job.ID, job.BaselineCiphertext, &expected); err != nil {
		return nil, err
	}
	current, err := s.accounts.Get(ctx, *reg.AccountID)
	if err != nil || !SupportedAccount(current) || expected.ID != current.ID ||
		encodeJSON(expected.Credentials) != encodeJSON(current.Credentials) ||
		!equalID(expected.ProxyID, current.ProxyID) ||
		!sameAuthorizationProxy(expected.Proxy, current.Proxy) ||
		encodeJSON(expected.EgressRoute()) != encodeJSON(current.EgressRoute()) {
		return nil, ErrSuperseded
	}
	if current.Status != domain.StatusActive && current.Status != domain.StatusError {
		return nil, ErrSuperseded
	}
	if current.AutoPauseOnExpired && current.ExpiresAt != nil && !current.ExpiresAt.After(time.Now()) {
		return nil, ErrSuperseded
	}
	if current.ProxyID != nil && (current.Proxy == nil || !current.Proxy.IsActive() || current.Proxy.IsExpired(time.Now())) {
		return nil, ErrSuperseded
	}
	// Database completion rechecks this snapshot before replacing credentials.
	return current, nil
}

func sameAuthorizationProxy(a, b *domain.Proxy) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.ID == b.ID && a.Protocol == b.Protocol && a.Host == b.Host &&
		a.Port == b.Port && a.Username == b.Username && a.Password == b.Password &&
		a.Status == b.Status && (a.ExpiresAt == nil && b.ExpiresAt == nil ||
		a.ExpiresAt != nil && b.ExpiresAt != nil && a.ExpiresAt.Equal(*b.ExpiresAt))
}

func (s *Service) synchronize(ctx context.Context, job Job) error {
	if job.AccountID == nil {
		return s.finish(ctx, job, "action_required", "storage_unavailable")
	}
	account, err := s.accounts.Get(ctx, *job.AccountID)
	if errors.Is(err, ErrNotFound) {
		return s.finish(ctx, job, "superseded", "unsupported_account")
	}
	if err == nil {
		err = s.accounts.AfterCommit(ctx, account)
	}
	if err != nil {
		job.Reason = "cache_sync_pending"
		job.NextRunAt = time.Now().Add(5 * time.Second)
		return s.store.SaveJob(ctx, job, job.Stage)
	}
	reason := "completed"
	if !account.Schedulable {
		reason = "manual_pause_preserved"
	}
	return s.finish(ctx, job, "succeeded", reason)
}

func (s *Service) authorizationFailure(ctx context.Context, job Job, cfg StoredSettings, err error) error {
	var external *ExternalError
	if errors.As(err, &external) {
		reason := Reason(external.Reason)
		if external.Retryable && job.Attempt < cfg.MaxAttempts {
			job.Attempt++
			job.Status, job.Reason = "retry_wait", reason
			job.NextRunAt = time.Now().Add(time.Duration(job.Attempt*job.Attempt) * 15 * time.Second)
			return s.store.SaveJob(ctx, job, job.Stage)
		}
		return s.finish(ctx, job, "action_required", reason)
	}
	// 断线或超时不代表外部没有完成登录。结果未知时停止，不盲重 POST。
	return s.finish(ctx, job, "action_required", "service_unavailable")
}

func (s *Service) finish(ctx context.Context, job Job, status, reason string) error {
	expectedStage := job.Stage
	job.Status, job.Stage, job.Reason = status, "done", Reason(reason)
	job.BaselineCiphertext = ""
	return s.store.SaveJob(ctx, job, expectedStage)
}
