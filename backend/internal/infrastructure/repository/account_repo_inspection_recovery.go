package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// ResumeAccountAfterInspection atomically re-enables only an account whose
// persistent pause is still owned by health inspection and whose identity has
// not changed since the recovery probe started. Runtime cooldowns and all
// unrelated extra fields are deliberately preserved.
func (r *accountRepository) ResumeAccountAfterInspection(ctx context.Context, observed *domain.Account, now time.Time) (bool, error) {
	if r == nil || r.sql == nil {
		return false, errors.New("account repository SQL executor is not configured")
	}
	if observed == nil {
		return false, domain.ErrAccountNilInput
	}
	if observed.Status != domain.StatusActive || !observed.InspectionAutoPaused() {
		return false, nil
	}
	if observed.AutoPauseOnExpired && observed.ExpiresAt != nil && !observed.ExpiresAt.After(now) {
		return false, nil
	}
	expectedCredentials, err := json.Marshal(normalizeJSONMap(observed.Credentials))
	if err != nil {
		return false, err
	}
	expectedPausedAt, err := json.Marshal(observed.Extra[domain.AccountInspectionPausedAtExtraKey])
	if err != nil {
		return false, err
	}
	resumedAt := now.UTC().UnixMilli()

	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
			UPDATE accounts AS a
			SET schedulable = TRUE,
				extra = (
					COALESCE(a.extra, '{}'::jsonb)
					- $1::text - $2::text - $3::text
					|| jsonb_build_object($4::text, $5::bigint)
				),
				updated_at = NOW()
			WHERE a.id = $6
				AND a.deleted_at IS NULL
				AND a.status = $7
				AND a.schedulable = FALSE
				AND a.platform = $8
				AND a.type = $9
				AND a.parent_account_id IS NOT DISTINCT FROM $10
				AND a.credentials = $11::jsonb
				AND a.proxy_id IS NOT DISTINCT FROM $12
				AND a.extra ->> $1::text = $13
				AND COALESCE(a.extra -> $15::text, 'null'::jsonb) = $14::jsonb
				AND (a.auto_pause_on_expired IS NOT TRUE OR a.expires_at IS NULL OR a.expires_at > $16)
			RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $17, updated.id, NULL, NULL FROM updated
	`,
		domain.AccountAutoEnableSourceExtraKey,
		domain.AccountSchedulingDisabledReasonExtraKey,
		domain.AccountAutoEnableAtExtraKey,
		domain.AccountInspectionResumedAtExtraKey,
		resumedAt,
		observed.ID,
		domain.StatusActive,
		observed.Platform,
		observed.Type,
		observed.ParentAccountID,
		string(expectedCredentials),
		observed.ProxyID,
		domain.AccountAutoEnableSourceInspection,
		string(expectedPausedAt),
		domain.AccountInspectionPausedAtExtraKey,
		now.UTC(),
		domain.SchedulerOutboxEventAccountChanged,
	)
	if err != nil {
		return false, fmt.Errorf("resume account after inspection: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	r.syncQualitySnapshotAfterCommit(ctx, observed.ID)
	return true, nil
}
