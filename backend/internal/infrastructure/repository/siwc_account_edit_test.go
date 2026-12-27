package repository

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type siwcEditCredentialRecorder struct{ grant map[string]any }

func (r *siwcEditCredentialRecorder) ConvertValue(value any) (driver.Value, error) {
	converted, err := driver.DefaultParameterConverter.ConvertValue(value)
	var raw []byte
	switch v := converted.(type) {
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	}
	var credentials map[string]any
	if json.Unmarshal(raw, &credentials) == nil && credentials["auth_mode"] == "siwc" {
		r.grant = credentials
	}
	return converted, err
}

func TestSIWCOrdinaryEditLocksAndWritesCurrentGrant(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(map[bool]string{false: "published", true: "receipt"}[pending], func(t *testing.T) {
			recorder := &siwcEditCredentialRecorder{}
			db, mock, err := sqlmock.New(sqlmock.ValueConverterOption(recorder))
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			current := `{"auth_mode":"siwc","access_token":"new-at","refresh_token":"new-rt","_token_version":42}`
			if pending {
				current = `{"auth_mode":"siwc","access_token":"new-at","refresh_token":"new-rt","_token_version":42,"_siwc_refresh":{"state":"receipt","receipt":"sealed"}}`
			}
			mock.ExpectBegin()
			mock.ExpectQuery(`(?s)SELECT .*FROM "accounts".*FOR UPDATE`).
				WillReturnRows(siwcEditAccountRows(current))
			mock.ExpectQuery(`(?s)SELECT .*FOR NO KEY UPDATE`).
				WillReturnRows(sqlmock.NewRows([]string{"same", "ollama", "proxy", "model_catalog_identity_unchanged", "enabled", "rate", "group", "snapshot", "session", "auto", "usage", "models", "location", "lenovo", "reset", "schedulable", "owner", "extra"}).
					AddRow(false, false, true, false, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, true, false, nil))
			mock.ExpectExec(`(?s)UPDATE "accounts" SET .*"credentials".*`).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectQuery(`(?s)SELECT .*FROM "accounts" WHERE "id" = \$1`).WillReturnRows(siwcEditAccountRows(current))
			mock.ExpectExec(`(?s)INSERT INTO scheduler_outbox`).WillReturnResult(sqlmock.NewResult(1, 1))
			mock.ExpectCommit()
			account := &domain.Account{
				ID: 27, Name: "renamed", Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
				Status: domain.StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"auth_mode": "siwc", "access_token": "old-at", "refresh_token": "old-rt", "_token_version": 1, "model_mapping": map[string]any{"a": "b"}},
			}
			repo := newAccountRepositoryWithSQL(client, db, nil)
			err = repo.UpdateWithAccountBillingSettings(context.Background(), account, domain.AccountBillingSettingsUpdate{})
			require.NoError(t, err)
			require.Equal(t, "new-rt", recorder.grant["refresh_token"])
			require.Equal(t, float64(42), recorder.grant["_token_version"])
			require.Equal(t, map[string]any{"a": "b"}, recorder.grant["model_mapping"])
			if pending {
				require.Equal(t, map[string]any{"state": "receipt", "receipt": "sealed"}, recorder.grant["_siwc_refresh"])
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

func TestSIWCOrdinaryEditRejectsReplacedProfile(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	mock.ExpectQuery(`(?s)SELECT .*FROM "accounts".*FOR UPDATE`).WillReturnRows(siwcEditAccountRows(`{"auth_mode":"codex","refresh_token":"new-owner"}`))
	repo := newAccountRepositoryWithSQL(client, db, nil)
	_, err = repo.updateLockedAccount(context.Background(), client, &domain.Account{
		ID: 27, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Credentials: map[string]any{"auth_mode": "siwc", "refresh_token": "old-owner"},
	}, domain.AccountBillingSettingsUpdate{})
	require.Error(t, err)
	require.NoError(t, mock.ExpectationsWereMet())
}

func siwcEditAccountRows(credentials string) *sqlmock.Rows {
	now := time.Now()
	return sqlmock.NewRows(dbaccount.Columns).AddRow(
		int64(27), now, now, nil, "test", nil, domain.PlatformOpenAI, domain.AccountTypeOAuth,
		[]byte(credentials), []byte(`{}`), nil, nil, "inherit", 1, nil, 1, 1.0,
		domain.StatusActive, nil, nil, nil, false, true, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, domain.QuotaDimensionGlobal,
	)
}
