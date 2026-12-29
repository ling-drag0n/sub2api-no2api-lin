//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"

	dbmigrations "github.com/DR-lin-eng/sub2api-no2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyGroupMigrationRepairsAdminChangesAndInvalidatesCaches(t *testing.T) {
	tx := testTx(t)
	ctx := context.Background()
	migration, err := dbmigrations.FS.ReadFile("394_sync_api_key_group_bindings.sql")
	require.NoError(t, err)
	var user, oldGroup, target int64
	require.NoError(t, tx.QueryRowContext(ctx,
		"INSERT INTO users (email, password_hash) VALUES ('group-394@example.com', 'fixture') RETURNING id").Scan(&user))
	for name, id := range map[string]*int64{"old": &oldGroup, "target": &target} {
		require.NoError(t, tx.QueryRowContext(ctx,
			"INSERT INTO groups (name, platform, is_exclusive) VALUES ($1, 'openai', FALSE) RETURNING id", "group-394-"+name).Scan(id))
	}
	old := fmt.Sprintf(`[{"group_id":%d}]`, oldGroup)
	single := fmt.Sprintf(`[{"group_id":%d}]`, target)
	multi := fmt.Sprintf(`[{"group_id":%d},{"group_id":%d,"max_rate_multiplier":1.5}]`, oldGroup, target)
	cases := []struct {
		name            string
		primary         any
		expectedPrimary any
		before, after   string
	}{
		{"moved", target, target, old, single},
		{"legacy", target, target, "[]", single},
		{"unbound", nil, nil, old, "[]"},
		{"unbound-multi", nil, nil, multi, "[]"},
		{"already-unbound", nil, nil, "[]", "[]"},
		{"unchanged", oldGroup, oldGroup, multi, multi},
		{"promoted", target, target, multi, fmt.Sprintf(`[{"group_id":%d,"max_rate_multiplier":1.5}]`, target)},
		{"single-with-limit", target, target, fmt.Sprintf(`[{"group_id":%d,"max_rate_multiplier":2}]`, oldGroup), fmt.Sprintf(`[{"group_id":%d,"max_rate_multiplier":2}]`, target)},
	}
	for _, tc := range cases {
		_, err := tx.ExecContext(ctx, `INSERT INTO api_keys (user_id, name, key, group_id, group_bindings)
			VALUES ($1, $2::text, 'fixture-394-' || $2::text, $3, $4::jsonb)`, user, tc.name, tc.primary, tc.before)
		require.NoError(t, err)
	}
	count := func(name string) int {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM auth_cache_invalidation_outbox
			WHERE cache_key=encode(sha256(convert_to('fixture-394-' || $1, 'UTF8')), 'hex')`, name).Scan(&n))
		return n
	}
	for range 2 {
		_, err := tx.ExecContext(ctx, string(migration))
		require.NoError(t, err)
	}
	for _, tc := range cases {
		var sameID bool
		var bindings string
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT group_id IS NOT DISTINCT FROM $3::bigint, group_bindings::text
			FROM api_keys WHERE user_id=$1 AND name=$2`, user, tc.name, tc.expectedPrimary).Scan(&sameID, &bindings))
		require.True(t, sameID, tc.name)
		require.JSONEq(t, tc.after, bindings, tc.name)
		var archived int
		require.NoError(t, tx.QueryRowContext(ctx, `SELECT count(*) FROM api_key_group_binding_repairs r
			JOIN api_keys k ON r.api_key_id=k.id WHERE k.user_id=$1 AND k.name=$2
			AND r.previous_group_id IS NOT DISTINCT FROM $3::bigint AND r.previous_group_bindings=$4::jsonb`,
			user, tc.name, tc.primary, tc.before).Scan(&archived))
		if tc.before == multi && tc.before != tc.after {
			require.Equal(t, 1, archived, tc.name)
		} else {
			require.Zero(t, archived, tc.name)
		}
		if tc.primary == tc.expectedPrimary && tc.before == tc.after {
			require.Zero(t, count(tc.name))
		} else {
			require.Equal(t, 1, count(tc.name), tc.name)
		}
	}
	// 受限公开分组出现在备选位置时，授予和撤销权限都必须清理鉴权快照。
	_, err = tx.ExecContext(ctx, "UPDATE users SET restrict_public_groups=TRUE WHERE id=$1", user)
	require.NoError(t, err)
	require.Equal(t, 1, count("unchanged"))
	_, err = tx.ExecContext(ctx, "INSERT INTO user_allowed_groups(user_id,group_id) VALUES ($1,$2)", user, target)
	require.NoError(t, err)
	require.Equal(t, 2, count("unchanged"))
	_, err = tx.ExecContext(ctx, "DELETE FROM user_allowed_groups WHERE user_id=$1 AND group_id=$2", user, target)
	require.NoError(t, err)
	require.Equal(t, 3, count("unchanged"))
}
