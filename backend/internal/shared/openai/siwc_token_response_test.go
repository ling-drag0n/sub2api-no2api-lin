package openai

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSIWCRefreshScopeOmissionSurvivesDurableReceipt(t *testing.T) {
	for _, test := range []struct {
		name, scope    string
		present, valid bool
	}{
		{name: "omitted", scope: "", valid: true},
		{name: "empty", scope: `,"scope":""`, present: true},
		{name: "null", scope: `,"scope":null`, present: true},
		{name: "reduced", scope: `,"scope":"openid profile"`, present: true},
		{name: "unchanged", scope: `,"scope":"` + SIWCScope + `"`, present: true, valid: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			var token TokenResponse
			require.NoError(t, json.Unmarshal([]byte(`{"access_token":"at","refresh_token":"rt","expires_in":3600`+test.scope+`}`), &token))
			require.Equal(t, test.present, token.ScopePresent)
			receipt, err := json.Marshal(token)
			require.NoError(t, err)
			var restored TokenResponse
			require.NoError(t, json.Unmarshal(receipt, &restored))
			require.Equal(t, test.present, restored.ScopePresent)
			err = ValidateSIWCRefreshTokenResponseWithPriorScope(&restored, SIWCScope)
			if test.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestSIWCTokenResponseRetainsNumericRefreshSchedule(t *testing.T) {
	var token TokenResponse
	err := json.Unmarshal([]byte(`{"access_token":"at","refresh_token":"replacement-rt","expires_in":3600,"earliest_refresh_at":1900000000}`), &token)
	require.NoError(t, err, "optional schedule encoding must not discard a rotating refresh token")
	require.Equal(t, "1900000000", token.EarliestRefreshAt)
	require.Equal(t, "replacement-rt", token.RefreshToken)
}
