package repository

import (
	"context"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
)

func TestOAuth401CleanupDistinguishesManagedAccountFromStaleCredentials(t *testing.T) {
	for _, matched := range []bool{false, true} {
		name := "stale credentials"
		if matched {
			name = "managed account"
		}
		t.Run(name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			repo := newAccountRepositoryWithSQL(client, db, nil)

			mock.ExpectBegin()
			rows := sqlmock.NewRows([]string{"id"})
			if matched {
				rows.AddRow(int64(42))
			}
			mock.ExpectQuery(`(?s)SELECT id\s+FROM accounts.*FOR UPDATE`).
				WithArgs(int64(42), domain.AccountTypeOAuth, sqlmock.AnyArg()).WillReturnRows(rows)
			if matched {
				mock.ExpectQuery(`(?s)SELECT EXISTS.*external_authorization_registrations`).
					WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
			}
			mock.ExpectRollback()

			ids, deleted, err := repo.DeleteOAuthAccountIfCredentialsUnchanged(context.Background(), 42,
				map[string]any{"access_token": "fixture-access"})
			if matched {
				require.ErrorIs(t, err, ports.ErrOAuthAccountManagedByAuthorizationGuard)
			} else {
				require.NoError(t, err)
			}
			require.False(t, deleted)
			require.Empty(t, ids)
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}
