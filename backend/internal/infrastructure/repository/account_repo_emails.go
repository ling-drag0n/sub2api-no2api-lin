package repository

import (
	"context"
	"database/sql"

	dbent "github.com/DR-lin-eng/sub2api-no2api/ent"
	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pgsql"
)

func NewAccountEmailRepository(client *dbent.Client, db *sql.DB) appadmin.AccountEmailRepository {
	return newAccountRepositoryWithSQL(client, db, nil)
}

// ListAccountEmailCandidates 单次投影本批及其母账号的邮箱候选，不预加载分组和出口。
func (r *accountRepository) ListAccountEmailCandidates(ctx context.Context, ids []int64) ([]appadmin.AccountEmailCandidates, error) {
	exec := r.sql
	if tx := dbent.TxFromContext(ctx); tx != nil {
		exec = tx
	}
	rows, err := exec.QueryContext(ctx, `
		SELECT a.id, COALESCE(a.extra->>'email_address', ''), COALESCE(a.extra->>'email', ''),
		       COALESCE(a.credentials->>'email', ''), a.name,
		       COALESCE(p.extra->>'email_address', ''), COALESCE(p.extra->>'email', ''),
		       COALESCE(p.credentials->>'email', ''), COALESCE(p.name, '')
		FROM accounts a
		LEFT JOIN accounts p ON p.id = a.parent_account_id AND p.deleted_at IS NULL
		WHERE a.id = ANY($1::bigint[]) AND a.deleted_at IS NULL`, pgsql.Array(ids))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	result := make([]appadmin.AccountEmailCandidates, 0, len(ids))
	for rows.Next() {
		var row appadmin.AccountEmailCandidates
		if err := rows.Scan(&row.ID,
			&row.Self.EmailAddress, &row.Self.ExtraEmail, &row.Self.CredentialEmail, &row.Self.Name,
			&row.Parent.EmailAddress, &row.Parent.ExtraEmail, &row.Parent.CredentialEmail, &row.Parent.Name,
		); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}
