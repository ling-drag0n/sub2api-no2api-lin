package repository

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	dbaccount "github.com/DR-lin-eng/sub2api-no2api/ent/account"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

func TestUpdateLockedAccountSIWCReReadsAndMergesCurrentGrant(t *testing.T) {
	db, mock, client := newSIWCLockedEditSQLMock(t)
	currentCredentials := `{"auth_mode":"siwc","access_token":"fresh-at","refresh_token":"fresh-rt","client_id":"fresh-client","email":"siwc@example.test","scope":"openid","token_type":"Bearer","expires_at":1700000000}`
	mock.ExpectQuery(`SELECT .*FROM "accounts".*FOR UPDATE`).
		WillReturnRows(siwcAccountRows(7, currentCredentials))
	probeErr := errors.New("probe query must not hide credential merge")
	mock.ExpectQuery(`(?s)SELECT.*FROM accounts.*FOR NO KEY UPDATE`).WillReturnError(probeErr)

	incoming := siwcEditAccount()
	_, err := newAccountRepositoryWithSQL(client, db, nil).updateLockedAccount(
		context.Background(), client, incoming, domain.AccountBillingSettingsUpdate{},
	)
	require.ErrorIs(t, err, probeErr)
	require.Equal(t, "fresh-at", incoming.Credentials["access_token"])
	require.Equal(t, "fresh-rt", incoming.Credentials["refresh_token"])
	require.Equal(t, "fresh-client", incoming.Credentials["client_id"])
	require.Equal(t, "new-display-name", incoming.Credentials["model_mapping"])
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestUpdateLockedAccountSIWCRejectsWhenLockedRowChangedProfile(t *testing.T) {
	db, mock, client := newSIWCLockedEditSQLMock(t)
	mock.ExpectQuery(`SELECT .*FROM "accounts".*FOR UPDATE`).
		WillReturnRows(siwcAccountRows(7, `{"auth_mode":"oauth","access_token":"codex-at"}`))

	_, err := newAccountRepositoryWithSQL(client, db, nil).updateLockedAccount(
		context.Background(), client, siwcEditAccount(), domain.AccountBillingSettingsUpdate{},
	)
	require.Error(t, err)
	require.Contains(t, err.Error(), "OPENAI_SIWC_ACCOUNT_CHANGED")
	require.NoError(t, mock.ExpectationsWereMet())
}

func newSIWCLockedEditSQLMock(t *testing.T) (*sql.DB, sqlmock.Sqlmock, *dbent.Client) {
	t.Helper()
	db, mock, err := sqlmock.New(sqlmock.QueryMatcherOption(sqlmock.QueryMatcherRegexp))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = client.Close() })
	return db, mock, client
}

func siwcAccountRows(id int64, credentials string) *sqlmock.Rows {
	now := time.Now()
	return sqlmock.NewRows(dbaccount.Columns).AddRow(
		id, now, now, nil, "locked", nil, service.PlatformOpenAI, service.AccountTypeOAuth,
		[]byte(credentials), []byte(`{}`), nil, nil, "inherit", 1, nil, 1, 1.0,
		service.StatusActive, nil, nil, nil, false, true, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, service.QuotaDimensionGlobal,
	)
}

func siwcEditAccount() *domain.Account {
	return &domain.Account{
		ID: 7, Name: "locked", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Credentials: map[string]any{
			"auth_mode":     domain.OpenAIAuthModeSIWC,
			"model_mapping": "new-display-name",
		},
		Extra: map[string]any{}, Status: service.StatusActive, Schedulable: true,
	}
}
