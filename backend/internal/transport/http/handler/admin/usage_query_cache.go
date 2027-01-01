package admin

import (
	"context"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
)

// 与 dashboard 查询缓存同款:30s TTL 进程内缓存,仅服务 /admin/usage/stats 读路径。
var usageStatsCache = newSnapshotCache(30 * time.Second)

type usageStatsCacheKeyData struct {
	StartTime             string `json:"start_time"`
	EndTime               string `json:"end_time"`
	UserID                int64  `json:"user_id"`
	APIKeyID              int64  `json:"api_key_id"`
	AccountID             int64  `json:"account_id"`
	GroupID               int64  `json:"group_id"`
	Model                 string `json:"model"`
	RequestID             string `json:"request_id,omitempty"`
	CacheRoute            string `json:"cache_route,omitempty"`
	CacheInput            string `json:"cache_input,omitempty"`
	CacheTransport        string `json:"cache_transport,omitempty"`
	CacheKeySource        string `json:"cache_key_source,omitempty"`
	CacheConversation     string `json:"cache_conversation,omitempty"`
	CacheMode             string `json:"cache_mode,omitempty"`
	CacheUpstreamModel    string `json:"cache_upstream_model,omitempty"`
	BillingMode           string `json:"billing_mode"`
	RequestType           *int16 `json:"request_type"`
	Stream                *bool  `json:"stream"`
	BillingType           *int8  `json:"billing_type"`
	UpstreamModelMismatch *bool  `json:"upstream_model_mismatch"`
	NativeCompactionV2    *bool  `json:"native_compaction_v2,omitempty"`
}

func usageStatsCacheKey(filters usagestats.UsageLogFilters) string {
	start := ""
	if filters.StartTime != nil {
		start = filters.StartTime.UTC().Format(time.RFC3339)
	}
	end := ""
	if filters.EndTime != nil {
		end = filters.EndTime.UTC().Format(time.RFC3339)
	}
	return mustMarshalDashboardCacheKey(usageStatsCacheKeyData{
		StartTime:             start,
		EndTime:               end,
		UserID:                filters.UserID,
		APIKeyID:              filters.APIKeyID,
		AccountID:             filters.AccountID,
		GroupID:               filters.GroupID,
		Model:                 filters.Model,
		RequestID:             filters.RequestID,
		CacheRoute:            filters.CacheRoute,
		CacheInput:            filters.CacheInput,
		CacheTransport:        filters.CacheTransport,
		CacheKeySource:        filters.CacheKeySource,
		CacheConversation:     filters.CacheConversation,
		CacheMode:             filters.CacheMode,
		CacheUpstreamModel:    filters.CacheUpstreamModel,
		BillingMode:           filters.BillingMode,
		RequestType:           filters.RequestType,
		Stream:                filters.Stream,
		BillingType:           filters.BillingType,
		UpstreamModelMismatch: filters.UpstreamModelMismatch,
		NativeCompactionV2:    filters.NativeCompactionV2,
	})
}

// getStatsCached 命中则返回缓存,未命中则回源 usageService 并写缓存。
func (h *UsageHandler) getStatsCached(ctx context.Context, filters usagestats.UsageLogFilters) (*usagestats.UsageStats, bool, error) {
	key := usageStatsCacheKey(filters)
	entry, hit, err := usageStatsCache.GetOrLoad(key, func() (any, error) {
		return h.usageService.GetStatsWithFilters(ctx, filters)
	})
	if err != nil {
		return nil, hit, err
	}
	stats, err := snapshotPayloadAs[*usagestats.UsageStats](entry.Payload)
	return stats, hit, err
}
