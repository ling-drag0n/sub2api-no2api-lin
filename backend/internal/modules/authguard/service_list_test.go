package authguard

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServiceListNormalizesAccountIDsAndUsesUnpagedLookup(t *testing.T) {
	store := newFakeStore(StoredSettings{})
	service := NewService(store, nil, nil, nil, false)

	_, err := service.List(context.Background(), ListFilter{
		Page: 4, PageSize: 20, AccountIDs: []int64{17, 17, 23},
	})
	require.NoError(t, err)
	require.Len(t, store.listFilters, 1)
	require.Equal(t, ListFilter{Page: 1, PageSize: 100, AccountIDs: []int64{17, 23}}, store.listFilters[0])
}

func TestServiceListRejectsInvalidFilters(t *testing.T) {
	store := newFakeStore(StoredSettings{})
	service := NewService(store, nil, nil, nil, false)
	for reason, filter := range map[string]ListFilter{
		"invalid_binding":    {Binding: "unknown"},
		"invalid_job_status": {JobStatus: "unknown"},
		"invalid_recovery":   {Recovery: "unknown"},
	} {
		_, err := service.List(t.Context(), filter)
		require.EqualError(t, err, reason)
	}
	require.Empty(t, store.listFilters)
}

func TestServiceListRejectsInvalidAccountIDs(t *testing.T) {
	for _, test := range []struct {
		name string
		ids  []int64
	}{
		{name: "zero", ids: []int64{0}},
		{name: "negative", ids: []int64{-1}},
		{name: "too many unique", ids: func() []int64 {
			ids := make([]int64, 101)
			for i := range ids {
				ids[i] = int64(i + 1)
			}
			return ids
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newFakeStore(StoredSettings{})
			service := NewService(store, nil, nil, nil, false)
			_, err := service.List(context.Background(), ListFilter{AccountIDs: test.ids})
			require.EqualError(t, err, "invalid_account_ids")
			require.Empty(t, store.listFilters)
		})
	}
}
