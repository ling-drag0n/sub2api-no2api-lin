package authguard

import (
	"context"
	"log/slog"
	"time"
)

// 保存原连接快照，设置变化后取消仍使用原服务及原 Key，而不是新地址。
type challengeSession struct {
	Challenge     ExternalChallenge `json:"challenge"`
	EndpointURL   string            `json:"endpoint_url"`
	AllowPrivate  bool              `json:"allow_private"`
	KeyCiphertext string            `json:"key_ciphertext"`
}

func (s *Service) saveChallenge(ctx context.Context, job Job, cfg StoredSettings, external *ExternalError) error {
	session := challengeSession{
		Challenge: *external.Challenge, EndpointURL: cfg.EndpointURL,
		AllowPrivate: cfg.AllowPrivate, KeyCiphertext: cfg.KeyCiphertext,
	}
	ciphertext, err := s.seal("challenge:"+job.ID, session)
	if err != nil {
		cleanupCtx, stopCleanup := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stopCleanup()
		_ = s.cancelSession(cleanupCtx, session)
		return s.finish(ctx, job, "action_required", "encryption_unavailable")
	}
	job.Status, job.Stage, job.Reason = "action_required", "done", Reason(external.Reason)
	job.BaselineCiphertext, job.ChallengeCiphertext = "", ciphertext
	// 即使取消恰好先提交，也保留迟到的挑战句柄，随后清理远端而不复活本地任务。
	recordCtx, stopRecord := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stopRecord()
	saved, err := s.store.SaveChallenge(recordCtx, job)
	if err != nil {
		// 未能持久化的挑战不留在外部继续等待；不重新发起登录。
		cleanupCtx, stopCleanup := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stopCleanup()
		_ = s.cancelSession(cleanupCtx, session)
		return err
	}
	if saved.Status == "cancelled" || saved.Status == "superseded" {
		_, err = s.Cancel(recordCtx, saved.ID)
	}
	return err
}

func (s *Service) cancelChallenge(ctx context.Context, job Job) (Job, error) {
	var session challengeSession
	if err := s.open("challenge:"+job.ID, job.ChallengeCiphertext, &session); err != nil {
		return job, nil // 句柄继续保留，页面明确显示外部取消尚待确认。
	}
	if err := s.cancelSession(ctx, session); err != nil {
		slog.Warn("authorization_guard.external_cancel_pending", "job_id", job.ID)
		return job, nil
	}
	return s.store.ClearChallenge(ctx, job.ID, job.ChallengeCiphertext)
}

func (s *Service) cancelSession(ctx context.Context, session challengeSession) error {
	// 远端挑战到期后已不具备继续授权资格，不因原 Key 被撤销而永久占位。
	if !session.Challenge.ExpiresAt.After(time.Now()) {
		return nil
	}
	var key string
	if err := s.open("service-key", session.KeyCiphertext, &key); err != nil {
		return err
	}
	cancelCtx, stopCancel := context.WithTimeout(ctx, 5*time.Second)
	defer stopCancel()
	return s.authorizer.Cancel(cancelCtx, StoredSettings{
		Settings: Settings{EndpointURL: session.EndpointURL, AllowPrivate: session.AllowPrivate},
	}, key, session.Challenge.ID)
}
