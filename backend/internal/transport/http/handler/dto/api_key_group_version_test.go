package dto

import (
	"encoding/json"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyGroupVersionAndLocalizedBindingNames(t *testing.T) {
	primary := &domain.Group{ID: 1, Name: "primary", I18n: domain.GroupI18n{"zh": {Name: "主组"}}}
	key := &domain.APIKey{Group: primary, GroupID: &primary.ID}
	key.GroupBindings = []domain.APIKeyRuntimeGroupBinding{
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: 1}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: 2}, DisplayName: "fallback", DisplayI18n: domain.GroupI18n{"zh": {Name: "备选组", Description: "internal"}}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: 3}, Group: &domain.Group{ID: 3, Name: "extra"}},
		{APIKeyGroupBinding: domain.APIKeyGroupBinding{GroupID: 4}},
	}
	dto := APIKeyFromService(key)
	require.Equal(t, map[int64]string{1: "primary", 2: "fallback", 3: "extra"}, dto.GroupBindingNames)
	require.Equal(t, key.GroupVersion(), dto.GroupVersion)
	dto.Localized("zh-CN")
	require.Equal(t, map[int64]string{1: "主组", 2: "备选组", 3: "extra"}, dto.GroupBindingNames)
	payload, err := json.Marshal(dto)
	require.NoError(t, err)
	require.Contains(t, string(payload), `"group_version":"`+key.GroupVersion()+`"`)
	require.Contains(t, string(payload), `"group_binding_names":{"1":"主组","2":"备选组","3":"extra"}`)
	require.NotContains(t, string(payload), "internal")
	require.NotContains(t, string(payload), "i18n")
	require.Equal(t, "primary", key.Group.Name)
	require.Nil(t, APIKeyFromService(&domain.APIKey{}).GroupBindingNames)
}
