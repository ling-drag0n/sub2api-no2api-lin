//go:build integration

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/pagination"
	"github.com/stretchr/testify/require"
)

func TestUsageLogCacheComparison(t *testing.T) {
	ctx := context.Background()
	tx := testEntTx(t)
	client := tx.Client()
	repo := newUsageLogRepositoryWithSQL(client, tx)
	u := mustCreateUser(t, client, &domain.User{Email: "cache-compare@example.invalid"})
	first := mustCreateApiKey(t, client, &domain.APIKey{UserID: u.ID, Key: "first-cache", Name: "first"})
	second := mustCreateApiKey(t, client, &domain.APIKey{UserID: u.ID, Key: "second-cache", Name: "second"})
	a := mustCreateAccount(t, client, &domain.Account{Name: "before", Platform: "openai"})
	b := mustCreateAccount(t, client, &domain.Account{Name: "after", Platform: "openai"})
	group := mustCreateGroup(t, client, &domain.Group{Name: "other-cache-group"})
	base := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	point := func(n int) time.Time { return base.Add(time.Duration(n) * time.Second) }
	responses, chat := "/v1/responses", "/v1/chat/completions"
	insert := func(start, end int, keyID, accountID int64, groupID *int64, endpoint string, obs domain.CacheObservation) {
		t.Helper()
		obs.StartedAt = point(start).UnixMicro()
		obs.CompletedAt = point(end).UnixMicro()
		booked := point(end)
		if end == 2 {
			booked = point(11) // 这轮实际先结束，计费任务却晚于下一轮落账。
		}
		record := &domain.UsageLog{
			UserID: u.ID, APIKeyID: keyID, AccountID: accountID, GroupID: groupID, Model: "model", RequestID: fmt.Sprintf("turn-%d", end),
			InboundEndpoint: &endpoint, RequestType: domain.RequestTypeWSV2, CreatedAt: booked,
			CacheObservation: &obs, InputTokens: 20, CacheCreationTokens: 5, CacheReadTokens: 75,
		}
		ok, err := repo.Create(ctx, record)
		require.NoError(t, err)
		require.True(t, ok)
	}
	before := domain.CacheObservation{
		Conversation: "thread", Route: "native_responses", Transport: "http_ws", State: "hit",
		Key: "k", Tools: "t", Session: "s", Prefix: "p",
	}
	insert(1, 2, first.ID, a.ID, nil, responses, before)
	insert(2, 3, first.ID, a.ID, &group.ID, responses, before) // 其他分组
	insert(3, 4, second.ID, a.ID, nil, responses, before)      // 其他调用方
	insert(4, 5, first.ID, a.ID, nil, chat, before)            // 其他入口
	other := before
	other.Conversation = "unrelated"
	insert(5, 6, first.ID, a.ID, nil, responses, other)
	insert(6, 9, first.ID, a.ID, nil, responses, before) // 与本轮重叠
	current := before
	current.Route, current.Session, current.Tools, current.Prefix = "siwc_responses", "s2", "t2", ""
	insert(7, 10, first.ID, b.ID, nil, responses, current)
	filter := UsageLogFilters{APIKeyID: first.ID, AccountID: b.ID, IncludeCacheDiagnostics: true}
	page := pagination.PaginationParams{Page: 1, PageSize: 1}
	rows, _, err := repo.ListWithFilters(ctx, page, filter)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	d := rows[0].CacheComparison
	require.NotNil(t, d)
	require.Equal(t, "siwc_responses", rows[0].CacheObservation.Route)
	require.NotNil(t, d.Previous)
	require.Equal(t, point(2), d.Previous.CompletedAt)
	require.Equal(t, a.ID, d.Previous.AccountID)
	require.Equal(t, int64(100), d.Previous.TotalInput)
	require.Equal(t, int64(75), d.Previous.CacheRead)
	require.Equal(t, []string{"account", "session", "tools"}, d.Changed)
	require.Equal(t, []string{"key", "model", "transport"}, d.Unchanged)

	filter.IncludeCacheDiagnostics = false
	rows, _, err = repo.ListWithFilters(ctx, page, filter)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "hit", rows[0].CacheObservation.State)
	require.Nil(t, rows[0].CacheComparison)

	filter.IncludeCacheDiagnostics = true
	current.Conversation = ""
	insert(11, 12, first.ID, b.ID, nil, responses, current)
	filter.RequestID = "turn-12"
	rows, _, err = repo.ListWithFilters(ctx, page, filter)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].CacheObservation)
	require.Nil(t, rows[0].CacheComparison)

	// 极短的一轮起止时间相同，允许紧邻的上轮，但不能选中自己。
	for _, tc := range []struct{ end, previous int }{{20, 10}, {21, 20}} {
		insert(20, tc.end, first.ID, b.ID, nil, responses, before)
		filter.RequestID = fmt.Sprintf("turn-%d", tc.end)
		rows, _, err = repo.ListWithFilters(ctx, page, filter)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.NotNil(t, rows[0].CacheComparison)
		require.Equal(t, point(tc.previous), rows[0].CacheComparison.Previous.CompletedAt)
	}
}
