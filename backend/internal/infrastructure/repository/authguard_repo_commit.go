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
	if guardPaused {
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
		var version int64
		if err := scanSingleRow(tx.ctx, tx.sql, `
			SELECT schedule_version
			  FROM external_authorization_registrations
			 WHERE id=$1
			 FOR UPDATE
		`, []any{reg.ID}, &version); err != nil {
			return false, err
		}
		reg.PauseVersion = &version
		if _, err := tx.sql.ExecContext(tx.ctx, `
			UPDATE external_authorization_registrations
			   SET pause_version=$1, updated_at=NOW()
			 WHERE id=$2
		`, version, reg.ID); err != nil {
			return false, err
		}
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
	if trustVersion != job.ConfigVersion || reg.Revision != job.SecretVersion || !reg.Enabled {
		return authguard.CommitResult{}, authguard.ErrSuperseded
	}

	resumed := false
	accountID := plan.Account.ID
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
		guardOwned := reg.PauseVersion != nil && *reg.PauseVersion == reg.ScheduleVersion &&
			status == domain.StatusError && !schedulable &&
			strings.HasPrefix(errorMessage, "authorization_guard:")
		resumed = guardOwned
		if guardOwned {
			_, err = tx.sql.ExecContext(tx.ctx, `
				UPDATE accounts
				   SET credentials=$1::jsonb, status='active',
				       schedulable=TRUE, error_message=NULL,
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
			`, credentials, accountID)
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
	var id string
	err = scanSingleRow(tx.ctx, tx.sql, `
		SELECT id
		  FROM external_authorization_registrations
		 WHERE enabled=TRUE
		   AND account_id IS NOT NULL
		   AND next_inspection_at <= $1
		 ORDER BY next_inspection_at, updated_at, id
		 FOR UPDATE SKIP LOCKED
		 LIMIT 1
	`, []any{now}, &id)
	if err != nil {
		return authguard.Registration{}, translateAuthGuardNotFound(err)
	}
	if _, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_registrations
		   SET next_inspection_at=$1, updated_at=NOW()
		 WHERE id=$2
	`, next, id); err != nil {
		return authguard.Registration{}, err
	}
	reg, err := scanRegistration(tx.ctx, tx.sql, id, false)
	if err != nil {
		return authguard.Registration{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Registration{}, err
	}
	return reg, nil
}

func (r *authorizationGuardStore) RecordInspection(
	ctx context.Context,
	id string,
	revision int64,
	checkedAt time.Time,
	reason string,
) error {
	normalizedReason := authguard.Reason(reason)
	res, err := r.sql.ExecContext(ctx, `
		UPDATE external_authorization_registrations
		   SET last_checked_at=$1,
		       last_reason=$2,
		       next_inspection_at=CASE
		         WHEN $2 = 'inspection_failed'
		         THEN LEAST(next_inspection_at, $1::timestamptz + INTERVAL '1 minute')
		         ELSE next_inspection_at
		       END,
		       updated_at=NOW()
		 WHERE id=$3 AND revision=$4
	`, checkedAt, normalizedReason, id, revision)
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
