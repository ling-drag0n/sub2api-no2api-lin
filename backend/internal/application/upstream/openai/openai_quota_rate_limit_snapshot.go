package openai

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	infraerrors "github.com/DR-lin-eng/sub2api-no2api/internal/shared/errors"
)

// openAIQuotaRateLimitSnapshotKey is a managed account-extra field.  It keeps
// only the rate-limit portion of the last explicit App Server query so the
// admin list can render the known percentages before another upstream call.
const openAIQuotaRateLimitSnapshotKey = "codex_rate_limit_snapshot"

const maxOpenAIQuotaRateLimitSnapshotBytes = 64 * 1024

// CodexUsageExtraKeys 只包含上游额度观测，不含本站用量、计费和自动重置配置。
func CodexUsageExtraKeys() []string {
	return []string{
		openAIQuotaRateLimitSnapshotKey, openAIQuotaResetCreditsKey, OpenAIQuotaCreditsSnapshotKey,
		"codex_usage_updated_at", "codex_primary_over_secondary_percent",
		"codex_5h_observed_at", "codex_7d_observed_at",
		"codex_primary_used_percent", "codex_primary_reset_after_seconds", "codex_primary_window_minutes",
		"codex_secondary_used_percent", "codex_secondary_reset_after_seconds", "codex_secondary_window_minutes",
		"codex_5h_used_percent", "codex_5h_reset_after_seconds", "codex_5h_window_minutes", "codex_5h_reset_at",
		"codex_7d_used_percent", "codex_7d_reset_after_seconds", "codex_7d_window_minutes", "codex_7d_reset_at",
	}
}

// OpenAIRateLimitSnapshot is deliberately narrower than OpenAIQuotaUsage:
// server token activity and reset-credit details have their own lifecycles.
// Keeping the bucket map separate also prevents a refresh from persisting
// credentials or unrelated upstream response fields.
type OpenAIRateLimitSnapshot struct {
	ObservedAt           time.Time                                                 `json:"observed_at,omitzero"`
	FetchedAt            int64                                                     `json:"fetched_at"`
	RateLimit            *gatewayprotocol.OpenAIRateLimit                          `json:"rate_limit,omitempty"`
	RateLimitsByLimitID  map[string]gatewayprotocol.OpenAIAppServerRateLimitBucket `json:"rate_limits_by_limit_id,omitempty"`
	AdditionalRateLimits []gatewayprotocol.OpenAIAdditionalRateLimit               `json:"additional_rate_limits,omitempty"`
}

// 手查、用卡回读与实时推送按同一份数据同时生成展示桶和调度窗口。
func projectCodexUsage(target gatewayprotocol.OpenAIUsageSnapshotTarget, usage *gatewayprotocol.OpenAIQuotaUsage) (*OpenAIRateLimitSnapshot, map[string]any) {
	at := usage.ObservedAt
	if at.IsZero() {
		at = time.Unix(usage.FetchedAt, 0).UTC()
	}
	if target.AccountID != target.OwnerID {
		return projectSparkUsage(usage, at)
	}
	if len(usage.RateLimitsByLimitID) == 0 && usage.RateLimit == nil {
		return nil, nil
	}
	return &OpenAIRateLimitSnapshot{
		ObservedAt:          usage.ObservedAt,
		FetchedAt:           usage.FetchedAt,
		RateLimit:           usage.RateLimit,
		RateLimitsByLimitID: usage.RateLimitsByLimitID,
	}, codexMainWindowUpdates(usage, at)
}

// Spark 只保存自己的窗口。显式计量项优先，缺失时只选同名桶，不回退到母账号。
func projectSparkUsage(usage *gatewayprotocol.OpenAIQuotaUsage, at time.Time) (*OpenAIRateLimitSnapshot, map[string]any) {
	const id = "codex_bengalfox"
	for _, item := range usage.AdditionalRateLimits {
		if item.MeteredFeature == id && item.RateLimit != nil {
			return &OpenAIRateLimitSnapshot{
				ObservedAt:           usage.ObservedAt,
				FetchedAt:            usage.FetchedAt,
				AdditionalRateLimits: []gatewayprotocol.OpenAIAdditionalRateLimit{item},
			}, codexLimitWindowUpdates(item.RateLimit, at)
		}
	}
	if bucket, ok := usage.RateLimitsByLimitID[id]; ok {
		return &OpenAIRateLimitSnapshot{
			ObservedAt:          usage.ObservedAt,
			FetchedAt:           usage.FetchedAt,
			RateLimitsByLimitID: map[string]gatewayprotocol.OpenAIAppServerRateLimitBucket{id: bucket},
		}, codexLimitWindowUpdates(gatewayprotocol.AppServerRateLimitBucketToLegacy(&bucket), at)
	}
	return nil, nil
}

func codexMainWindowUpdates(usage *gatewayprotocol.OpenAIQuotaUsage, at time.Time) map[string]any {
	if usage == nil {
		return nil
	}
	limit := usage.RateLimit
	if bucket, ok := usage.RateLimitsByLimitID["codex"]; ok {
		limit = gatewayprotocol.AppServerRateLimitBucketToLegacy(&bucket)
	} else if len(usage.RateLimitsByLimitID) > 0 && limit != nil && !strings.EqualFold(limit.LimitID, "codex") {
		// 旧的展示字段可能来自按名称选中的第一个辅助桶，不能当成主额度。
		return nil
	}
	return codexLimitWindowUpdates(limit, at)
}

func codexLimitWindowUpdates(limit *gatewayprotocol.OpenAIRateLimit, at time.Time) map[string]any {
	if limit == nil || limit.PrimaryWindow == nil && limit.SecondaryWindow == nil {
		return nil
	}
	snapshot := &gatewayprotocol.OpenAICodexUsageSnapshot{UpdatedAt: at.UTC().Format(time.RFC3339Nano)}
	for i, window := range []*gatewayprotocol.OpenAIRateLimitWindow{limit.PrimaryWindow, limit.SecondaryWindow} {
		if window == nil {
			continue
		}
		percent, minutes, seconds := window.UsedPercent, int(window.LimitWindowSeconds/60), int(window.ResetAfterSeconds)
		resetAfter := &seconds
		if window.ResetAt > 0 {
			seconds = max(0, int(window.ResetAt-at.Unix()))
		} else if seconds == 0 && percent > 0 {
			// App Server 缺失重置时间不代表刚刚重置；明确过期的绝对时间仍按到期处理。
			resetAfter = nil
		}
		if i == 0 {
			snapshot.PrimaryUsedPercent, snapshot.PrimaryWindowMinutes, snapshot.PrimaryResetAfterSeconds = &percent, &minutes, resetAfter
		} else {
			snapshot.SecondaryUsedPercent, snapshot.SecondaryWindowMinutes, snapshot.SecondaryResetAfterSeconds = &percent, &minutes, resetAfter
		}
	}
	return gatewayprotocol.BuildCodexUsageExtraUpdates(snapshot, at)
}

// CacheRateLimitSnapshot 同一次条件写入更新展示桶、调度窗口和积分，不触碰故障状态。
func (s *OpenAIQuotaService) CacheRateLimitSnapshot(ctx context.Context, accountID int64, usage *gatewayprotocol.OpenAIQuotaUsage) error {
	if s == nil || s.accountRepo == nil {
		return infraerrors.New(
			http.StatusInternalServerError,
			"OPENAI_QUOTA_NOT_CONFIGURED",
			"openai quota account repository is not configured",
		)
	}

	repo, ok := s.accountRepo.(gatewayprotocol.OpenAIUsageSnapshotRepository)
	if !ok {
		return infraerrors.New(http.StatusInternalServerError, "OPENAI_QUOTA_NOT_CONFIGURED", "usage snapshot repository is not configured")
	}
	if usage == nil || usage.SnapshotTarget.AccountID != accountID {
		return errUsageOwnerChanged
	}
	snapshot, windows := projectCodexUsage(usage.SnapshotTarget, usage)
	if snapshot != nil {
		payload, err := json.Marshal(snapshot)
		if err != nil {
			return infraerrors.New(http.StatusInternalServerError, "OPENAI_QUOTA_SNAPSHOT_SERIALIZE_FAILED", "failed to serialize rate-limit snapshot").WithCause(err)
		}
		if len(payload) > maxOpenAIQuotaRateLimitSnapshotBytes {
			return infraerrors.New(http.StatusBadGateway, "OPENAI_QUOTA_SNAPSHOT_TOO_LARGE", "rate-limit snapshot exceeds the persistence limit")
		}
	}

	var value any
	if snapshot != nil {
		value = snapshot
	}
	updates := map[string]any{openAIQuotaRateLimitSnapshotKey: value}
	maps.Copy(updates, windows)
	updates[OpenAIQuotaCreditsSnapshotKey] = openAICreditsSnapshot{
		Credits:   parseOpenAICredits(usage.Credits),
		FetchedAt: usage.FetchedAt,
	}
	applied, err := repo.SaveOpenAIUsageSnapshot(ctx, usage.SnapshotTarget, updates)
	if err != nil {
		return infraerrors.New(
			http.StatusInternalServerError,
			"OPENAI_QUOTA_SNAPSHOT_CACHE_WRITE_FAILED",
			"failed to cache rate-limit snapshot",
		).WithCause(err)
	}
	if !applied {
		return errUsageOwnerChanged
	}
	return nil
}
