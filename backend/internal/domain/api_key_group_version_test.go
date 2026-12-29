package domain

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAPIKeyGroupVersionTracksOnlyRoutingConfiguration(t *testing.T) {
	key := &APIKey{}
	unbound := key.GroupVersion()
	require.NotEmpty(t, unbound)
	id := int64(10)
	key.GroupID = &id
	legacy := key.GroupVersion()
	require.NotEqual(t, unbound, legacy)
	key.AssignGroup(&Group{ID: id})
	require.Equal(t, legacy, key.GroupVersion())
	key.GroupBindings = append(key.GroupBindings,
		APIKeyRuntimeGroupBinding{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: 11}},
		APIKeyRuntimeGroupBinding{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: 12}},
	)
	version := key.GroupVersion()
	require.NotEqual(t, legacy, version)
	key.Name, key.QuotaUsed = "renamed", 2
	key.GroupBindings[1].DisplayName = "备用组"
	key.GroupBindings[0].EffectiveRateMultiplier = 3
	require.Equal(t, version, key.GroupVersion())
	require.NoError(t, key.ExpectGroupVersion(&version))
	key.GroupBindings[1], key.GroupBindings[2] = key.GroupBindings[2], key.GroupBindings[1]
	require.NotEqual(t, version, key.GroupVersion())
	require.Equal(t, version, key.GroupWriteVersion)
	require.ErrorIs(t, key.ExpectGroupVersion(&version), ErrAPIKeyGroupConflict)
	empty := ""
	require.ErrorIs(t, key.ExpectGroupVersion(&empty), ErrAPIKeyGroupConflict)
	unlimited := key.GroupVersion()
	limit := 0.0
	key.GroupBindings[1].MaxRateMultiplier = &limit
	require.NotEqual(t, unlimited, key.GroupVersion())
	zero := key.GroupVersion()
	limit = 1.25
	require.NotEqual(t, zero, key.GroupVersion())
	require.NoError(t, key.ExpectGroupVersion(nil))
	require.Equal(t, key.GroupVersion(), key.GroupWriteVersion)
}

func TestAPIKeyAssignGroupPreservesApplicableCeiling(t *testing.T) {
	primary, fallback := &Group{ID: 10}, &Group{ID: 20}
	primaryLimit, fallbackLimit := 1.5, 1.25
	key := &APIKey{}
	key.SetGroupBindings([]APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: primary.ID, MaxRateMultiplier: &primaryLimit}},
		{APIKeyGroupBinding: APIKeyGroupBinding{GroupID: fallback.ID, MaxRateMultiplier: &fallbackLimit}},
	})
	key.AssignGroup(fallback)
	require.Len(t, key.GroupBindings, 1)
	require.Equal(t, fallbackLimit, *key.GroupBindings[0].MaxRateMultiplier)
	fallbackLimit = 9
	key.AssignGroup(primary)
	require.Equal(t, 1.25, *key.GroupBindings[0].MaxRateMultiplier)
}
