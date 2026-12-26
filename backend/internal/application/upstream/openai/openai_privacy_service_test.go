package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFetchChatGPTAccountInfoKeepsSIWCWorkspaceWithoutPlanType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer opaque-siwc-token", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"accounts":{"acct-no-plan":{"account":{"account_id":"acct-no-plan","is_default":true}}}}`))
	}))
	defer server.Close()

	info := FetchChatGPTAccountInfo(context.Background(), newQuotaRedirectingFactory(server), "opaque-siwc-token", "", "")
	require.NotNil(t, info)
	require.Equal(t, "acct-no-plan", info.AccountID)
}
