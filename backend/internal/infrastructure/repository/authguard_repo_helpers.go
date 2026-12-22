package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
)

const authGuardRegistrationColumns = `
	id, creator_id, client_item_id, account_id, client_account_id, email, name,
	enabled, auto_recover, revision, login_ciphertext, draft,
	expected_workspace_id, schedule_version, pause_version,
	last_checked_at, next_inspection_at, last_reason, created_at, updated_at`

const authGuardJobColumns = `
	id, registration_id, account_id, kind, trigger, status, stage, reason,
	config_version, secret_version, attempt, baseline_ciphertext,
	challenge_ciphertext,
	lease_token, lease_until, next_run_at, deadline, resumed, created_at, updated_at`

func nullableID(id *int64) any {
	if id == nil {
		return nil
	}
	return *id
}

func translateAuthGuardNotFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return authguard.ErrNotFound
	}
	return err
}

func insertJob(ctx context.Context, q sqlExecutor, reg authguard.Registration, job authguard.Job) error {
	if job.ID == "" {
		return fmt.Errorf("authguard: job id required")
	}
	_, err := q.ExecContext(ctx, `
		INSERT INTO external_authorization_jobs
			(id, registration_id, account_id, kind, trigger, status, stage, reason,
			 config_version, secret_version, attempt, baseline_ciphertext,
			 challenge_ciphertext, lease_token, lease_until, next_run_at, deadline, resumed)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,'',NULL,$14,$15,$16
		 WHERE NOT EXISTS (
		       SELECT 1 FROM external_authorization_jobs
		        WHERE registration_id=$2 AND challenge_ciphertext <> ''
		 )
		ON CONFLICT DO NOTHING
	`, job.ID, reg.ID, nullableID(job.AccountID), job.Kind, job.Trigger, job.Status,
		job.Stage, authguard.Reason(job.Reason), job.ConfigVersion, job.SecretVersion,
		job.Attempt, job.BaselineCiphertext, job.ChallengeCiphertext,
		job.NextRunAt, job.Deadline, job.Resumed)
	return err
}

func scanRegistration(ctx context.Context, q sqlQueryer, id string, forUpdate bool) (authguard.Registration, error) {
	suffix := ""
	if forUpdate {
		suffix = " FOR UPDATE"
	}
	return scanRegistrationQuery(ctx, q, `
		SELECT `+authGuardRegistrationColumns+`
		  FROM external_authorization_registrations
		 WHERE id=$1`+suffix, id)
}

func scanRegistrationByClientItem(ctx context.Context, q sqlQueryer, creatorID int64, item string) (authguard.Registration, error) {
	return scanRegistrationQuery(ctx, q, `
		SELECT `+authGuardRegistrationColumns+`
		  FROM external_authorization_registrations
		 WHERE creator_id=$1 AND client_item_id=$2`, creatorID, item)
}

func scanRegistrationQuery(ctx context.Context, q sqlQueryer, query string, args ...any) (authguard.Registration, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return authguard.Registration{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return authguard.Registration{}, err
		}
		return authguard.Registration{}, sql.ErrNoRows
	}
	return scanRegistrationRow(rows)
}

func scanRegistrationRow(row interface{ Scan(...any) error }) (authguard.Registration, error) {
	var (
		reg                               authguard.Registration
		accountID, clientAccountID        sql.NullInt64
		pauseVersion                      sql.NullInt64
		draftRaw                          []byte
		lastChecked                       sql.NullTime
		createdAt, updatedAt, nextInspect time.Time
	)
	err := row.Scan(
		&reg.ID, &reg.CreatorID, &reg.ClientItemID, &accountID, &clientAccountID,
		&reg.Email, &reg.Name, &reg.Enabled, &reg.AutoRecover, &reg.Revision,
		&reg.LoginCiphertext, &draftRaw, &reg.ExpectedWorkspaceID,
		&reg.ScheduleVersion, &pauseVersion, &lastChecked,
		&nextInspect, &reg.LastReason, &createdAt, &updatedAt)
	if err != nil {
		return authguard.Registration{}, err
	}
	if accountID.Valid {
		reg.AccountID = &accountID.Int64
	}
	if clientAccountID.Valid {
		reg.ClientAccountID = &clientAccountID.Int64
	}
	if pauseVersion.Valid {
		reg.PauseVersion = &pauseVersion.Int64
	}
	if lastChecked.Valid {
		reg.LastCheckedAt = &lastChecked.Time
	}
	if len(draftRaw) != 0 {
		if err := json.Unmarshal(draftRaw, &reg.Draft); err != nil {
			return authguard.Registration{}, fmt.Errorf("authguard draft corrupted")
		}
	}
	reg.NextInspectionAt, reg.CreatedAt, reg.UpdatedAt = nextInspect, createdAt, updatedAt
	return reg, nil
}

func scanJob(ctx context.Context, q sqlQueryer, id string, forUpdate bool) (authguard.Job, error) {
	suffix := ""
	if forUpdate {
		suffix = " FOR UPDATE"
	}
	return scanJobQuery(ctx, q, `
		SELECT `+authGuardJobColumns+`
		  FROM external_authorization_jobs
		 WHERE id=$1`+suffix, id)
}

func scanJobQuery(ctx context.Context, q sqlQueryer, query string, args ...any) (authguard.Job, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return authguard.Job{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return authguard.Job{}, err
		}
		return authguard.Job{}, sql.ErrNoRows
	}
	return scanJobRow(rows)
}

func scanJobRow(row interface{ Scan(...any) error }) (authguard.Job, error) {
	var (
		job                                     authguard.Job
		accountID                               sql.NullInt64
		leaseUntil                              sql.NullTime
		nextRun, deadline, createdAt, updatedAt time.Time
	)
	err := row.Scan(
		&job.ID, &job.RegistrationID, &accountID, &job.Kind, &job.Trigger,
		&job.Status, &job.Stage, &job.Reason, &job.ConfigVersion, &job.SecretVersion,
		&job.Attempt, &job.BaselineCiphertext, &job.ChallengeCiphertext,
		&job.LeaseToken, &leaseUntil,
		&nextRun, &deadline, &job.Resumed, &createdAt, &updatedAt)
	if err != nil {
		return authguard.Job{}, err
	}
	if accountID.Valid {
		job.AccountID = &accountID.Int64
	}
	if leaseUntil.Valid {
		job.LeaseUntil = &leaseUntil.Time
	}
	job.CanCancel = (job.Active() && job.Stage != "sync") || job.ChallengeCiphertext != ""
	job.NextRunAt, job.Deadline, job.CreatedAt, job.UpdatedAt = nextRun, deadline, createdAt, updatedAt
	return job, nil
}

func latestJob(ctx context.Context, q sqlQueryer, registrationID string) (authguard.Job, error) {
	return scanJobQuery(ctx, q, `
		SELECT `+authGuardJobColumns+`
		  FROM external_authorization_jobs
		 WHERE registration_id=$1
		 ORDER BY created_at DESC, id DESC
		 LIMIT 1`, registrationID)
}

func latestActiveOrLatestJob(ctx context.Context, q sqlQueryer, registrationID string) (authguard.Job, error) {
	return scanJobQuery(ctx, q, `
		SELECT `+authGuardJobColumns+`
		  FROM external_authorization_jobs
		 WHERE registration_id=$1
		 ORDER BY CASE WHEN challenge_ciphertext <> '' THEN 0
		               WHEN status IN ('queued','running','retry_wait') THEN 1 ELSE 2 END,
		          created_at DESC, id DESC
		 LIMIT 1`, registrationID)
}

func cancelJobsSQL(ctx context.Context, q sqlExecutor, onlyAutomatic bool) error {
	_, err := q.ExecContext(ctx, `
		UPDATE external_authorization_jobs
		   SET status='superseded', stage='done', reason='settings_changed',
		       baseline_ciphertext='',
		       lease_token='', lease_until=NULL, updated_at=NOW()
		 WHERE status IN ('queued','running','retry_wait')
		   AND stage <> 'sync'
		   AND (NOT $1 OR kind='automatic')
	`, onlyAutomatic)
	return err
}

func cancelRegistrationJobsSQL(ctx context.Context, q sqlExecutor, registrationID string) error {
	_, err := q.ExecContext(ctx, `
		UPDATE external_authorization_jobs
		   SET status='superseded', stage='done', reason='settings_changed',
		       baseline_ciphertext='',
		       lease_token='', lease_until=NULL, updated_at=NOW()
		 WHERE registration_id=$1
		   AND status IN ('queued','running','retry_wait')
		   AND stage <> 'sync'
	`, registrationID)
	return err
}

func currentSettingsTrustVersion(ctx context.Context, q sqlQueryer) (int64, error) {
	var raw string
	if err := scanSingleRow(ctx, q, `SELECT value FROM settings WHERE key=$1`, []any{authguard.SettingKey}, &raw); err != nil {
		return 0, err
	}
	var cfg authguard.StoredSettings
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return 0, fmt.Errorf("authguard settings corrupted")
	}
	if cfg.TrustVersion < 1 {
		cfg.TrustVersion = 1
	}
	return cfg.TrustVersion, nil
}

func accountRouteMatches(ctx context.Context, q sqlQueryer, account *domain.Account) (bool, error) {
	var (
		proxyID                        sql.NullInt64
		egressMode, sourceIPv6, status sql.NullString
		poolID, bindingVersion         sql.NullInt64
	)
	err := scanSingleRow(ctx, q, `
		SELECT a.proxy_id, a.egress_mode,
		       b.source_ipv6, b.pool_id, b.version, b.status
		  FROM accounts a
		  LEFT JOIN account_egress_bindings b ON b.account_id=a.id
		 WHERE a.id=$1 AND a.deleted_at IS NULL
	`, []any{account.ID}, &proxyID, &egressMode, &sourceIPv6, &poolID, &bindingVersion, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !sameNullableInt(proxyID, account.ProxyID) {
		return false, nil
	}
	// proxy_id overrides the account's saved egress mode.
	if account.ProxyID != nil {
		return true, nil
	}
	if egressMode.String != normalizeAccountEgressMode(account.EgressMode) {
		return false, nil
	}
	if account.EgressMode != "" && account.EgressMode != platformegress.ModeInherit &&
		account.EgressMode != platformegress.ModeIPv6Pool {
		return true, nil
	}
	binding := account.EgressBinding
	if binding == nil {
		return !poolID.Valid, nil
	}
	return sourceIPv6.String == binding.SourceIPv6 && poolID.Int64 == binding.PoolID &&
		bindingVersion.Int64 == binding.Version && status.String == binding.Status, nil
}

func sameNullableInt(v sql.NullInt64, p *int64) bool {
	if !v.Valid {
		return p == nil
	}
	return p != nil && v.Int64 == *p
}

func accountCredentialsJSON(account *domain.Account) (string, error) {
	raw, err := json.Marshal(account.Credentials)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// Account status/scheduling updates fire a registration-version trigger.
// Always lock the bound account before registration/job rows to match ordinary
// account edits and avoid an account -> registration lock inversion.
func lockAuthorizationGuardAccount(ctx context.Context, q sqlQueryer, id *int64) error {
	if id == nil {
		return nil
	}
	var accountID int64
	err := scanSingleRow(ctx, q, `SELECT id FROM accounts WHERE id=$1 AND deleted_at IS NULL FOR UPDATE`, []any{*id}, &accountID)
	if errors.Is(err, sql.ErrNoRows) {
		return authguard.ErrSuperseded
	}
	return err
}

func appendAuthorizationGuardOutbox(ctx context.Context, q sqlExecutor, accountID int64) error {
	_, err := q.ExecContext(ctx, `
		INSERT INTO scheduler_outbox (event_type, account_id)
		VALUES ($1,$2)
	`, domain.SchedulerOutboxEventAccountChanged, accountID)
	return err
}

func lockAuthorizationGuardActor(ctx context.Context, q sqlQueryer, creatorID int64) error {
	var id int64
	err := scanSingleRow(ctx, q, `
		SELECT id FROM users
		 WHERE id=$1 AND status='active' AND role='admin' AND deleted_at IS NULL
		 FOR SHARE
	`, []any{creatorID}, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return authguard.ErrSuperseded
	}
	return err
}

func lockAuthorizationGuardProxy(ctx context.Context, q sqlQueryer, account *domain.Account) error {
	if account == nil || account.ProxyID == nil {
		return nil
	}
	expected := account.Proxy
	if expected == nil || expected.ID != *account.ProxyID {
		return authguard.ErrSuperseded
	}
	var proxy domain.Proxy
	var expires sql.NullTime
	err := scanSingleRow(ctx, q, `
		SELECT id, protocol, host, port, COALESCE(username,''), COALESCE(password,''), status, expires_at
		  FROM proxies WHERE id=$1 AND deleted_at IS NULL FOR SHARE
	`, []any{*account.ProxyID}, &proxy.ID, &proxy.Protocol, &proxy.Host, &proxy.Port,
		&proxy.Username, &proxy.Password, &proxy.Status, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return authguard.ErrSuperseded
	}
	if err != nil {
		return err
	}
	if proxy.Status != domain.StatusActive || expires.Valid && !expires.Time.After(time.Now()) ||
		proxy.Protocol != expected.Protocol || proxy.Host != expected.Host || proxy.Port != expected.Port ||
		proxy.Username != expected.Username || proxy.Password != expected.Password {
		return authguard.ErrSuperseded
	}
	return nil
}
