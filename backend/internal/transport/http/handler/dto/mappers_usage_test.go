package dto

import (
	"encoding/json"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

func TestUsageLogFromService_CacheDiagnosticIsAdminOnly(t *testing.T) {
	t.Parallel()

	log := &domain.UsageLog{
		CacheObservation: &domain.CacheObservation{
			Conversation: "digest-conversation", Session: "digest-session", Key: "digest-key",
			Tools: "digest-tools", Prefix: "digest-prefix",
			Route: "siwc_responses", State: "hit", CompletedAt: 1_000_001,
		},
		CacheComparison: &domain.CacheComparison{Changed: []string{"session"}},
	}
	fields := func(dto any) map[string]json.RawMessage {
		t.Helper()
		raw, err := json.Marshal(dto)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "digest-")
		var result map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(raw, &result))
		require.NotContains(t, result, "cache_observation")
		return result
	}
	require.NotContains(t, fields(UsageLogFromService(log)), "cache_diagnostic")
	admin := fields(UsageLogFromServiceAdmin(log))
	require.JSONEq(t, `{"route":"siwc_responses","state":"hit","completed_at":"1970-01-01T00:00:01.000001Z","changed":["session"]}`, string(admin["cache_diagnostic"]))

	// 导出只读本轮，不应为区分“未上报”和零命中去加载上轮。
	log.CacheComparison = nil
	log.CacheObservation.CompletedAt = 0
	log.CacheObservation.State = "absent"
	admin = fields(UsageLogFromServiceAdmin(log))
	require.JSONEq(t, `{"route":"siwc_responses","state":"absent"}`, string(admin["cache_diagnostic"]))
	log.CacheObservation = &domain.CacheObservation{
		Route: "siwc_responses", State: "zero", Transport: "http_http",
		Session: "digest-session", Key: "digest-key", ClientTools: "digest-tools",
		ClientPrefix: "digest-first", ClientInstructions: "digest-instructions", Format: "digest-format",
		DispatchAttempts: 1, KeySource: "none", Mode: "full", StickyHit: "none",
		Upstream: &domain.UpstreamCacheDiagnostics{Type: "unavailable"},
	}
	require.NotContains(t, fields(UsageLogFromService(log)), "cache_diagnostic")
	admin = fields(UsageLogFromServiceAdmin(log))
	require.JSONEq(t, `{"route":"siwc_responses","state":"zero","transport":"http_http","identified":false,
		"client_key_present":false,"session_present":true,"key_source":"none","dispatch_attempts":1,
		"mode":"full","sticky_hit":"none","account_switches":0,"upstream":{"type":"unavailable"}}`, string(admin["cache_diagnostic"]))
	log.CacheObservation = nil
	require.NotContains(t, fields(UsageLogFromServiceAdmin(log)), "cache_diagnostic")
}

func TestUsageLogFromService_IncludesOpenAIWSMode(t *testing.T) {
	t.Parallel()

	wsLog := &service.UsageLog{
		RequestID:    "req_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: true,
	}
	httpLog := &service.UsageLog{
		RequestID:    "resp_1",
		Model:        "gpt-5.3-codex",
		OpenAIWSMode: false,
	}

	require.True(t, UsageLogFromService(wsLog).OpenAIWSMode)
	require.False(t, UsageLogFromService(httpLog).OpenAIWSMode)
	require.True(t, UsageLogFromServiceAdmin(wsLog).OpenAIWSMode)
	require.False(t, UsageLogFromServiceAdmin(httpLog).OpenAIWSMode)
}

func TestUsageLogFromService_PrefersRequestTypeForLegacyFields(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:    "req_2",
		Model:        "gpt-5.3-codex",
		RequestType:  service.RequestTypeWSV2,
		Stream:       false,
		OpenAIWSMode: false,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "ws_v2", userDTO.RequestType)
	require.True(t, userDTO.Stream)
	require.True(t, userDTO.OpenAIWSMode)
	require.Equal(t, "ws_v2", adminDTO.RequestType)
	require.True(t, adminDTO.Stream)
	require.True(t, adminDTO.OpenAIWSMode)
}

func TestUsageCleanupTaskFromService_RequestTypeMapping(t *testing.T) {
	t.Parallel()

	requestType := int16(service.RequestTypeStream)
	task := &service.UsageCleanupTask{
		ID:     1,
		Status: service.UsageCleanupStatusPending,
		Filters: service.UsageCleanupFilters{
			RequestType: &requestType,
		},
	}

	dtoTask := UsageCleanupTaskFromService(task)
	require.NotNil(t, dtoTask)
	require.NotNil(t, dtoTask.Filters.RequestType)
	require.Equal(t, "stream", *dtoTask.Filters.RequestType)
}

func TestRequestTypeStringPtrNil(t *testing.T) {
	t.Parallel()
	require.Nil(t, requestTypeStringPtr(nil))
}

func TestUsageLogFromService_IncludesServiceTierForUserAndAdmin(t *testing.T) {
	t.Parallel()

	serviceTier := "priority"
	inboundEndpoint := "/v1/chat/completions"
	upstreamEndpoint := "/v1/responses"
	log := &service.UsageLog{
		RequestID:             "req_3",
		Model:                 "gpt-5.4",
		ServiceTier:           &serviceTier,
		InboundEndpoint:       &inboundEndpoint,
		UpstreamEndpoint:      &upstreamEndpoint,
		AccountRateMultiplier: f64Ptr(1.5),
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.NotNil(t, userDTO.ServiceTier)
	require.Equal(t, serviceTier, *userDTO.ServiceTier)
	require.NotNil(t, userDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *userDTO.InboundEndpoint)
	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "upstream_endpoint")
	require.NotNil(t, adminDTO.ServiceTier)
	require.Equal(t, serviceTier, *adminDTO.ServiceTier)
	require.NotNil(t, adminDTO.InboundEndpoint)
	require.Equal(t, inboundEndpoint, *adminDTO.InboundEndpoint)
	require.NotNil(t, adminDTO.UpstreamEndpoint)
	require.Equal(t, upstreamEndpoint, *adminDTO.UpstreamEndpoint)
	require.NotNil(t, adminDTO.AccountRateMultiplier)
	require.InDelta(t, 1.5, *adminDTO.AccountRateMultiplier, 1e-12)
}

func TestUsageLogFromService_UsesRequestedModelAndKeepsUpstreamAdminOnly(t *testing.T) {
	t.Parallel()

	upstreamModel := "claude-sonnet-4-20250514"
	upstreamResponseModel := "claude-sonnet-4-20250513"
	upstreamModelMismatch := true
	log := &service.UsageLog{
		RequestID:             "req_4",
		Model:                 upstreamModel,
		RequestedModel:        "claude-sonnet-4",
		UpstreamModel:         &upstreamModel,
		UpstreamResponseModel: &upstreamResponseModel,
		UpstreamModelMismatch: &upstreamModelMismatch,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "claude-sonnet-4", userDTO.Model)
	require.Equal(t, "claude-sonnet-4", adminDTO.Model)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "upstream_model")
	require.NotContains(t, string(userJSON), "upstream_response_model")
	require.NotContains(t, string(userJSON), "upstream_model_mismatch")

	adminJSON, err := json.Marshal(adminDTO)
	require.NoError(t, err)
	require.Contains(t, string(adminJSON), `"upstream_model":"claude-sonnet-4-20250514"`)
	require.Contains(t, string(adminJSON), `"upstream_response_model":"claude-sonnet-4-20250513"`)
	require.Contains(t, string(adminJSON), `"upstream_model_mismatch":true`)
}

func TestUsageLogFromService_KeepsUserBillingAndIPWithoutAdminCostFields(t *testing.T) {
	t.Parallel()

	ipAddress := "203.0.113.10"
	accountRateMultiplier := 1.5
	accountStatsCost := 0.21
	log := &service.UsageLog{
		RequestID:             "req_user_visible_billing",
		Model:                 "gpt-5.4",
		InputCost:             0.01,
		OutputCost:            0.02,
		CacheCreationCost:     0.03,
		CacheReadCost:         0.04,
		TotalCost:             0.10,
		ActualCost:            0.08,
		RateMultiplier:        0.8,
		IPAddress:             &ipAddress,
		AccountRateMultiplier: &accountRateMultiplier,
		AccountStatsCost:      &accountStatsCost,
	}

	userDTO := UsageLogFromService(log)
	require.Equal(t, 0.01, userDTO.InputCost)
	require.Equal(t, 0.02, userDTO.OutputCost)
	require.Equal(t, 0.03, userDTO.CacheCreationCost)
	require.Equal(t, 0.04, userDTO.CacheReadCost)
	require.Equal(t, 0.10, userDTO.TotalCost)
	require.Equal(t, 0.08, userDTO.ActualCost)
	require.Equal(t, 0.8, userDTO.RateMultiplier)
	require.NotNil(t, userDTO.IPAddress)
	require.Equal(t, ipAddress, *userDTO.IPAddress)

	userJSON, err := json.Marshal(userDTO)
	require.NoError(t, err)
	require.NotContains(t, string(userJSON), "account_rate_multiplier")
	require.NotContains(t, string(userJSON), "account_stats_cost")
	require.NotContains(t, string(userJSON), "account_cost")
}

func TestAdminUsageCacheModelMatchesStoredModel(t *testing.T) {
	log := &service.UsageLog{RequestedModel: "alias", Model: " mapped "}
	require.Equal(t, "alias", UsageLogFromService(log).Model)
	admin := UsageLogFromServiceAdmin(log)
	require.Equal(t, "alias", admin.Model)
	require.NotNil(t, admin.UpstreamModel)
	require.Equal(t, "mapped", *admin.UpstreamModel)
	require.Nil(t, log.UpstreamModel)
	log.Model = "mapped"
	log.RequestedModel = log.Model
	require.Nil(t, UsageLogFromServiceAdmin(log).UpstreamModel)
}

func TestUsageLogFromService_FallsBackToLegacyModelWhenRequestedModelMissing(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID: "req_legacy",
		Model:     "claude-3",
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	require.Equal(t, "claude-3", userDTO.Model)
	require.Equal(t, "claude-3", adminDTO.Model)
}

func TestUsageLogFromService_IncludesImageBillingMetadataForUserAndAdmin(t *testing.T) {
	t.Parallel()

	imageSize := "4K"
	inputSize := "1024x1024"
	outputSize := "3840x2160"
	source := "output"
	log := &service.UsageLog{
		RequestID:          "req_image_metadata",
		Model:              "gpt-image-2",
		ImageCount:         2,
		ImageSize:          &imageSize,
		ImageInputSize:     &inputSize,
		ImageOutputSize:    &outputSize,
		ImageSizeSource:    &source,
		ImageSizeBreakdown: map[string]int{"4K": 2},
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	for _, got := range []*UsageLog{userDTO, &adminDTO.UsageLog} {
		require.Equal(t, 2, got.ImageCount)
		require.NotNil(t, got.ImageSize)
		require.Equal(t, imageSize, *got.ImageSize)
		require.NotNil(t, got.ImageInputSize)
		require.Equal(t, inputSize, *got.ImageInputSize)
		require.NotNil(t, got.ImageOutputSize)
		require.Equal(t, outputSize, *got.ImageOutputSize)
		require.NotNil(t, got.ImageSizeSource)
		require.Equal(t, source, *got.ImageSizeSource)
		require.Equal(t, map[string]int{"4K": 2}, got.ImageSizeBreakdown)
	}
}

func TestUsageLogFromService_PreservesHistoricalMissingImageSize(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{
		RequestID:  "req_legacy_image_missing_size",
		Model:      "gpt-image-2",
		ImageCount: 1,
		ImageSize:  nil,
	}

	dto := UsageLogFromService(log)
	require.Equal(t, 1, dto.ImageCount)
	require.Nil(t, dto.ImageSize)
	require.Nil(t, dto.ImageInputSize)
	require.Nil(t, dto.ImageOutputSize)
	require.Nil(t, dto.ImageSizeSource)
	require.Nil(t, dto.ImageSizeBreakdown)

	body, err := json.Marshal(dto)
	require.NoError(t, err)
	require.Contains(t, string(body), `"image_size":null`)
	require.NotContains(t, string(body), `"image_size":"2K"`)
}

func TestUsageLogFromService_IncludesVideoBillingMetadataForUserAndAdmin(t *testing.T) {
	t.Parallel()

	resolution := "720p"
	durationSeconds := 10
	log := &service.UsageLog{
		RequestID:            "req_video_metadata",
		Model:                "grok-imagine-video",
		VideoCount:           2,
		VideoResolution:      &resolution,
		VideoDurationSeconds: &durationSeconds,
	}

	userDTO := UsageLogFromService(log)
	adminDTO := UsageLogFromServiceAdmin(log)

	for _, got := range []*UsageLog{userDTO, &adminDTO.UsageLog} {
		require.Equal(t, 2, got.VideoCount)
		require.Equal(t, "720p", *got.VideoResolution)
		require.Equal(t, 10, *got.VideoDurationSeconds)
	}
}

func f64Ptr(value float64) *float64 {
	return &value
}

func TestUsageLogReasoningEffortShowsRequestedAndAdminUpstream(t *testing.T) {
	t.Parallel()

	requested, forwarded := "xhigh", "medium"
	log := &service.UsageLog{RequestID: "req_effort", Model: "gpt-5", ReasoningEffort: &forwarded, RequestedReasoningEffort: &requested}

	user := UsageLogFromService(log)
	require.Equal(t, "xhigh", *user.ReasoningEffort)

	admin := UsageLogFromServiceAdmin(log)
	require.Equal(t, "xhigh", *admin.ReasoningEffort)
	require.Equal(t, "medium", *admin.UpstreamReasoningEffort)

	unchanged := &service.UsageLog{RequestID: "req_plain", Model: "gpt-5", ReasoningEffort: &forwarded}
	require.Equal(t, "medium", *UsageLogFromService(unchanged).ReasoningEffort)
	require.Nil(t, UsageLogFromServiceAdmin(unchanged).UpstreamReasoningEffort)
}

func TestUsageLogReasoningEffortPreservesPersistent(t *testing.T) {
	t.Parallel()

	persistent := "persistent"
	log := &service.UsageLog{RequestID: "req_persistent", Model: "gpt-6.3-astra", ReasoningEffort: &persistent}
	user := UsageLogFromService(log)
	admin := UsageLogFromServiceAdmin(log)
	require.Equal(t, &persistent, user.ReasoningEffort)
	require.Equal(t, &persistent, admin.ReasoningEffort)
	require.Nil(t, admin.UpstreamReasoningEffort)
	log.RequestedReasoningEffort = &persistent
	high := "high"
	log.ReasoningEffort = &high
	require.Equal(t, &persistent, UsageLogFromService(log).ReasoningEffort)
	require.Equal(t, &high, UsageLogFromServiceAdmin(log).UpstreamReasoningEffort)
	xhigh, alias := "xhigh", "X-High"
	log.ReasoningEffort = &xhigh
	log.RequestedReasoningEffort = &alias
	require.Nil(t, UsageLogFromServiceAdmin(log).UpstreamReasoningEffort)
}

func TestUsageLogFromService_PreservesNativeCompaction(t *testing.T) {
	t.Parallel()

	log := &service.UsageLog{RequestID: "resp_compaction", Model: "gpt-5", RequestType: service.RequestTypeStream, Stream: true, NativeCompactionV2: true}
	require.True(t, UsageLogFromService(log).NativeCompactionV2)
	admin := UsageLogFromServiceAdmin(log)
	require.True(t, admin.NativeCompactionV2)
	require.Equal(t, "stream", admin.RequestType)
}
