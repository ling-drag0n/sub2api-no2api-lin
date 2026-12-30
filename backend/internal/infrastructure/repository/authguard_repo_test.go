package repository

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	moduleegress "github.com/DR-lin-eng/sub2api-no2api/internal/modules/egress"
	platformegress "github.com/DR-lin-eng/sub2api-no2api/internal/platform/egress"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardStoreSaveJobUsesLeaseAndVersionCAS(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	job := authguard.Job{
		ID: "job-1", AccountID: ptrInt64(17), Status: "retry_wait", Stage: "authorize",
		Reason: "service_unavailable", ConfigVersion: 8, SecretVersion: 3,
		Attempt: 2, NextRunAt: time.Unix(100, 0).UTC(),
		Deadline: time.Unix(500, 0).UTC(), Resumed: false, LeaseToken: "lease-1",
	}
	mock.ExpectExec(`(?s)UPDATE external_authorization_jobs.*lease_until > clock_timestamp\(\)`).
		WithArgs(
			"retry_wait", "authorize", "service_unavailable", 2, "", job.NextRunAt,
			"job-1", "lease-1", int64(8), int64(3), "authorize",
		).
		WillReturnResult(sqlmock.NewResult(0, 1))

	store := &authorizationGuardStore{sql: db}
	require.NoError(t, store.SaveJob(context.Background(), job, "authorize"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAuthorizationGuardStoreSaveJobRejectsLostLease(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	job := authguard.Job{
		ID: "job-1", Status: "running", Stage: "authorize", ConfigVersion: 1,
		SecretVersion: 1, Attempt: 1, NextRunAt: time.Unix(100, 0).UTC(),
		Deadline: time.Unix(500, 0).UTC(), LeaseToken: "stale",
	}
	mock.ExpectExec(`UPDATE external_authorization_jobs`).
		WithArgs(
			"running", "authorize", "", 1, "", job.NextRunAt,
			"job-1", "stale", int64(1), int64(1), "authorize",
		).
		WillReturnResult(sqlmock.NewResult(0, 0))

	store := &authorizationGuardStore{sql: db}
	require.ErrorIs(t, store.SaveJob(context.Background(), job, "authorize"), authguard.ErrLeaseLost)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAuthorizationGuardStoreRecordInspectionUsesRevisionCAS(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	when := time.Unix(123, 0).UTC()
	mock.ExpectExec(`UPDATE external_authorization_registrations`).
		WithArgs(when, "no_issue", when.Add(time.Hour), "reg-1", int64(9), nil).
		WillReturnResult(sqlmock.NewResult(0, 1))

	store := &authorizationGuardStore{sql: db}
	reg := authguard.Registration{ID: "reg-1", Revision: 9}
	require.NoError(t, store.RecordInspection(context.Background(), reg, when, when.Add(time.Hour), "no_issue"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAuthorizationGuardStoreRecordInspectionConflict(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	when := time.Unix(123, 0).UTC()
	mock.ExpectExec(`UPDATE external_authorization_registrations`).
		WithArgs(when, "inspection_failed", when.Add(time.Minute), "reg-1", int64(9), nil).
		WillReturnResult(sqlmock.NewResult(0, 0))

	store := &authorizationGuardStore{sql: db}
	reg := authguard.Registration{ID: "reg-1", Revision: 9}
	require.ErrorIs(t, store.RecordInspection(context.Background(), reg, when, when.Add(time.Minute), "inspection_failed"), authguard.ErrConflict)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAuthorizationGuardStoreLoadSettingsDefaultsWhenMissing(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectQuery(`SELECT value FROM settings`).
		WithArgs(authguard.SettingKey).
		WillReturnError(sql.ErrNoRows)

	store := &authorizationGuardStore{sql: db}
	cfg, err := store.LoadSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, int64(1), cfg.Version)
	require.Empty(t, cfg.EndpointURL)
	require.True(t, cfg.AutoRecover)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestAuthorizationGuardStoreLoadsDefaultsWithoutOverridingExplicitFalse(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		auto bool
	}{
		{name: "defaults", raw: `{}`, auto: true},
		{name: "explicitly disabled", raw: `{"auto_recover":false}`, auto: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			mock.ExpectQuery(`SELECT value FROM settings`).
				WithArgs(authguard.SettingKey).
				WillReturnRows(sqlmock.NewRows([]string{"value"}).AddRow(test.raw))

			store := &authorizationGuardStore{sql: db}
			cfg, err := store.LoadSettings(context.Background())
			require.NoError(t, err)
			require.Equal(t, test.auto, cfg.AutoRecover)
			require.Equal(t, 30, cfg.IntervalMinutes)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestAuthorizationGuardStoreSaveJobMapsDatabaseUpdateFailureToLeaseLost(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	mock.ExpectExec(`UPDATE external_authorization_jobs`).
		WillReturnError(errors.New("connection reset"))
	store := &authorizationGuardStore{sql: db}
	require.Error(t, store.SaveJob(context.Background(), authguard.Job{ID: "job-1"}, "authorize"))
	require.NoError(t, mock.ExpectationsWereMet())
}

func ptrInt64(v int64) *int64 { return &v }

func TestAuthorizationGuardStoreInheritedRouteMatchesSavedModeAndBinding(t *testing.T) {
	for _, withBinding := range []bool{false, true} {
		name := "without binding"
		if withBinding {
			name = "with IPv6 binding"
		}
		t.Run(name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			account := &domain.Account{ID: 17, EgressMode: platformegress.ModeInherit}
			rows := sqlmock.NewRows([]string{"proxy_id", "egress_mode", "source_ipv6", "pool_id", "version", "status"})
			if withBinding {
				account.EgressBinding = &moduleegress.Binding{
					PoolID: 3, SourceIPv6: "2001:db8::17", Version: 2,
					Status: "active", PoolStatus: "active",
				}
				rows.AddRow(nil, "inherit", "2001:db8::17", int64(3), int64(2), "active")
			} else {
				rows.AddRow(nil, "inherit", nil, nil, nil, nil)
			}
			mock.ExpectQuery(`SELECT a.proxy_id, a.egress_mode`).
				WithArgs(int64(17)).WillReturnRows(rows)
			matches, err := accountRouteMatches(context.Background(), db, account)
			require.NoError(t, err)
			require.True(t, matches, "inherit is the saved mode, even though EgressRoute returns ipv6_pool")
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
	t.Run("rotated binding is rejected", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		account := &domain.Account{
			ID: 17, EgressMode: platformegress.ModeInherit,
			EgressBinding: &moduleegress.Binding{
				PoolID: 3, SourceIPv6: "2001:db8::17", Version: 2,
				Status: "active", PoolStatus: "active",
			},
		}
		mock.ExpectQuery(`SELECT a.proxy_id, a.egress_mode`).
			WithArgs(int64(17)).
			WillReturnRows(sqlmock.NewRows([]string{"proxy_id", "egress_mode", "source_ipv6", "pool_id", "version", "status"}).
				AddRow(nil, "inherit", "2001:db8::18", int64(3), int64(3), "active"))
		matches, err := accountRouteMatches(context.Background(), db, account)
		require.NoError(t, err)
		require.False(t, matches)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestAuthorizationGuardStoreListsRegistrationsAndLatestJobsInThreeQueries(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UTC()
	mock.ExpectQuery(`SELECT COUNT\(\*\) FROM external_authorization_registrations[\s\S]+account_id = ANY`).
		WithArgs("", nil, pgsql.Array([]int64{17, 23}), "", "", "").
		WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(2))
	registrations := sqlmock.NewRows(strings.Split(authGuardRegistrationColumns, ",")).
		AddRow("reg-1", int64(1), "item-1", nil, nil, "one@example.com", "one",
			true, true, int64(1), "encrypted-login-1", []byte(`{}`), "", int64(0), nil, nil, now, "", now, now).
		AddRow("reg-2", int64(1), "item-2", nil, nil, "two@example.com", "two",
			true, true, int64(1), "encrypted-login-2", []byte(`{}`), "", int64(0), nil, nil, now, "", now, now)
	mock.ExpectQuery(`SELECT[\s\S]+FROM external_authorization_registrations[\s\S]+account_id = ANY`).
		WithArgs("", nil, pgsql.Array([]int64{17, 23}), "", "", "", 20, 0).WillReturnRows(registrations)
	jobs := sqlmock.NewRows(strings.Split(authGuardJobColumns, ",")).
		AddRow("job-1", "reg-1", nil, "import", "import", "queued", "authorize", "",
			int64(1), int64(1), 1, "", "", "", nil, now, now.Add(time.Hour), false, now, now).
		AddRow("job-2", "reg-2", nil, "import", "import", "succeeded", "done", "completed",
			int64(1), int64(1), 1, "", "", "", nil, now, now.Add(time.Hour), false, now, now)
	mock.ExpectQuery(`SELECT DISTINCT ON \(registration_id\)`).
		WithArgs(sqlmock.AnyArg()).WillReturnRows(jobs)
	store := &authorizationGuardStore{sql: db}
	page, err := store.ListRegistrations(context.Background(), authguard.ListFilter{Page: 1, PageSize: 20, AccountIDs: []int64{17, 23}})
	require.NoError(t, err)
	require.Equal(t, int64(2), page.Total)
	require.Len(t, page.Items, 2)
	require.Equal(t, "job-1", page.Items[0].LastJob.ID)
	require.Equal(t, "job-2", page.Items[1].LastJob.ID)
	require.NoError(t, mock.ExpectationsWereMet())
}
