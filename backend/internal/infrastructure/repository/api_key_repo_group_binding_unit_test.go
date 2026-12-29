package repository

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyGroupBindingsFromDomainNormalizesLegacyConflicts(t *testing.T) {
	limit := 0.8

	t.Run("empty bindings hydrate legacy primary", func(t *testing.T) {
		got := apiKeyGroupBindingsFromDomain(nil, ptrBindingInt64(9))
		require.Equal(t, []int64{9}, bindingIDs(got))
	})

	t.Run("legacy nil clears historical candidates", func(t *testing.T) {
		got := apiKeyGroupBindingsFromDomain([]domain.APIKeyGroupBinding{{GroupID: 2}}, nil)
		require.Empty(t, got)
	})

	t.Run("target already in candidates keeps target limit and drops stale order", func(t *testing.T) {
		got := apiKeyGroupBindingsFromDomain([]domain.APIKeyGroupBinding{{GroupID: 2}, {GroupID: 9, MaxRateMultiplier: &limit}}, ptrBindingInt64(9))
		require.Equal(t, []int64{9}, bindingIDs(got))
		require.NotNil(t, got[0].MaxRateMultiplier)
		require.Equal(t, limit, *got[0].MaxRateMultiplier)
	})

	t.Run("single stale candidate carries its limit to new primary", func(t *testing.T) {
		got := apiKeyGroupBindingsFromDomain([]domain.APIKeyGroupBinding{{GroupID: 2, MaxRateMultiplier: &limit}}, ptrBindingInt64(9))
		require.Equal(t, []int64{9}, bindingIDs(got))
		require.Equal(t, limit, *got[0].MaxRateMultiplier)
	})
}

func ptrBindingInt64(v int64) *int64 { return &v }

func bindingIDs(bindings []domain.APIKeyRuntimeGroupBinding) []int64 {
	ids := make([]int64, 0, len(bindings))
	for _, binding := range bindings {
		ids = append(ids, binding.GroupID)
	}
	return ids
}
