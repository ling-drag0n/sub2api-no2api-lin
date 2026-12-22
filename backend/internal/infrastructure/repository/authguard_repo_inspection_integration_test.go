//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_InspectionSkipsUnboundRegistrations(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	unbound, _ := f.createRegistration(t, nil, "unbound", "import", "action_required", "done")
	bound, _ := f.createRegistration(t, &f.account.ID, "bound", "manual", "succeeded", "done")
	now := time.Now().UTC().Truncate(time.Microsecond)
	unboundDue := now.Add(-2 * time.Minute)
	for _, entry := range []struct {
		id  string
		due time.Time
	}{{unbound.ID, unboundDue}, {bound.ID, now.Add(-time.Minute)}} {
		_, err := integrationDB.ExecContext(f.ctx, `
			UPDATE external_authorization_registrations SET next_inspection_at=$1 WHERE id=$2
		`, entry.due, entry.id)
		require.NoError(t, err)
	}

	next := now.Add(30 * time.Minute)
	claimed, err := f.store.ClaimInspection(f.ctx, now, next)
	require.NoError(t, err)
	require.Equal(t, bound.ID, claimed.ID)
	require.WithinDuration(t, next, claimed.NextInspectionAt, time.Microsecond)
	_, err = f.store.ClaimInspection(f.ctx, now, next)
	require.ErrorIs(t, err, authguard.ErrNotFound)
	untouched, err := f.store.GetRegistration(f.ctx, unbound.ID)
	require.NoError(t, err)
	require.Nil(t, untouched.LastCheckedAt)
	require.WithinDuration(t, unboundDue, untouched.NextInspectionAt, time.Microsecond)
}

func TestAuthorizationGuardIntegration_InspectionSkipsLockedRegistrations(t *testing.T) {
	first := newAuthGuardIntegrationFixture(t, true)
	second := newAuthGuardIntegrationFixture(t, true)
	locked, _ := first.createRegistration(t, &first.account.ID, "locked", "manual", "succeeded", "done")
	available, _ := second.createRegistration(t, &second.account.ID, "available", "manual", "succeeded", "done")
	now := time.Now().UTC()
	tx, err := integrationDB.BeginTx(first.ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	var lockedID string
	require.NoError(t, tx.QueryRowContext(first.ctx, `
		SELECT id FROM external_authorization_registrations WHERE id=$1 FOR UPDATE
	`, locked.ID).Scan(&lockedID))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	claimed, err := second.store.ClaimInspection(ctx, now, now.Add(30*time.Minute))
	require.NoError(t, err)
	require.Equal(t, available.ID, claimed.ID)
}

func TestAuthorizationGuardIntegration_InspectionRetryDue(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, true)
	reg, _ := f.createRegistration(t, &f.account.ID, "inspection", "manual", "succeeded", "done")
	checkedAt := time.Now().UTC().Truncate(time.Microsecond)
	for _, test := range []struct {
		name   string
		reason string
		due    time.Duration
		want   time.Duration
	}{
		{name: "failure shortens interval", reason: "inspection_failed", due: 30 * time.Minute, want: time.Minute},
		{name: "failure preserves earlier due", reason: "inspection_failed", due: 15 * time.Second, want: 15 * time.Second},
		{name: "failure preserves overdue", reason: "inspection_failed", due: -time.Minute, want: -time.Minute},
		{name: "success preserves interval", reason: "no_issue", due: 30 * time.Minute, want: 30 * time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := integrationDB.ExecContext(f.ctx, `
				UPDATE external_authorization_registrations SET next_inspection_at=$1 WHERE id=$2
			`, checkedAt.Add(test.due), reg.ID)
			require.NoError(t, err)
			require.NoError(t, f.store.RecordInspection(f.ctx, reg.ID, reg.Revision, checkedAt, test.reason))
			recorded, err := f.store.GetRegistration(f.ctx, reg.ID)
			require.NoError(t, err)
			require.Equal(t, test.reason, recorded.LastReason)
			require.NotNil(t, recorded.LastCheckedAt)
			require.WithinDuration(t, checkedAt, *recorded.LastCheckedAt, time.Microsecond)
			require.WithinDuration(t, checkedAt.Add(test.want), recorded.NextInspectionAt, time.Microsecond)
		})
	}
}

func TestAuthorizationGuardIntegration_HistoryIndex(t *testing.T) {
	var definition string
	require.NoError(t, integrationDB.QueryRowContext(context.Background(), `
		SELECT indexdef FROM pg_indexes
		 WHERE schemaname=current_schema()
		   AND indexname='external_authorization_jobs_registration_created_idx'
	`).Scan(&definition))
	require.Contains(t, definition, "(registration_id, created_at DESC, id DESC)")
}
