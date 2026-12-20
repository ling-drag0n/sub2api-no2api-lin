//go:build integration

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/stretchr/testify/require"
)

type accountEmailQueryCounter struct {
	sqlExecutor
	queries int
}

func (e *accountEmailQueryCounter) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	e.queries++
	return e.sqlExecutor.QueryContext(ctx, query, args...)
}

func TestAccountBatchEmailsProjectsSelectedRowsAndParentsInOneQuery(t *testing.T) {
	f := newProxyAutoAssignmentIntegrationFixture(t)
	counter := &accountEmailQueryCounter{sqlExecutor: f.tx}
	svc := appadmin.NewAccountEmailService(newAccountRepositoryWithSQL(f.tx.Client(), counter, nil))

	parent := f.createParentAccount(t, "parent-name@example.org", nil)
	shadow := f.createShadow(t, parent, nil)
	_, err := f.tx.ExecContext(f.ctx, `
		UPDATE accounts SET
			extra = '{"email_address":"  Primary+Tag@example.org  ","email":"secondary@example.org"}',
			credentials = '{"email":"credential@example.org","access_token":"not-an-address"}'
		WHERE id = $1`, parent)
	require.NoError(t, err)
	_, err = f.tx.ExecContext(f.ctx, `
		UPDATE accounts SET extra = '{"email_address":"not an address","email":"own@example.org"}'
		WHERE id = $1`, shadow)
	require.NoError(t, err)

	// 只选影子时，不追加母账号；母账号的有效字段仍按相同优先级回退。
	hidden := f.createParentAccount(t, "hidden@example.org", nil)
	inherited := f.createShadow(t, hidden, nil)
	_, err = f.tx.ExecContext(f.ctx, `
		UPDATE accounts SET
			extra = '{"email_address":"bad","email":"inherited@example.org"}',
			credentials = '{"email":"lower-priority@example.org"}'
		WHERE id = $1`, hidden)
	require.NoError(t, err)
	owner := f.createParentAccount(t, "owner-name@example.org", nil)
	byName := f.createShadow(t, owner, nil)
	deleted := f.createParentAccount(t, "deleted@example.org", nil)
	orphan := f.createShadow(t, deleted, nil)
	_, err = f.tx.ExecContext(f.ctx, `
		UPDATE accounts SET name = 'shadow-name@example.org' WHERE id IN ($1, $2)`, byName, orphan)
	require.NoError(t, err)
	_, err = f.tx.ExecContext(f.ctx, `UPDATE accounts SET deleted_at = NOW() WHERE id = $1`, deleted)
	require.NoError(t, err)

	got, err := svc.Batch(f.ctx, []int64{inherited, shadow, deleted, parent, inherited, orphan, byName, shadow})
	require.NoError(t, err)
	require.Equal(t, []appadmin.AccountEmail{
		{ID: inherited, Email: "inherited@example.org"},
		{ID: shadow, Email: "own@example.org"},
		{ID: parent, Email: "Primary+Tag@example.org"},
		{ID: orphan, Email: "shadow-name@example.org"},
		{ID: byName, Email: "owner-name@example.org"},
	}, got)
	require.Equal(t, 1, counter.queries)
}

func TestAccountBatchEmailsLimitAndReverseOrder(t *testing.T) {
	tx := testEntTx(t)
	ctx := t.Context()
	counter := &accountEmailQueryCounter{sqlExecutor: tx}
	svc := appadmin.NewAccountEmailService(newAccountRepositoryWithSQL(tx.Client(), counter, nil))
	var raw []byte
	require.NoError(t, scanSingleRow(ctx, tx, `
		WITH inserted AS (
			INSERT INTO accounts (name, platform, type, credentials)
			SELECT 'bulk-' || n, 'openai', 'oauth', jsonb_build_object('email', 'bulk-' || n || '@example.org')
			FROM generate_series(1, 501) n RETURNING id, credentials
		)
		SELECT jsonb_agg(jsonb_build_object('id', id, 'email', credentials->>'email') ORDER BY id DESC)
		FROM inserted`, nil, &raw))
	var expected []appadmin.AccountEmail
	require.NoError(t, json.Unmarshal(raw, &expected))
	require.Len(t, expected, 501)
	ids := make([]int64, len(expected))
	for i, row := range expected {
		ids[i] = row.ID
	}
	got, err := svc.Batch(ctx, ids[:500])
	require.NoError(t, err)
	require.Equal(t, expected[:500], got)
	require.Equal(t, 1, counter.queries)

	_, err = svc.Batch(ctx, ids)
	require.Error(t, err)
	require.Equal(t, 1, counter.queries, "超限应在查询前拒绝")
}
