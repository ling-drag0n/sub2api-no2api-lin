package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
)

func (r *authorizationGuardStore) CaptureFailure(
	ctx context.Context,
	account *domain.Account,
	reason string,
	job authguard.Job,
) (bool, error) {
	if account == nil || account.ID <= 0 {
		return false, nil
	}
	reason = authguard.Reason(reason)
	if reason == "authorization_failed" {
		return false, nil
	}
	credentials, err := accountCredentialsJSON(account)
	if err != nil {
		return false, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.rollback()

	if err := lockAuthorizationGuardAccount(tx.ctx, tx.sql, &account.ID); err != nil {
		if errors.Is(err, authguard.ErrSuperseded) {
			return true, nil
		}
		return false, err
	}

	var (
		status, errorMessage string
		schedulable          bool
		currentProxy         sql.NullInt64
	)
	err = scanSingleRow(tx.ctx, tx.sql, `
		SELECT status, schedulable, COALESCE(error_message,''), proxy_id
		  FROM accounts
		 WHERE id=$1 AND deleted_at IS NULL
		   AND platform='openai' AND type='oauth'
		   AND credentials=$2::jsonb
		FOR UPDATE
	`, []any{account.ID, credentials}, &status, &schedulable, &errorMessage, &currentProxy)
	if errors.Is(err, sql.ErrNoRows) {
		var registered bool
		if existsErr := scanSingleRow(tx.ctx, tx.sql, `
			SELECT EXISTS (
				SELECT 1
				  FROM external_authorization_registrations
				 WHERE account_id=$1
			)
		`, []any{account.ID}, &registered); existsErr != nil {
			return false, existsErr
		}
		if registered {
			// The credential snapshot is stale, but this account is still
			// owned by an enabled registration. Claim the notification so the
			// legacy OAuth-401 cleanup cannot delete the replacement account.
			return true, nil
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if status != domain.StatusActive && status != domain.StatusError {
		// The registration still owns this account. A stale upstream failure
		// must not fall through to the legacy OAuth-401 delete path after an
		// administrator has already changed the account state.
		return true, nil
	}
	if !sameNullableInt(currentProxy, account.ProxyID) {
		return true, nil
	}
	routeMatches, err := accountRouteMatches(tx.ctx, tx.sql, account)
	if err != nil {
		return false, err
	}
	if !routeMatches {
		return true, nil
	}
	reg, err := scanRegistration(tx.ctx, tx.sql, job.RegistrationID, true)
	if err != nil {
		return false, translateAuthGuardNotFound(err)
	}
	if reg.AccountID == nil || *reg.AccountID != account.ID || !reg.Enabled {
		return true, nil
	}

	guardPaused := !schedulable && status == domain.StatusError &&
		reg.PauseVersion != nil && *reg.PauseVersion == reg.ScheduleVersion &&
		strings.HasPrefix(errorMessage, "authorization_guard:")
	requiresManual := authguard.RequiresManualAuthorization(reason)
	// 已停调的账号只接受新的终态原因，迟到的刷新错误不能重开登录任务。
	if !schedulable && authguard.RequiresManualAuthorization(reg.LastReason) &&
		(reason == reg.LastReason || !requiresManual) {
		return true, nil
	}
	if guardPaused && !requiresManual {
		previous, err := latestJob(tx.ctx, tx.sql, reg.ID)
		if err != nil {
			return false, err
		}
		// 同一次暂停已经结束自动尝试，巡检或迟到的 401 只保留待处理状态。
		// 显式重试直接走 Queue；修改登录资料或外部连接后可开始新一轮。
		if previous.SecretVersion == reg.Revision && previous.ConfigVersion == job.ConfigVersion &&
			(previous.Status == "action_required" || previous.Status == "cancelled" || previous.Status == "superseded") {
			return true, tx.commit()
		}
	}
	guardOwned := schedulable || guardPaused
	if guardOwned {
		_, err = tx.sql.ExecContext(tx.ctx, `
			UPDATE accounts
			   SET status='error', schedulable=FALSE,
			       error_message=$1, updated_at=NOW()
			 WHERE id=$2 AND deleted_at IS NULL
		`, "authorization_guard:"+reason, account.ID)
		if err != nil {
			return false, err
		}
		if err := appendAuthorizationGuardOutbox(tx.ctx, tx.sql, account.ID); err != nil {
			return false, err
		}
	}
	// 账号触发器已推进 schedule_version。记录所有登记的原因，只接管守护自己的停调。
	if _, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_registrations
		   SET pause_version=CASE WHEN $1 THEN schedule_version END,
		       last_reason=$3, last_checked_at=NOW(), updated_at=NOW()
		 WHERE id=$2
	`, guardOwned, reg.ID, reason); err != nil {
		return false, err
	}
	if active, err := activeJobExists(tx.ctx, tx.sql, reg.ID, job.ID); err != nil {
		return false, err
	} else if active {
		// An existing import/manual/recovery job suppresses duplicate work, not
		// the failure pause. Commit the pause before acknowledging the handoff.
		if err := tx.commit(); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := insertJob(tx.ctx, tx.sql, reg, job); err != nil {
		return false, err
	}
	if err := tx.commit(); err != nil {
		return false, err
	}
	return true, nil
}

func activeJobExists(ctx context.Context, q sqlQueryer, registrationID, excludeID string) (bool, error) {
	var exists bool
	err := scanSingleRow(ctx, q, `
		SELECT EXISTS (
			SELECT 1 FROM external_authorization_jobs
			 WHERE registration_id=$1
			   AND (status IN ('queued','running','retry_wait') OR challenge_ciphertext <> '')
			   AND ($2='' OR id<>$2)
		)
	`, []any{registrationID, excludeID}, &exists)
	return exists, err
}

// 只识别本地写入的凭据错误，不能凭上游正文中的 401 清掉封禁、额度或工作区异常。
func isOAuthCredentialError(message string) bool {
	prefix, reason, ok := strings.Cut(message, ":")
	if !ok {
		return false
	}
	switch prefix {
	case "authorization_guard":
		return reason == "token_revoked" || reason == "authentication_failed" || reason == "refresh_failed"
	case "Token revoked (401)", "Unauthorized (401)", "Authentication failed (401)",
		"Chat Completions authentication failed (401)", "OAuth 401 (no refresh_token)":
		return true
	}
	return false
}

func (r *authorizationGuardStore) Complete(
	ctx context.Context,
	job authguard.Job,
	plan authguard.CommitPlan,
) (authguard.CommitResult, error) {
	if plan.Account == nil || plan.Account.Platform != domain.PlatformOpenAI ||
		plan.Account.Type != domain.AccountTypeOAuth || plan.Account.ID < 0 {
		return authguard.CommitResult{}, authguard.ErrSuperseded
	}
	if expires := plan.Account.GetOpenAITokenExpiresAt(); expires != nil && !expires.After(time.Now()) {
		return authguard.CommitResult{}, authguard.ErrSuperseded
	}
	credentials, err := accountCredentialsJSON(plan.Account)
	if err != nil {
		return authguard.CommitResult{}, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.CommitResult{}, err
	}
	defer tx.rollback()

	reg, err := scanRegistration(tx.ctx, tx.sql, job.RegistrationID, false)
	if err != nil {
		return authguard.CommitResult{}, translateAuthGuardNotFound(err)
	}
	// Actor and proxy owners lock before the account; proxy expiry/reassignment
	// follows this same order elsewhere in the repository.
	if err := lockAuthorizationGuardActor(tx.ctx, tx.sql, reg.CreatorID); err != nil {
		return authguard.CommitResult{}, err
	}
	probeAccount := plan.Expected
	if probeAccount == nil {
		probeAccount = plan.Account
	}
	if err := lockAuthorizationGuardProxy(tx.ctx, tx.sql, probeAccount); err != nil {
		return authguard.CommitResult{}, err
	}
	if err := lockAuthorizationGuardAccount(tx.ctx, tx.sql, reg.AccountID); err != nil {
		return authguard.CommitResult{}, err
	}
	reg, err = scanRegistration(tx.ctx, tx.sql, job.RegistrationID, true)
	if err != nil {
		return authguard.CommitResult{}, translateAuthGuardNotFound(err)
	}
	storedJob, err := scanJob(tx.ctx, tx.sql, job.ID, true)
	if err != nil {
		return authguard.CommitResult{}, translateAuthGuardNotFound(err)
	}
	if storedJob.LeaseToken != job.LeaseToken || storedJob.ConfigVersion != job.ConfigVersion ||
		storedJob.SecretVersion != job.SecretVersion || storedJob.Stage != "authorize" ||
		storedJob.Status != "running" || storedJob.LeaseUntil == nil ||
		!storedJob.LeaseUntil.After(time.Now()) || !storedJob.Deadline.After(time.Now()) {
		return authguard.CommitResult{}, authguard.ErrLeaseLost
	}
	trustVersion, err := currentSettingsTrustVersion(tx.ctx, tx.sql)
	if err != nil {
		return authguard.CommitResult{}, err
	}
	// 登录期间可能刚收到账号封禁或工作区停用通知，提交时以锁内的最新登记为准。
	if trustVersion != job.ConfigVersion || reg.Revision != job.SecretVersion || !reg.Enabled ||
		(storedJob.Kind == "automatic" && authguard.RequiresManualAuthorization(reg.LastReason)) {
		return authguard.CommitResult{}, authguard.ErrSuperseded
	}

	resumed := false
	var accountID int64
	if reg.AccountID != nil {
		accountID = *reg.AccountID
		if plan.Expected == nil || plan.Expected.ID != accountID {
			return authguard.CommitResult{}, authguard.ErrSuperseded
		}
		expectedCredentials, err := accountCredentialsJSON(plan.Expected)
		if err != nil {
			return authguard.CommitResult{}, err
		}
		var (
			status, errorMessage string
			schedulable          bool
		)
		// Account, registration and job are already locked. Read the current
		// account once, applying the credential and lifecycle predicates here.
		if err := scanSingleRow(tx.ctx, tx.sql, `
			SELECT status, schedulable, COALESCE(error_message,'')
			  FROM accounts
			 WHERE id=$1 AND deleted_at IS NULL
			   AND platform='openai' AND type='oauth'
			   AND parent_account_id IS NULL
			   AND status IN ('active','error')
			   AND (NOT auto_pause_on_expired OR expires_at IS NULL OR expires_at > NOW())
			   AND credentials=$2::jsonb
		`, []any{accountID, expectedCredentials}, &status, &schedulable, &errorMessage); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return authguard.CommitResult{}, authguard.ErrSuperseded
			}
			return authguard.CommitResult{}, err
		}
		routeMatches, err := accountRouteMatches(tx.ctx, tx.sql, plan.Expected)
		if err != nil {
			return authguard.CommitResult{}, err
		}
		if !routeMatches {
			return authguard.CommitResult{}, authguard.ErrSuperseded
		}
		// 新授权解决旧凭据错误；只有守护仍持有本次暂停时才同时恢复调度。
		if status == domain.StatusError && isOAuthCredentialError(errorMessage) {
			if !plan.Expected.OAuthTokensChanged(plan.Account.Credentials) {
				return authguard.CommitResult{}, authguard.ErrSuperseded
			}
			resumed = !schedulable && reg.PauseVersion != nil && *reg.PauseVersion == reg.ScheduleVersion &&
				strings.HasPrefix(errorMessage, "authorization_guard:")
			_, err = tx.sql.ExecContext(tx.ctx, `
				UPDATE accounts
				   SET credentials=$1::jsonb, status='active',
				       schedulable=schedulable OR $3, error_message=NULL,
				       temp_unschedulable_until=CASE
				         WHEN temp_unschedulable_reason LIKE 'token refresh retry exhausted:%'
				           OR temp_unschedulable_reason LIKE 'OAuth 401:%'
				           OR temp_unschedulable_reason LIKE 'authorization_guard:%'
				         THEN NULL ELSE temp_unschedulable_until END,
				       temp_unschedulable_reason=CASE
				         WHEN temp_unschedulable_reason LIKE 'token refresh retry exhausted:%'
				           OR temp_unschedulable_reason LIKE 'OAuth 401:%'
				           OR temp_unschedulable_reason LIKE 'authorization_guard:%'
				         THEN NULL ELSE temp_unschedulable_reason END,
				       updated_at=NOW()
				 WHERE id=$2 AND deleted_at IS NULL
			`, credentials, accountID, resumed)
		} else {
			_, err = tx.sql.ExecContext(tx.ctx, `
				UPDATE accounts
				   SET credentials=$1::jsonb, updated_at=NOW()
				 WHERE id=$2 AND deleted_at IS NULL
			`, credentials, accountID)
		}
		if err != nil {
			return authguard.CommitResult{}, err
		}
		if err := appendAuthorizationGuardOutbox(tx.ctx, tx.sql, accountID); err != nil {
			return authguard.CommitResult{}, err
		}
	} else {
		if r.duplicate == nil {
			return authguard.CommitResult{}, fmt.Errorf("authguard: account duplicate writer unavailable")
		}
		if plan.Account.AutoPauseOnExpired && plan.Account.ExpiresAt != nil && !plan.Account.ExpiresAt.After(time.Now()) {
			return authguard.CommitResult{}, authguard.ErrSuperseded
		}
		for _, group := range plan.Groups {
			var id int64
			if err := scanSingleRow(tx.ctx, tx.sql,
				`SELECT id FROM groups WHERE id=$1 AND status='active' AND deleted_at IS NULL FOR SHARE`,
				[]any{group.GroupID}, &id); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return authguard.CommitResult{}, authguard.ErrSuperseded
				}
				return authguard.CommitResult{}, err
			}
		}
		// Account creation and group bindings reuse the ordinary repository
		// implementation in this transaction, including the scheduler outbox.
		if err := r.duplicate.CreateWithAccountGroups(tx.ctx, plan.Account, plan.Groups); err != nil {
			return authguard.CommitResult{}, err
		}
		accountID = plan.Account.ID
	}

	if _, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_registrations
		   SET account_id=$1, revision=revision+1, pause_version=NULL,
		       last_reason='', updated_at=NOW()
		 WHERE id=$2 AND revision=$3
	`, accountID, reg.ID, reg.Revision); err != nil {
		return authguard.CommitResult{}, err
	}
	checkpoint, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_jobs
		   SET account_id=$1, stage='sync', status='running', resumed=$2,
		       baseline_ciphertext='', reason='',
		       updated_at=NOW()
		 WHERE id=$3 AND lease_token=$4 AND config_version=$5 AND secret_version=$6
		   AND status='running' AND stage='authorize'
		   AND lease_until > clock_timestamp() AND deadline > clock_timestamp()
	`, accountID, resumed, job.ID, job.LeaseToken, job.ConfigVersion, job.SecretVersion)
	if err != nil {
		return authguard.CommitResult{}, err
	}
	affected, err := checkpoint.RowsAffected()
	if err != nil {
		return authguard.CommitResult{}, err
	}
	if affected != 1 {
		return authguard.CommitResult{}, authguard.ErrLeaseLost
	}
	if err := tx.commit(); err != nil {
		return authguard.CommitResult{}, err
	}
	return authguard.CommitResult{AccountID: accountID, Resumed: resumed}, nil
}

func (r *authorizationGuardStore) ClaimInspection(
	ctx context.Context,
	now time.Time,
	next time.Time,
) (authguard.Registration, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Registration{}, err
	}
	defer tx.rollback()
	// 缺失或软删除的账号仍领取一次，以便停用登记。只锁登记，保持账号写入的锁顺序。
	reg, err := scanRegistrationQuery(tx.ctx, tx.sql, `
		SELECT `+authGuardRegistrationColumns+`
		  FROM external_authorization_registrations r
		 WHERE r.enabled AND r.account_id IS NOT NULL AND r.next_inspection_at <= $1
		   AND NOT EXISTS (
		       SELECT 1 FROM accounts a
		        WHERE a.id=r.account_id AND a.deleted_at IS NULL
		          AND (a.status <> 'active' OR NOT a.schedulable
		               OR (a.auto_pause_on_expired AND a.expires_at <= $1)
		               -- 仅完整重授权更新 _oauth_granted_at。后台刷新和手动开调度不解除旧授权的终态。
		               OR (r.last_reason IN ('token_revoked','account_disabled','workspace_deactivated',
		                                     'additional_verification','client_mismatch','identity_mismatch','candidate_rejected')
		                   AND COALESCE(a.credentials->'_oauth_granted_at' <=
		                                to_jsonb(EXTRACT(EPOCH FROM r.last_checked_at) * 1000), TRUE)))
		   )
		   AND NOT EXISTS (
		       SELECT 1 FROM external_authorization_jobs j
		        WHERE j.registration_id=r.id
		          AND (j.status IN ('queued','running','retry_wait') OR j.challenge_ciphertext <> '')
		   )
		 ORDER BY r.next_inspection_at, r.updated_at, r.id
		 FOR UPDATE OF r SKIP LOCKED
		 LIMIT 1
	`, now)
	if err != nil {
		return authguard.Registration{}, translateAuthGuardNotFound(err)
	}
	if _, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_registrations
		   SET next_inspection_at=$1, updated_at=NOW()
		 WHERE id=$2
	`, next, reg.ID); err != nil {
		return authguard.Registration{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Registration{}, err
	}
	return reg, nil
}

func (r *authorizationGuardStore) RecordInspection(
	ctx context.Context,
	reg authguard.Registration,
	checkedAt, next time.Time,
	reason string,
) error {
	normalizedReason := authguard.Reason(reason)
	res, err := r.sql.ExecContext(ctx, `
		UPDATE external_authorization_registrations
		   SET last_checked_at=$1,
		       last_reason=$2,
		       next_inspection_at=$3,
		       updated_at=NOW()
		 WHERE id=$4 AND revision=$5 AND last_checked_at IS NOT DISTINCT FROM $6
	`, checkedAt, normalizedReason, next, reg.ID, reg.Revision, reg.LastCheckedAt)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return authguard.ErrConflict
	}
	return nil
}

var _ authguard.Store = (*authorizationGuardStore)(nil)
