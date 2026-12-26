package repository

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	"github.com/DR-lin-eng/sub2api-no2api/ent/enttest"
	"github.com/stretchr/testify/require"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	_ "modernc.org/sqlite"
)

func newSIWCRegistrationSQLiteRepo(t *testing.T) *settingRepository {
	t.Helper()
	db, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=memory&cache=shared&_fk=1", t.Name()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)
	_, err = db.Exec("PRAGMA busy_timeout = 5000")
	require.NoError(t, err)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(entsql.OpenDB(dialect.SQLite, db))))
	t.Cleanup(func() { _ = client.Close() })
	repo, ok := NewSettingRepository(client).(*settingRepository)
	require.True(t, ok)
	return repo
}

func TestEnsureSIWCRegistrationValueKeepsFirstValueUnderConcurrency(t *testing.T) {
	repo := newSIWCRegistrationSQLiteRepo(t)
	ctx := context.Background()
	const workers = 16
	values := make(chan string, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			value, err := repo.EnsureSIWCRegistrationValue(ctx, "siwc.registration.concurrent", "candidate-"+string(rune('a'+i)))
			if err != nil {
				errs <- err
				return
			}
			values <- value
		}(i)
	}
	wg.Wait()
	close(values)
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	first := ""
	for value := range values {
		if first == "" {
			first = value
		}
		require.Equal(t, first, value)
	}
	stored, err := repo.GetValue(ctx, "siwc.registration.concurrent")
	require.NoError(t, err)
	require.Equal(t, first, stored)
}

func TestEnsureSIWCRegistrationValueDoesNotOverwriteExistingValue(t *testing.T) {
	repo := newSIWCRegistrationSQLiteRepo(t)
	ctx := context.Background()
	require.NoError(t, repo.Set(ctx, "siwc.registration.existing", "original"))
	got, err := repo.EnsureSIWCRegistrationValue(ctx, "siwc.registration.existing", "replacement")
	require.NoError(t, err)
	require.Equal(t, "original", got)
}
