package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

const authGuardLease = 45 * time.Second

type authorizationGuardStore struct {
	client    *dbent.Client
	sql       sqlExecutor
	duplicate ports.AccountDuplicateRepository
}

// NewAuthorizationGuardStore wires the raw-SQL authguard state with the
// existing atomic account/group writer. The duplicate writer is deliberately
// injected as a narrow port so Complete can reuse the normal scheduler outbox
// behavior inside the same transaction.
func NewAuthorizationGuardStore(
	client *dbent.Client,
	sqlDB *sql.DB,
	duplicate ports.AccountDuplicateRepository,
) authguard.Store {
	return newAuthorizationGuardStoreWithSQL(client, sqlDB, duplicate)
}

func newAuthorizationGuardStoreWithSQL(
	client *dbent.Client,
	q sqlExecutor,
	duplicate ports.AccountDuplicateRepository,
) *authorizationGuardStore {
	return &authorizationGuardStore{client: client, sql: q, duplicate: duplicate}
}

type txResources struct {
	tx  *dbent.Tx
	ctx context.Context
	sql sqlExecutor
}

func (r *authorizationGuardStore) begin(ctx context.Context) (txResources, error) {
	if tx := dbent.TxFromContext(ctx); tx != nil {
		q, ok := tx.Client().Driver().(sqlExecutor)
		if !ok {
			return txResources{}, fmt.Errorf("authguard: transaction driver does not expose SQL")
		}
		return txResources{ctx: ctx, sql: q}, nil
	}
	// A nil ent client is useful for the repository's sqlmock tests and still
	// preserves the caller-provided executor semantics (there is no transaction
	// to commit or roll back in that mode).
	if r.client == nil {
		if r.sql == nil {
			return txResources{}, fmt.Errorf("authguard: SQL executor unavailable")
		}
		return txResources{ctx: ctx, sql: r.sql}, nil
	}
	tx, err := r.client.Tx(ctx)
	if err != nil {
		return txResources{}, err
	}
	txCtx := dbent.NewTxContext(ctx, tx)
	q, ok := tx.Client().Driver().(sqlExecutor)
	if !ok {
		_ = tx.Rollback()
		return txResources{}, fmt.Errorf("authguard: transaction driver does not expose SQL")
	}
	return txResources{tx: tx, ctx: txCtx, sql: q}, nil
}

func (t txResources) rollback() {
	if t.tx != nil {
		_ = t.tx.Rollback()
	}
}

func (t txResources) commit() error {
	if t.tx != nil {
		return t.tx.Commit()
	}
	return nil
}

func (r *authorizationGuardStore) LoadSettings(ctx context.Context) (authguard.StoredSettings, error) {
	var raw string
	err := scanSingleRow(ctx, r.sql, `SELECT value FROM settings WHERE key = $1`, []any{authguard.SettingKey}, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return authguard.DefaultSettings(), nil
	}
	if err != nil {
		return authguard.StoredSettings{}, err
	}
	cfg := authguard.DefaultSettings()
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return authguard.StoredSettings{}, fmt.Errorf("authguard settings corrupted")
	}
	return cfg, nil
}

func (r *authorizationGuardStore) SaveSettings(
	ctx context.Context,
	expectedVersion int64,
	next authguard.StoredSettings,
) (authguard.StoredSettings, error) {
	current, err := r.LoadSettings(ctx)
	if err != nil {
		return authguard.StoredSettings{}, err
	}
	if current.Version != expectedVersion {
		return authguard.StoredSettings{}, authguard.ErrConflict
	}
	next.Version = expectedVersion + 1
	payload, err := json.Marshal(next)
	if err != nil {
		return authguard.StoredSettings{}, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.StoredSettings{}, err
	}
	defer tx.rollback()
	res, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE settings
		   SET value = $1, updated_at = NOW()
		 WHERE key = $2
		   AND COALESCE((value::jsonb ->> 'version')::bigint, 0) = $3
	`, string(payload), authguard.SettingKey, expectedVersion)
	if err != nil {
		return authguard.StoredSettings{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return authguard.StoredSettings{}, err
	}
	if affected != 1 {
		return authguard.StoredSettings{}, authguard.ErrConflict
	}
	trustChanged := current.TrustVersion != next.TrustVersion ||
		current.EndpointURL != next.EndpointURL ||
		current.AllowPrivate != next.AllowPrivate ||
		current.Enabled != next.Enabled ||
		current.KeyCiphertext != next.KeyCiphertext
	if !next.Enabled || trustChanged {
		if err := cancelJobsSQL(tx.ctx, tx.sql, false); err != nil {
			return authguard.StoredSettings{}, err
		}
	} else if !next.AutoRecover {
		if err := cancelJobsSQL(tx.ctx, tx.sql, true); err != nil {
			return authguard.StoredSettings{}, err
		}
	}
	if err := tx.commit(); err != nil {
		return authguard.StoredSettings{}, err
	}
	return next, nil
}

func (r *authorizationGuardStore) CreateRegistration(
	ctx context.Context,
	reg authguard.Registration,
	job authguard.Job,
) (authguard.Registration, authguard.Job, error) {
	draft, err := json.Marshal(reg.Draft)
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	defer tx.rollback()
	if err := lockAuthorizationGuardAccount(tx.ctx, tx.sql, reg.AccountID); err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	inserted, err := tx.sql.ExecContext(tx.ctx, `
		INSERT INTO external_authorization_registrations
			(id, creator_id, client_item_id, account_id, client_account_id, email, name,
			 enabled, auto_recover, revision, login_ciphertext, draft,
			 expected_workspace_id, next_inspection_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12::jsonb,$13,NOW())
		ON CONFLICT (creator_id, client_item_id) DO NOTHING
	`, reg.ID, reg.CreatorID, reg.ClientItemID, nullableID(reg.AccountID),
		nullableID(reg.ClientAccountID), reg.Email, reg.Name, reg.Enabled,
		reg.AutoRecover, reg.Revision, reg.LoginCiphertext, string(draft),
		reg.ExpectedWorkspaceID)
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	created, err := inserted.RowsAffected()
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	var saved authguard.Registration
	if created == 0 {
		saved, err = scanRegistrationByClientItem(tx.ctx, tx.sql, reg.CreatorID, reg.ClientItemID)
	} else {
		saved, err = scanRegistration(tx.ctx, tx.sql, reg.ID, false)
	}
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if created == 1 {
		if err := insertJob(tx.ctx, tx.sql, saved, job); err != nil {
			return authguard.Registration{}, authguard.Job{}, err
		}
	}
	if err := tx.commit(); err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	saved, err = r.GetRegistration(ctx, saved.ID)
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	job, err = latestJob(ctx, r.sql, saved.ID)
	if err != nil {
		return authguard.Registration{}, authguard.Job{}, err
	}
	return saved, job, nil
}

func (r *authorizationGuardStore) GetRegistration(ctx context.Context, id string) (authguard.Registration, error) {
	reg, err := scanRegistration(ctx, r.sql, id, false)
	return reg, translateAuthGuardNotFound(err)
}

func (r *authorizationGuardStore) GetRegistrationByAccount(ctx context.Context, accountID int64) (authguard.Registration, error) {
	var id string
	err := scanSingleRow(ctx, r.sql, `
		SELECT id FROM external_authorization_registrations
		 WHERE account_id = $1
	`, []any{accountID}, &id)
	if err != nil {
		return authguard.Registration{}, translateAuthGuardNotFound(err)
	}
	return r.GetRegistration(ctx, id)
}

// 筛选、排序和当前页的任务详情必须使用同一优先级。
const authGuardJobOrder = `
	CASE WHEN challenge_ciphertext <> '' THEN 0
	     WHEN status IN ('queued','running','retry_wait') THEN 1 ELSE 2 END,
	created_at DESC, id DESC`

const authGuardJobStatus = `COALESCE((
	SELECT status FROM external_authorization_jobs
	 WHERE registration_id = r.id
	 ORDER BY ` + authGuardJobOrder + ` LIMIT 1
), 'none')`

func (r *authorizationGuardStore) ListRegistrations(ctx context.Context, filter authguard.ListFilter) (authguard.RegistrationPage, error) {
	search := strings.ToLower(strings.TrimSpace(filter.Search))
	var accountID *int64
	if id, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(search, "#")), 10, 64); err == nil {
		accountID = &id
	}
	const from = ` FROM external_authorization_registrations r
		WHERE ($1 = '' OR account_id = $2 OR (LEFT($1, 1) <> '#' AND
		       (strpos(LOWER(email), $1) > 0 OR strpos(LOWER(name), $1) > 0)))
		  AND (COALESCE(cardinality($3::bigint[]), 0) = 0 OR account_id = ANY($3::bigint[]))
		  AND ($4 = '' OR ($4 = 'disabled' AND NOT enabled)
		       OR ($4 = 'on' AND enabled AND auto_recover)
		       OR ($4 = 'off' AND enabled AND NOT auto_recover))
		  AND ($5 = '' OR ($5 = 'bound' AND account_id IS NOT NULL)
		       OR ($5 = 'unbound' AND account_id IS NULL))
		  AND ($6 = '' OR ` + authGuardJobStatus + ` = $6)`
	args := []any{search, accountID, pgsql.Array(filter.AccountIDs), filter.Recovery, filter.Binding, filter.JobStatus}
	var total int64
	if err := scanSingleRow(ctx, r.sql, "SELECT COUNT(*)"+from, args, &total); err != nil {
		return authguard.RegistrationPage{}, err
	}
	lastPage := max(1, (int(total)+filter.PageSize-1)/filter.PageSize)
	filter.Page = min(filter.Page, lastPage)

	sortExpr := map[string]string{
		"email":           "email",
		"account_id":      "account_id",
		"recovery":        "CASE WHEN NOT enabled THEN 0 WHEN auto_recover THEN 2 ELSE 1 END",
		"job_status":      authGuardJobStatus,
		"last_checked_at": "last_checked_at",
		"created_at":      "created_at",
		"updated_at":      "updated_at",
	}[filter.SortBy]
	if sortExpr == "" {
		sortExpr = "created_at"
	}
	direction := " DESC"
	if filter.SortOrder == "asc" {
		direction = " ASC"
	}
	listQuery := "SELECT " + authGuardRegistrationColumns + from +
		" ORDER BY " + sortExpr + direction + " NULLS LAST, id LIMIT $7 OFFSET $8"
	rows, err := r.sql.QueryContext(ctx, listQuery, append(args, filter.PageSize, (filter.Page-1)*filter.PageSize)...)
	if err != nil {
		return authguard.RegistrationPage{}, err
	}
	defer func() { _ = rows.Close() }()
	items := make([]authguard.Registration, 0, filter.PageSize)
	ids := make([]string, 0, filter.PageSize)
	indexByID := make(map[string]int, filter.PageSize)
	for rows.Next() {
		reg, err := scanRegistrationRow(rows)
		if err != nil {
			return authguard.RegistrationPage{}, err
		}
		indexByID[reg.ID] = len(items)
		ids = append(ids, reg.ID)
		items = append(items, reg)
	}
	if err := rows.Err(); err != nil {
		return authguard.RegistrationPage{}, err
	}
	if err := rows.Close(); err != nil {
		return authguard.RegistrationPage{}, err
	}
	if len(ids) > 0 {
		jobRows, err := r.sql.QueryContext(ctx, `
			SELECT DISTINCT ON (registration_id) `+authGuardJobColumns+`
			  FROM external_authorization_jobs
			 WHERE registration_id = ANY($1::text[])
			 ORDER BY registration_id, `+authGuardJobOrder, pgsql.Array(ids))
		if err != nil {
			return authguard.RegistrationPage{}, err
		}
		defer func() { _ = jobRows.Close() }()
		for jobRows.Next() {
			job, err := scanJobRow(jobRows)
			if err != nil {
				return authguard.RegistrationPage{}, err
			}
			reg := &items[indexByID[job.RegistrationID]]
			reg.LastJob = &job
			// 旧版巡检失败会覆盖撤销原因，仅在同一授权仍由守护停调时还原。
			if reg.LastReason == "inspection_failed" && job.Trigger == "token_revoked" &&
				job.SecretVersion == reg.Revision && reg.PauseVersion != nil && *reg.PauseVersion == reg.ScheduleVersion {
				reg.LastReason = "token_revoked"
			}
		}
		if err := jobRows.Err(); err != nil {
			return authguard.RegistrationPage{}, err
		}
	}
	return authguard.RegistrationPage{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

func (r *authorizationGuardStore) UpdateRegistration(
	ctx context.Context,
	reg authguard.Registration,
	expectedRevision int64,
) (authguard.Registration, error) {
	draft, err := json.Marshal(reg.Draft)
	if err != nil {
		return authguard.Registration{}, err
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Registration{}, err
	}
	defer tx.rollback()
	// 账号已删除时仍可关闭原登记，写入时复核绑定和删除状态。
	lockErr := lockAuthorizationGuardAccount(tx.ctx, tx.sql, reg.AccountID)
	if lockErr != nil && (reg.Enabled || !errors.Is(lockErr, authguard.ErrSuperseded)) {
		return authguard.Registration{}, lockErr
	}
	res, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_registrations
		   SET account_id=$1, email=$2, name=$3, enabled=$4, auto_recover=$5,
		       revision=$6, login_ciphertext=$7, draft=$8::jsonb,
		       expected_workspace_id=$9, updated_at=NOW()
		 WHERE id=$10 AND revision=$11 AND account_id IS NOT DISTINCT FROM $1
		   AND (NOT $12 OR NOT EXISTS (SELECT 1 FROM accounts WHERE id=$1 AND deleted_at IS NULL))
	`, nullableID(reg.AccountID), reg.Email, reg.Name, reg.Enabled, reg.AutoRecover,
		reg.Revision, reg.LoginCiphertext, string(draft), reg.ExpectedWorkspaceID,
		reg.ID, expectedRevision, lockErr != nil)
	if err != nil {
		return authguard.Registration{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return authguard.Registration{}, err
	}
	if affected != 1 {
		return authguard.Registration{}, authguard.ErrConflict
	}
	// Any revision change invalidates credentials/options captured by active
	// jobs. The sync checkpoint is intentionally retained for cache replay.
	if err := cancelRegistrationJobsSQL(tx.ctx, tx.sql, reg.ID); err != nil {
		return authguard.Registration{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Registration{}, err
	}
	return r.GetRegistration(ctx, reg.ID)
}

func (r *authorizationGuardStore) Queue(ctx context.Context, job authguard.Job) (authguard.Job, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Job{}, err
	}
	defer tx.rollback()
	reg, err := scanRegistration(tx.ctx, tx.sql, job.RegistrationID, false)
	if err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if err := lockAuthorizationGuardAccount(tx.ctx, tx.sql, reg.AccountID); err != nil {
		return authguard.Job{}, err
	}
	reg, err = scanRegistration(tx.ctx, tx.sql, job.RegistrationID, true)
	if err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if err := insertJob(tx.ctx, tx.sql, reg, job); err != nil {
		return authguard.Job{}, err
	}
	saved, err := latestActiveOrLatestJob(tx.ctx, tx.sql, job.RegistrationID)
	if err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if err := tx.commit(); err != nil {
		return authguard.Job{}, err
	}
	return saved, nil
}

func (r *authorizationGuardStore) GetJob(ctx context.Context, id string) (authguard.Job, error) {
	job, err := scanJob(ctx, r.sql, id, false)
	return job, translateAuthGuardNotFound(err)
}

func (r *authorizationGuardStore) Cancel(ctx context.Context, id string) (authguard.Job, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Job{}, err
	}
	defer tx.rollback()
	var jobID string
	err = scanSingleRow(tx.ctx, tx.sql, `
		SELECT id FROM external_authorization_jobs
		 WHERE id=$1 OR registration_id=$1
		 ORDER BY CASE WHEN id=$1 THEN 0 ELSE 1 END, created_at DESC
		 LIMIT 1
		 FOR UPDATE
	`, []any{id}, &jobID)
	if err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if _, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_jobs
		   SET status='cancelled', stage='done',
		       reason=CASE WHEN challenge_ciphertext <> ''
		                   THEN 'external_cancel_pending' ELSE 'cancelled' END,
		       baseline_ciphertext='',
		       lease_token='', lease_until=NULL, updated_at=NOW()
		 WHERE id=$1 AND (
		       (status IN ('queued','running','retry_wait') AND stage <> 'sync')
		       OR (status IN ('action_required','cancelled','superseded')
		           AND challenge_ciphertext <> '')
		 )
	`, jobID); err != nil {
		return authguard.Job{}, err
	}
	job, err := scanJob(tx.ctx, tx.sql, jobID, false)
	if err != nil {
		return authguard.Job{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Job{}, err
	}
	return job, nil
}

func (r *authorizationGuardStore) Claim(ctx context.Context, leaseToken string, now time.Time) (authguard.Job, authguard.Registration, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Job{}, authguard.Registration{}, err
	}
	defer tx.rollback()
	var id, registrationID string
	err = scanSingleRow(tx.ctx, tx.sql, `
		SELECT j.id, j.registration_id
		  FROM external_authorization_jobs j
		  JOIN external_authorization_registrations r ON r.id=j.registration_id
		 WHERE (
		       (j.status IN ('queued','retry_wait') AND j.next_run_at <= $1)
		       OR (
		           j.status='running'
		           AND j.next_run_at <= $1
		           AND (j.lease_until IS NULL OR j.lease_until <= $1)
		       )
		 )
		   AND (j.stage='sync' OR NOT EXISTS (
		       SELECT 1 FROM external_authorization_jobs pending
		        WHERE pending.registration_id=j.registration_id
		          AND pending.challenge_ciphertext <> ''
		   ))
		 ORDER BY j.next_run_at, j.created_at, j.id
		 LIMIT 1
		 FOR UPDATE OF r, j SKIP LOCKED
	`, []any{now}, &id, &registrationID)
	if err != nil {
		return authguard.Job{}, authguard.Registration{}, translateAuthGuardNotFound(err)
	}
	reg, err := scanRegistration(tx.ctx, tx.sql, registrationID, false)
	if err != nil {
		return authguard.Job{}, authguard.Registration{}, err
	}
	leaseUntil := now.Add(authGuardLease)
	res, err := tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_jobs
		   SET status='running',
		       lease_token=$1,
		       lease_until=CASE
		         WHEN stage='authorize'
		         THEN GREATEST($2, deadline + INTERVAL '30 seconds')
		         ELSE $2
		       END,
		       updated_at=NOW()
		 WHERE id=$3
		   AND (
		       (status IN ('queued','retry_wait') AND next_run_at <= $4)
		       OR (status='running' AND next_run_at <= $4 AND (lease_until IS NULL OR lease_until <= $4))
		   )
	`, leaseToken, leaseUntil, id, now)
	if err != nil {
		return authguard.Job{}, authguard.Registration{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil || affected != 1 {
		if err != nil {
			return authguard.Job{}, authguard.Registration{}, err
		}
		return authguard.Job{}, authguard.Registration{}, authguard.ErrLeaseLost
	}
	job, err := scanJob(tx.ctx, tx.sql, id, true)
	if err != nil {
		return authguard.Job{}, authguard.Registration{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Job{}, authguard.Registration{}, err
	}
	return job, reg, nil
}

func (r *authorizationGuardStore) SaveJob(ctx context.Context, job authguard.Job) error {
	res, err := r.sql.ExecContext(ctx, `
		UPDATE external_authorization_jobs
		   SET account_id=$1, status=$2, stage=$3, reason=$4,
		       attempt=$5, baseline_ciphertext=$6,
		       challenge_ciphertext=$7,
		       next_run_at=$8, deadline=$9, resumed=$10,
		       lease_token='', lease_until=NULL, updated_at=NOW()
		 WHERE id=$11
		   AND lease_token=$12
		   AND config_version=$13
		   AND secret_version=$14
		   AND (stage <> 'sync' OR $3='sync' OR $2='succeeded')
	`, nullableID(job.AccountID), job.Status, job.Stage, authguard.Reason(job.Reason),
		job.Attempt, job.BaselineCiphertext, job.ChallengeCiphertext,
		job.NextRunAt, job.Deadline, job.Resumed, job.ID, job.LeaseToken,
		job.ConfigVersion, job.SecretVersion)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return authguard.ErrLeaseLost
	}
	return nil
}

// SaveChallenge commits an external authorization result without allowing a
// cancelled or superseded local job to be revived. A late result still keeps
// its opaque cancellation handle so the worker can clean up the remote
// session, while the local state remains terminal.
func (r *authorizationGuardStore) SaveChallenge(ctx context.Context, job authguard.Job) (authguard.Job, error) {
	if job.ID == "" || job.ChallengeCiphertext == "" {
		return authguard.Job{}, authguard.ErrConflict
	}
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Job{}, err
	}
	defer tx.rollback()
	// 与 Queue 共用登记行锁，已知待清理句柄阻止后续登录；迟到句柄即便
	// 晚于新任务入队，也必须能够独立保存，不能被活跃任务唯一索引丢弃。
	if _, err := scanRegistration(tx.ctx, tx.sql, job.RegistrationID, true); err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	current, err := scanJob(tx.ctx, tx.sql, job.ID, true)
	if err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if current.ConfigVersion != job.ConfigVersion || current.SecretVersion != job.SecretVersion {
		return authguard.Job{}, authguard.ErrLeaseLost
	}
	now := time.Now()
	normalRunning := current.Status == "running" && current.Stage == "authorize" &&
		current.LeaseToken == job.LeaseToken && current.LeaseUntil != nil &&
		current.LeaseUntil.After(now) && current.Deadline.After(now)
	status, reason := current.Status, current.Reason
	if normalRunning {
		status, reason = "action_required", authguard.Reason(job.Reason)
	} else if current.Status == "cancelled" {
		reason = "external_cancel_pending"
	} else if current.Status != "superseded" {
		return authguard.Job{}, authguard.ErrLeaseLost
	}
	// 当前行已锁定；迟到结果只保存清理句柄，不复活已取消或被取代的任务。
	_, err = tx.sql.ExecContext(tx.ctx, `
		UPDATE external_authorization_jobs
		   SET status=$1, stage='done', reason=$2,
		       baseline_ciphertext='', challenge_ciphertext=$3,
		       lease_token='', lease_until=NULL, updated_at=NOW()
		 WHERE id=$4
	`, status, reason, job.ChallengeCiphertext, job.ID)
	if err != nil {
		return authguard.Job{}, err
	}
	job, err = scanJob(tx.ctx, tx.sql, job.ID, false)
	if err != nil {
		return authguard.Job{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Job{}, err
	}
	return job, nil
}

// ClearChallenge performs an id+opaque-handle compare-and-swap. A stale
// cleanup acknowledgement is intentionally idempotent: it returns the current
// row and never clears a newer handle.
func (r *authorizationGuardStore) ClearChallenge(ctx context.Context, id, expectedCipher string) (authguard.Job, error) {
	tx, err := r.begin(ctx)
	if err != nil {
		return authguard.Job{}, err
	}
	defer tx.rollback()
	current, err := scanJob(tx.ctx, tx.sql, id, true)
	if err != nil {
		return authguard.Job{}, translateAuthGuardNotFound(err)
	}
	if current.ChallengeCiphertext == expectedCipher && expectedCipher != "" &&
		(current.Status == "action_required" || current.Status == "cancelled" ||
			current.Status == "superseded" || current.Status == "succeeded") {
		_, err = tx.sql.ExecContext(tx.ctx, `
			UPDATE external_authorization_jobs
			   SET challenge_ciphertext='',
			       reason=CASE WHEN status='cancelled' THEN 'cancelled' ELSE reason END,
			       updated_at=NOW()
			 WHERE id=$1 AND challenge_ciphertext=$2
			   AND status IN ('action_required','cancelled','superseded','succeeded')
		`, id, expectedCipher)
		if err != nil {
			return authguard.Job{}, err
		}
	}
	current, err = scanJob(tx.ctx, tx.sql, id, false)
	if err != nil {
		return authguard.Job{}, err
	}
	if err := tx.commit(); err != nil {
		return authguard.Job{}, err
	}
	return current, nil
}
