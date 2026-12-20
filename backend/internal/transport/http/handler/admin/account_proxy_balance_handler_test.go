package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	appadmin "github.com/DR-lin-eng/sub2api-no2api/internal/application/admin"
	"github.com/DR-lin-eng/sub2api-no2api/internal/application/idempotency"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type balanceHandlerRepo struct {
	snapshot appadmin.ProxyBalanceSnapshot
	applies  int
	onApply  func(context.Context)
}

func TestAccountProxyBalancePickerOmitsCredentials(t *testing.T) {
	h := NewProxyHandler(&stubAdminService{proxies: []domain.Proxy{{
		ID: 1, Name: "edge", Host: "edge.example", Protocol: "http", Port: 8080,
		Status: domain.StatusActive, HealthStatus: domain.ProxyHealthHealthy,
		Username: "private-user", Password: "private-secret", LastHealthError: "private-body",
	}}})
	router := gin.New()
	router.GET("/all", h.GetAll)
	for _, path := range []string{"/all?view=assignment", "/all?view=assignment&with_count=true"} {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var res struct{ Data []map[string]any }
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
		require.Len(t, res.Data, 1)
		require.Equal(t, map[string]any{
			"id": float64(1), "name": "edge", "host": "edge.example", "protocol": "http", "port": float64(8080),
			"status": "active", "health_status": "healthy", "expires_at": nil,
		}, res.Data[0])
	}
}

func TestAccountProxyBalancePickerFiltersByServerTimeAndHealth(t *testing.T) {
	past, future := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	h := NewProxyHandler(&stubAdminService{proxies: []domain.Proxy{
		{ID: 1, Status: domain.StatusActive, HealthStatus: domain.ProxyHealthHealthy, ExpiresAt: &past},
		{ID: 2, Status: domain.StatusActive, HealthStatus: domain.ProxyHealthUnknown, ExpiresAt: &future},
		{ID: 3, Status: domain.StatusActive, HealthStatus: domain.ProxyHealthDegraded},
		{ID: 4, Status: domain.StatusActive, HealthStatus: domain.ProxyHealthUnhealthy},
		{ID: 5, Status: domain.ProxyStatusInactive, HealthStatus: domain.ProxyHealthHealthy},
	}})
	router := gin.New()
	router.GET("/all", h.GetAll)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/all?view=assignment", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var res struct{ Data []struct{ ID int64 } }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &res))
	require.Len(t, res.Data, 1)
	require.EqualValues(t, 2, res.Data[0].ID)
}

func (r *balanceHandlerRepo) ReadProxyBalance(_ context.Context, _, _ []int64) (*appadmin.ProxyBalanceSnapshot, error) {
	return &r.snapshot, nil
}

func (r *balanceHandlerRepo) ApplyProxyBalance(ctx context.Context, _, _ []int64, decide appadmin.ProxyBalanceDecision) error {
	plan, err := decide(&r.snapshot)
	if err == nil && len(plan.Changes) > 0 {
		if r.onApply != nil {
			r.onApply(ctx)
		}
		r.applies++
		r.snapshot.Accounts[0].ProxyID = plan.Changes[0].ProxyID
		r.snapshot.Loads[0].Before++
	}
	return err
}

func TestAccountProxyBalanceHTTPPreviewApplyAndReplay(t *testing.T) {
	previous := idempotency.DefaultIdempotencyCoordinator()
	t.Cleanup(func() { idempotency.SetDefaultIdempotencyCoordinator(previous) })
	idempotency.SetDefaultIdempotencyCoordinator(idempotency.NewIdempotencyCoordinator(newMemoryIdempotencyRepoStub(), idempotency.DefaultIdempotencyConfig()))
	repo := &balanceHandlerRepo{snapshot: appadmin.ProxyBalanceSnapshot{
		Accounts:      []domain.ProxyBalanceAccount{{ID: 7}},
		Loads:         []domain.ProxyBalanceLoad{{ProxyID: 10}},
		Targets:       []appadmin.ProxyBalanceTarget{{ID: 10, Name: "edge", Protocol: "http", Host: "127.0.0.1", Port: 8000}},
		ProxyVersions: []string{"private-version"},
	}}
	h := NewAccountProxyBalanceHandler(appadmin.NewAccountProxyBalanceService(repo, nil))
	router := gin.New()
	router.POST("/preview", h.Preview)
	router.POST("/apply", h.Apply)
	body := gin.H{"account_ids": []int64{7}, "proxy_ids": []int64{10}, "mode": "unbound"}
	var disconnect context.CancelFunc
	request := func(path, key string) *httptest.ResponseRecorder {
		payload, err := json.Marshal(body)
		require.NoError(t, err)
		rec := httptest.NewRecorder()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		disconnect = cancel
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		router.ServeHTTP(rec, req)
		return rec
	}

	require.Equal(t, 400, request("/apply", "missing-plan").Code)
	preview := request("/preview", "")
	require.Equal(t, 200, preview.Code)
	var result struct{ Data appadmin.ProxyBalancePreview }
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &result))
	require.Equal(t, 1, result.Data.Changed)
	require.Equal(t, repo.snapshot.Targets, result.Data.Targets)
	require.NotContains(t, preview.Body.String(), "private-version")
	require.Len(t, result.Data.PlanToken, 64)
	require.NotContains(t, preview.Body.String(), "account_ids")
	body["plan_token"] = result.Data.PlanToken
	require.Equal(t, 400, request("/apply", "").Code)
	require.Zero(t, repo.applies)
	repo.onApply = func(ctx context.Context) {
		disconnect()
		require.NoError(t, ctx.Err(), "客户端断开后应继续记录已确认批次的结果")
		_, bounded := ctx.Deadline()
		require.True(t, bounded)
	}
	first := request("/apply", "balance-operation-1")
	require.Equal(t, 200, first.Code, first.Body.String())
	require.Contains(t, first.Body.String(), `"changed":1`)
	replay := request("/apply", "balance-operation-1")
	require.Equal(t, 200, replay.Code, replay.Body.String())
	require.Equal(t, "true", replay.Header().Get("X-Idempotency-Replayed"))
	stale := request("/apply", "balance-operation-2")
	require.Equal(t, 409, stale.Code, stale.Body.String())
	require.Contains(t, stale.Body.String(), "PROXY_BALANCE_STALE")
	require.Equal(t, 1, repo.applies)
}
