//go:build unit

package crssync

import (
	"context"
	"testing"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/stretchr/testify/require"
)

type crsQualityQueue struct {
	appaccounts.QualityProbeQueue
	due []appaccounts.QualityProbeDue
}

func (q *crsQualityQueue) Schedule(_ context.Context, due []appaccounts.QualityProbeDue) error {
	q.due = append(q.due, due...)
	return nil
}

func TestCRSSyncSchedulesQualityProbeForNewAccountsOnly(t *testing.T) {
	for collection, credentials := range map[string]map[string]any{
		"openaiOAuthAccounts":     {"access_token": "fixture"},
		"openaiResponsesAccounts": {"api_key": "fixture"},
		"geminiOAuthAccounts":     {"refresh_token": "fixture"},
		"geminiApiKeyAccounts":    {"api_key": "fixture"},
	} {
		t.Run(collection, func(t *testing.T) {
			repo := newCRSLongContextAccountRepo()
			queue := &crsQualityQueue{}
			result := runCRSAccountSync(t, repo, collection, credentials, queue)
			require.Equal(t, 1, result.Created)
			require.Len(t, queue.due, 1)
			require.Equal(t, repo.accounts["crs-proxy-intent"].ID, queue.due[0].AccountID)
			result = runCRSAccountSync(t, repo, collection, credentials, queue)
			require.Equal(t, 1, result.Updated)
			require.Len(t, queue.due, 1)
		})
	}
}
