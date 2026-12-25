package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	appaccounts "github.com/DR-lin-eng/sub2api-no2api/internal/application/accounts"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type passiveQuotaAdmin struct {
	*stubAdminService
	ids []int64
}

func (s *passiveQuotaAdmin) GetAccountsByIDs(_ context.Context, ids []int64) ([]*domain.Account, error) {
	s.ids = ids
	return []*domain.Account{
		{ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive, Schedulable: true,
			Extra: map[string]any{"auto_pause_5h_threshold": 0.9, "codex_5h_used_percent": 91.0, "private": "omit-me"}},
		{ID: 8, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey},
	}, nil
}

func TestGetOpenAIQuotaSnapshotsBatchReadsOnlyRequestedOAuth(t *testing.T) {
	svc := &passiveQuotaAdmin{}
	h := &AccountHandler{adminService: svc, accountUsageService: &appaccounts.AccountUsageService{}}
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"account_ids":[7,8,7]}`))
	h.GetOpenAIQuotaSnapshotsBatch(ctx)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, []int64{7, 8}, svc.ids)
	require.NotContains(t, rec.Body.String(), "omit-me")
	var reply struct {
		Data []openAIQuotaSnapshotBatchItem
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &reply))
	require.Len(t, reply.Data, 1)
	require.EqualValues(t, 7, reply.Data[0].ID)
	require.NotNil(t, reply.Data[0].QuotaPause)
	require.Equal(t, []string{"5h"}, reply.Data[0].QuotaPause.Windows)
	require.Contains(t, reply.Data[0].Extra, "codex_5h_reset_at")
	require.Nil(t, reply.Data[0].Extra["codex_5h_reset_at"])
}

func TestOpenAIQuotaObservationExtraUsesCodexAllowlist(t *testing.T) {
	extra := openAIQuotaObservationExtra(map[string]any{
		"codex_5h_used_percent":   91.0,
		"codex_usage_updated_at":  "2026-01-01T00:00:00Z",
		"codex_unrelated_private": "must not leave",
		"access_token":            "must not leave",
	})

	require.Equal(t, 91.0, extra["codex_5h_used_percent"])
	require.Equal(t, "2026-01-01T00:00:00Z", extra["codex_usage_updated_at"])
	_, ok := extra["codex_unrelated_private"]
	require.False(t, ok)
	_, ok = extra["access_token"]
	require.False(t, ok)
}

func TestOpenAIQuotaSnapshotBatchItemMissingWindowsMarshalAsNull(t *testing.T) {
	raw, err := json.Marshal(openAIQuotaSnapshotBatchItem{ID: 7})
	require.NoError(t, err)
	require.Contains(t, string(raw), `"five_hour":null`)
	require.Contains(t, string(raw), `"seven_day":null`)
}

func TestGetOpenAIQuotaSnapshotsBatchRejectsInvalidIDsBeforeLoadingServices(t *testing.T) {
	gin.SetMode(gin.TestMode)
	handler := &AccountHandler{}

	for _, payload := range []string{
		`{"account_ids":[0]}`,
		`{"account_ids":[-1]}`,
		`{"account_ids":[]}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/admin/accounts/openai-quota-snapshots/batch", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(rec)
		ctx.Request = req

		handler.GetOpenAIQuotaSnapshotsBatch(ctx)
		require.Equal(t, http.StatusBadRequest, rec.Code, payload)
	}
}

func TestGetOpenAIQuotaSnapshotsBatchRejectsMoreThanTwoHundredIDs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ids := make([]int64, 201)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	body, err := json.Marshal(openAIQuotaSnapshotBatchRequest{AccountIDs: ids})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/admin/accounts/openai-quota-snapshots/batch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(rec)
	ctx.Request = req

	(&AccountHandler{}).GetOpenAIQuotaSnapshotsBatch(ctx)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
}
