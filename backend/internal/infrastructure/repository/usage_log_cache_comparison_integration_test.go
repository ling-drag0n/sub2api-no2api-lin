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
			UserID: u.ID, APIKeyID: keyID, AccountID: accountID, GroupID: groupID, Model: " model ", RequestedModel: "alias", RequestID: fmt.Sprintf("turn-%d", end),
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
	require.Equal(t, "model", d.Previous.Model)
	require.Equal(t, int64(100), d.Previous.TotalInput)
	require.Equal(t, int64(75), d.Previous.CacheRead)
	require.Equal(t, []string{"account", "route", "session", "tools"}, d.Changed)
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

	// 同一入站前缀经转换产生了不同的实际出站；会话头从有变无也必须能看见。
	before.DispatchAttempts, before.ClientPrefix, before.Session = 1, "client", "wire"
	before.Mode, before.KeySource = "full", "derived"
	insert(22, 23, first.ID, a.ID, nil, responses, before)
	current = before
	current.Session, current.Prefix, current.KeySource = "", "different", "none"
	current.Key, current.Tools, current.Format = "", "", "json"
	insert(24, 25, first.ID, b.ID, nil, responses, current)
	filter.RequestID = "turn-25"
	rows, _, err = repo.ListWithFilters(ctx, page, filter)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	d = rows[0].CacheComparison
	require.NotNil(t, d)
	require.Equal(t, "derived", d.Previous.KeySource)
	require.Contains(t, d.Unchanged, "client_prefix")
	require.ElementsMatch(t, []string{"account", "session", "key", "tools", "prefix", "format", "key_source"}, d.Changed)
	require.NotContains(t, d.Unchanged, "client_tools")

	// 账号原位换绑时 ID 和协议都可以不变，直接对比当时记录的授权路径。
	current.Route = "siwc_responses"
	insert(26, 27, first.ID, b.ID, nil, responses, current)
	filter.RequestID = "turn-27"
	rows, _, err = repo.ListWithFilters(ctx, page, filter)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	d = rows[0].CacheComparison
	require.NotNil(t, d)
	require.Equal(t, "native_responses", d.Previous.Route)
	require.Equal(t, []string{"route"}, d.Changed)
	require.Contains(t, d.Unchanged, "account")

	// 旧快照用空内容摘要表示未带键和工具，缺字段本身则没有采集证据。
	const empty = "e3b0c44298fc1c149afbf4c8"
	for i, tc := range []struct {
		old, next string
		changed   bool
	}{
		{"present", "", true},
		{empty, "", false},
		{empty, "present", true},
		{"", "present", false},
	} {
		tick := 30 + i*4
		legacy := domain.CacheObservation{Conversation: "upgrade", Key: tc.old, Tools: tc.old}
		insert(tick, tick+1, first.ID, b.ID, nil, responses, legacy)
		next := domain.CacheObservation{Conversation: "upgrade", DispatchAttempts: 1, Key: tc.next, Tools: tc.next}
		insert(tick+2, tick+3, first.ID, b.ID, nil, responses, next)
		filter.RequestID = fmt.Sprintf("turn-%d", tick+3)
		rows, _, err = repo.ListWithFilters(ctx, page, filter)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		d = rows[0].CacheComparison
		require.NotNil(t, d)
		if tc.changed {
			require.ElementsMatch(t, []string{"key", "tools"}, d.Changed, "case %d", i)
		} else {
			require.Empty(t, d.Changed, "case %d", i)
			require.Equal(t, []string{"account", "model"}, d.Unchanged, "case %d", i)
		}
	}
}
