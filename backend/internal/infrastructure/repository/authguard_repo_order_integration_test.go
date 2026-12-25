//go:build integration

package repository

import (
	"sort"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/modules/authguard"
	"github.com/stretchr/testify/require"
)

func TestAuthorizationGuardIntegration_ListRegistrationOrder(t *testing.T) {
	f := newAuthGuardIntegrationFixture(t, false)
	old, _ := f.createRegistration(t, nil, "old", "import", "succeeded", "done")
	tied, _ := f.createRegistration(t, nil, "tied", "import", "succeeded", "done")
	newest, _ := f.createRegistration(t, nil, "new", "import", "succeeded", "done")

	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	createdAt := map[string]time.Time{
		old.ID:    base,
		tied.ID:   base,
		newest.ID: base.Add(time.Minute),
	}
	updatedAt := map[string]time.Time{
		old.ID:    base,
		tied.ID:   base.Add(2 * time.Minute),
		newest.ID: base.Add(time.Minute),
	}
	for id, created := range createdAt {
		_, err := integrationDB.ExecContext(f.ctx, `
			UPDATE external_authorization_registrations
			   SET created_at=$1, updated_at=$2
			 WHERE id=$3
		`, created, updatedAt[id], id)
		require.NoError(t, err)
	}

	listIDs := func(filter authguard.ListFilter) []string {
		page, err := f.store.ListRegistrations(f.ctx, filter)
		require.NoError(t, err)
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		return ids
	}

	tieIDs := []string{old.ID, tied.ID}
	sort.Strings(tieIDs)
	wantCreatedDesc := append([]string{newest.ID}, tieIDs...)
	require.Equal(t, wantCreatedDesc, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 3, Search: f.prefix,
	}))
	require.Equal(t, wantCreatedDesc, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 3, Search: f.prefix,
	}))
	require.Equal(t, wantCreatedDesc, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 3, Search: f.prefix, SortBy: "unknown",
	}))

	_, err := integrationDB.ExecContext(f.ctx, `
		UPDATE external_authorization_registrations
		   SET updated_at=$1
		 WHERE id=$2
	`, base.Add(3*time.Minute), old.ID)
	require.NoError(t, err)
	require.Equal(t, wantCreatedDesc, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 3, Search: f.prefix,
	}))

	require.Equal(t, []string{tieIDs[0], tieIDs[1], newest.ID}, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 3, Search: f.prefix, SortBy: "created_at", SortOrder: "asc",
	}))
	require.Equal(t, []string{old.ID, tied.ID, newest.ID}, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 3, Search: f.prefix, SortBy: "updated_at", SortOrder: "desc",
	}))
	require.Equal(t, []string{newest.ID}, listIDs(authguard.ListFilter{
		Page: 1, PageSize: 1, Search: f.prefix,
	}))
}
