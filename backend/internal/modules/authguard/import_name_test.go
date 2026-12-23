package authguard

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImportAccountNameUsesEmailUnlessExplicitlyNamed(t *testing.T) {
	for _, test := range []struct {
		name, entryName, batchName, expected string
	}{
		{"default", "", "", "user@example.com-OpenAI OAuth"},
		{"blank", " \t ", "  ", "user@example.com-OpenAI OAuth"},
		{"entry overrides batch", " Custom account ", "Batch", "Custom account"},
		{"batch name", "", " Shared custom name ", "Shared custom name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, _, _, _, _ := newTestService(t)
			request := validImportRequest()
			request.Entries[0].Name = test.entryName
			request.Options.Name = test.batchName
			results, err := service.Import(t.Context(), 7, request)
			require.NoError(t, err)
			require.Len(t, results, 1)
			require.Empty(t, results[0].Reason)
			require.NotNil(t, results[0].Registration)
			require.Equal(t, test.expected, results[0].Registration.Name)
			require.Equal(t, test.expected, results[0].Registration.Draft.Name)

			retried, err := service.Import(t.Context(), 7, request)
			require.NoError(t, err)
			require.Empty(t, retried[0].Reason)
			require.Equal(t, results[0].Registration.ID, retried[0].Registration.ID)
			require.Equal(t, test.expected, retried[0].Registration.Name)
		})
	}
}

func TestImportDefaultNamesArePerEmail(t *testing.T) {
	service, _, _, _, _ := newTestService(t)
	request := validImportRequest()
	request.Entries[0].Name = ""
	request.Options.Name = ""
	second := request.Entries[0]
	second.Email = " OTHER@EXAMPLE.COM "
	request.Entries = append(request.Entries, second)
	results, err := service.Import(t.Context(), 7, request)
	require.NoError(t, err)
	require.Len(t, results, 2)
	for index, name := range []string{"user@example.com-OpenAI OAuth", "other@example.com-OpenAI OAuth"} {
		require.Empty(t, results[index].Reason)
		require.NotNil(t, results[index].Registration)
		require.Equal(t, name, results[index].Registration.Name)
		require.Equal(t, name, results[index].Registration.Draft.Name)
	}
}

func TestImportBindingKeepsExistingAccountName(t *testing.T) {
	service, _, _, accounts, _ := newTestService(t)
	request := validImportRequest()
	request.Entries[0].Name = ""
	request.Options.Name = ""
	registration, _ := importExisting(t, service, accounts, request)
	require.Equal(t, "existing", registration.Name)
	account, err := accounts.Get(t.Context(), 42)
	require.NoError(t, err)
	require.Equal(t, "existing", account.Name)
}
