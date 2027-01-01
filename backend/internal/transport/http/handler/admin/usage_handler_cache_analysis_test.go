package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/billing"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type cacheAnalysisCapture struct {
	adminUsageRepoCapture
	filters     usagestats.UsageLogFilters
	granularity string
	location    string
}

func (s *cacheAnalysisCapture) GetCacheAnalysis(_ context.Context, f usagestats.UsageLogFilters, granularity string, loc *time.Location) ([]usagestats.CacheAnalysisBucket, error) {
	s.filters, s.granularity, s.location = f, granularity, loc.String()
	return []usagestats.CacheAnalysisBucket{{
		Time: *f.StartTime, Route: f.CacheRoute, Requests: 2, MissingRequests: 3, HistoricalRequests: 1,
		LongRequests: 1, TotalInput: 44000, CacheRead: 31000,
	}}, nil
}

func TestAdminUsageCacheAnalysisFilters(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &cacheAnalysisCapture{}
	h := NewUsageHandler(billing.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	r := gin.New()
	r.GET("/usage", h.List)
	r.GET("/usage/stats", h.Stats)
	r.GET("/usage/cache-analysis", h.CacheAnalysis)
	get := func(path string, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, code, w.Code, w.Body.String())
		return w.Body.String()
	}

	query := "?user_id=4&api_key_id=10&group_id=3&account_id=1&model=test&request_type=stream&stream=bad&billing_type=0&native_compaction_v2=false&cache_route=siwc_responses&cache_input=32k_100k&start_date=2026-03-08&end_date=2026-03-08&timezone=America/New_York&granularity=day&nocache=1"
	result := get("/usage/cache-analysis"+query, http.StatusOK)
	require.Contains(t, result, `"time":"2026-03-08T00:00:00-05:00"`)
	require.Contains(t, result, `"route":"siwc_responses"`)
	require.Contains(t, result, `"long_requests":1`)
	require.Contains(t, result, `"missing_requests":3`)
	require.Contains(t, result, `"historical_requests":1`)
	require.Equal(t, "America/New_York", repo.location)
	require.Equal(t, "day", repo.granularity)
	require.Equal(t, 23*time.Hour, repo.filters.EndTime.Sub(*repo.filters.StartTime))
	require.Nil(t, repo.filters.Stream)
	require.Equal(t, "32k_100k", repo.filters.CacheInput)
	get("/usage/stats"+query, http.StatusOK)
	require.Equal(t, repo.filters, repo.statsFilters)
	get("/usage"+query, http.StatusOK)
	require.Equal(t, repo.filters, repo.listFilters)
	get("/usage"+query+"&include_cache_diagnostics=1", http.StatusOK)
	require.True(t, repo.listFilters.IncludeCacheDiagnostics)

	get("/usage/cache-analysis?granularity=year", http.StatusBadRequest)
	for _, path := range []string{"/usage", "/usage/stats", "/usage/cache-analysis"} {
		get(path+"?cache_route=other", http.StatusBadRequest)
		get(path+"?cache_input=unknown", http.StatusBadRequest)
	}
}
