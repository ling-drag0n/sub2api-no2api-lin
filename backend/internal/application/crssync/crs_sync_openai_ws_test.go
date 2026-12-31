//go:build unit

package crssync

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestCRSSyncOpenAIWSDefaultsOnlyOnCreation(t *testing.T) {
	for _, src := range []crsOpenAILongContextSource{
		{collection: "openaiOAuthAccounts", credentials: map[string]any{"access_token": "fixture"}},
		{collection: "openaiResponsesAccounts", credentials: map[string]any{"api_key": "fixture"}},
	} {
		t.Run(src.collection, func(t *testing.T) {
			repo := newCRSLongContextAccountRepo()
			require.Equal(t, 1, runCRSOpenAILongContextSync(t, repo, src).Created)
			account := repo.accounts["crs-openai-1"]
			require.Equal(t, domain.OpenAIWSIngressModeCtxPool, account.ResolveOpenAIResponsesWebSocketV2Mode("off"))
			require.True(t, account.IsOpenAIResponsesWebSocketV2Enabled())
			if account.IsOpenAIOAuth() {
				require.Equal(t, domain.OpenAIHTTPWSSessionModeOff, account.Extra[domain.OpenAIHTTPWSSessionModeExtraKey])
			}

			// 存量账号选择继承时，再同步不应补回新账号默认值。
			account.Extra = map[string]any{"crs_account_id": "crs-openai-1"}
			require.Equal(t, 1, runCRSOpenAILongContextSync(t, repo, src).Updated)
			updated := repo.accounts["crs-openai-1"]
			require.Equal(t, domain.OpenAIWSIngressModeOff, updated.ResolveOpenAIResponsesWebSocketV2Mode("off"))
			require.NotContains(t, updated.Extra, domain.OpenAIHTTPWSSessionModeExtraKey)
		})
	}
}
