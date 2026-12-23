package accounts

import (
	"testing"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/stretchr/testify/require"
)

func qualityResult(id int64, name, status, answer, action string, tokens *int64, latency int64) appsettings.AccountInspectionAccountResult {
	return appsettings.AccountInspectionAccountResult{
		AccountID: id, Name: name, Type: "oauth",
		QualityStatus: status, QualityAnswerOutcome: answer, QualityAction: action,
		QualityReasoningTokens: tokens, QualityLatencyMs: latency,
	}
}

func TestFilterQualityResultsSupportsAllFieldsAndUnknownAction(t *testing.T) {
	tokens := int64(0)
	results := []appsettings.AccountInspectionAccountResult{
		qualityResult(3, "Gamma", "error", "error", "", nil, 300),
		qualityResult(1, "Alpha", "healthy", "passed", "none", &tokens, 100),
		qualityResult(2, "Beta", "queued", "uncertain", "auto_paused", nil, 200),
	}

	filtered := filterQualityResults(results, AccountInspectionListFilter{
		Status: "queued", Answer: "uncertain", Action: "all", Search: "2",
	})
	require.Equal(t, []int64{2}, accountIDs(filtered))

	filtered = filterQualityResults(results, AccountInspectionListFilter{Action: "none"})
	require.Equal(t, []int64{3, 1}, accountIDs(filtered))
	filtered = filterQualityResults(results, AccountInspectionListFilter{Search: "#2"})
	require.Equal(t, []int64{2}, accountIDs(filtered))
}

func TestSortQualityResultsPutsUnknownLastAndKeepsZeroTokensKnown(t *testing.T) {
	zero := int64(0)
	high := int64(12)
	results := []appsettings.AccountInspectionAccountResult{
		qualityResult(3, "Gamma", "healthy", "passed", "", nil, 300),
		qualityResult(1, "Alpha", "healthy", "passed", "", &zero, 100),
		qualityResult(2, "Beta", "healthy", "passed", "", &high, 200),
	}

	filtered := filterQualityResults(results, AccountInspectionListFilter{SortBy: "quality_reasoning_tokens", SortOrder: "asc"})
	require.Equal(t, []int64{1, 2, 3}, accountIDs(filtered))
	filtered = filterQualityResults(results, AccountInspectionListFilter{SortBy: "quality_reasoning_tokens", SortOrder: "desc"})
	require.Equal(t, []int64{2, 1, 3}, accountIDs(filtered))

	// 同值固定按 ID 升序，未知排序字段保持原顺序。
	filtered = filterQualityResults([]appsettings.AccountInspectionAccountResult{
		qualityResult(2, "same", "healthy", "", "", nil, 0),
		qualityResult(1, "same", "healthy", "", "", nil, 0),
	}, AccountInspectionListFilter{SortBy: "name", SortOrder: "desc"})
	require.Equal(t, []int64{1, 2}, accountIDs(filtered))
}

func TestQualityResultsSortBeforePagingAndKeepMissingDurationsLast(t *testing.T) {
	results := []appsettings.AccountInspectionAccountResult{
		qualityResult(1, "pending", "queued", "", "", nil, 0),
		qualityResult(2, "slow", "healthy", "passed", "", nil, 333),
		qualityResult(3, "running", "running", "passed", "", nil, 1),
		qualityResult(4, "fast", "healthy", "passed", "", nil, 22),
	}
	filter := AccountInspectionListFilter{SortBy: "quality_latency_ms", SortOrder: "asc", Page: 2, PageSize: 1}
	filtered := filterQualityResults(results, filter)
	require.Equal(t, []int64{4, 2, 1, 3}, accountIDs(filtered))
	page, _ := paginateInspectionResults(filtered, filter)
	require.Equal(t, []int64{2}, accountIDs(page.Items))
	require.Equal(t, 4, page.Total)
	filter.SortOrder = "desc"
	require.Equal(t, []int64{2, 4, 1, 3}, accountIDs(filterQualityResults(results, filter)))
	filter.SortBy = "unknown"
	require.Equal(t, []int64{1, 2, 3, 4}, accountIDs(filterQualityResults(results, filter)))
}

func TestPaginateInspectionResultsClampsOutOfRangePage(t *testing.T) {
	results := []appsettings.AccountInspectionAccountResult{
		qualityResult(1, "Alpha", "healthy", "", "", nil, 0),
		qualityResult(2, "Beta", "healthy", "", "", nil, 0),
	}
	page, _ := paginateInspectionResults(results, AccountInspectionListFilter{Page: 99, PageSize: 1})
	require.Equal(t, 2, page.Page)
	require.Equal(t, []int64{2}, accountIDs(page.Items))
}

func accountIDs(results []appsettings.AccountInspectionAccountResult) []int64 {
	ids := make([]int64, len(results))
	for i := range results {
		ids[i] = results[i].AccountID
	}
	return ids
}
