package accounts

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	gatewayprotocol "github.com/DR-lin-eng/sub2api-no2api/internal/application/protocol"
	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

func TestAccountPerformanceSettingsValidationAndLegacyUpdate(t *testing.T) {
	repo := &inspectionSettingRepoStub{values: map[string]string{domain.SettingKeyAccountInspectionSettings: `{"enabled":true}`}}
	s := NewAccountInspectionService(nil, nil, repo)
	settings, err := s.GetSettings(t.Context())
	require.NoError(t, err)
	require.True(t, settings.Enabled)
	require.Equal(t, appsettings.DefaultAccountPerformancePolicy(), settings.Performance)
	zero, high := 0.0, 101.0
	for _, mutate := range []func(*appsettings.AccountPerformancePolicy){
		func(p *appsettings.AccountPerformancePolicy) { p.WindowMinutes = 1441 },
		func(p *appsettings.AccountPerformancePolicy) { p.MinSamples = 0 },
		func(p *appsettings.AccountPerformancePolicy) { p.Enabled = true },
		func(p *appsettings.AccountPerformancePolicy) { p.CachePercent.Max = &high },
		func(p *appsettings.AccountPerformancePolicy) { p.TPS.Min, p.TPS.Max = &high, &zero },
		func(p *appsettings.AccountPerformancePolicy) { p.SchedulingEnabled = true },
		func(p *appsettings.AccountPerformancePolicy) { p.TPSWeight = math.NaN() },
		func(p *appsettings.AccountPerformancePolicy) { p.TargetTTFTMs = 0 },
		func(p *appsettings.AccountPerformancePolicy) { p.HTTPErrorWeight = 101 },
	} {
		invalid := DefaultAccountInspectionSettings()
		mutate(invalid.Performance)
		_, err := s.UpdateSettings(t.Context(), &invalid)
		require.Error(t, err)
	}
	settings.Performance.Enabled = true
	settings.Performance.HTTPErrorPercent.Max = &zero
	settings.Performance.WindowMinutes = 25
	_, err = s.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	legacy := DefaultAccountInspectionSettings()
	legacy.Performance = nil
	preserved, err := s.UpdateSettings(t.Context(), &legacy)
	require.NoError(t, err)
	require.Equal(t, settings.Performance, preserved.Performance)
}

func TestAccountPerformanceThresholdsRequireIndividualSamples(t *testing.T) {
	p := appsettings.DefaultAccountPerformancePolicy()
	minimum, zero, limit, tps, ttft := 20.0, 0.0, 7.0, 15.0, 12000.0
	p.Enabled = true
	p.TPS.Min, p.TTFTMs.Max, p.CachePercent.Min = &minimum, &minimum, &minimum
	p.HTTPErrorPercent.Max, p.WSDisconnectPercent.Max, p.QualityErrorPercent.Max = &limit, &zero, &zero
	stats := &usagestats.AccountPerformanceStats{
		WindowMinutes: 60, AvgTPS: &tps, TPSSamples: 5, AvgTTFTMs: &ttft, TTFTSamples: 4,
		AvgCacheHitRate: &zero, CacheSamples: 5,
		QualityWindow: usagestats.AccountPerformanceQuality{Wrong: 1, Total: 5},
		Transport:     usagestats.AccountTransportStats{HTTPResponses: 100, HTTPErrors: 7, WSTurns: 5, WSDisconnects: 1},
	}
	evaluate := func() appsettings.AccountInspectionAccountResult {
		r := appsettings.AccountInspectionAccountResult{Status: "healthy", Schedulable: true}
		evaluatePerformanceThresholds(&r, p, stats)
		return r
	}
	result := evaluate()
	require.ElementsMatch(t, []string{"performance_tps_below_min", "performance_cache_percent_below_min",
		"performance_ws_disconnect_percent_above_max", "performance_quality_error_percent_above_max"}, result.Reasons)
	require.Equal(t, "flagged", result.Status)
	require.False(t, hasInspectionPauseReason(&result, p))
	result.Platform, result.Type = domain.PlatformOpenAI, domain.AccountTypeOAuth
	result.Reasons = append(result.Reasons, "oauth_quota_exhausted:5h")
	require.False(t, hasInspectionPauseReason(&result, p))
	result.Reasons = append(result.Reasons, "success_rate_below_threshold")
	require.True(t, hasInspectionPauseReason(&result, p))
	stats.TTFTSamples, stats.Transport.HTTPErrors = 5, 8
	require.Contains(t, evaluate().Reasons, "performance_http_error_percent_above_max")
	require.Contains(t, evaluate().Reasons, "performance_ttft_ms_above_max")
	p.MinSamples = 101
	require.Empty(t, evaluate().Reasons)
	stats.Stale = true
	require.Equal(t, "unknown", evaluate().Status)
}

type performanceMonitorRepo struct {
	inspectionUsageRepoStub
	accounts  []domain.Account
	calls     int
	err       error
	afterRead func()
}

func (r *performanceMonitorRepo) ListOpenAIPerformanceCandidates(_ context.Context, after int64, limit int) ([]domain.Account, error) {
	for i := range r.accounts {
		if r.accounts[i].ID > after {
			return r.accounts[i:min(i+limit, len(r.accounts))], nil
		}
	}
	return nil, nil
}

func (r *performanceMonitorRepo) GetAccountPerformanceEvidenceBatch(_ context.Context, ids []int64, start, end time.Time) (map[int64]*usagestats.AccountPerformanceStats, error) {
	r.calls++
	if r.afterRead != nil {
		r.afterRead()
	}
	zero := 0.0
	result := make(map[int64]*usagestats.AccountPerformanceStats)
	for _, id := range ids {
		result[id] = &usagestats.AccountPerformanceStats{CapturedAt: end, WindowMinutes: int(end.Sub(start) / time.Minute), AvgCacheHitRate: &zero, CacheSamples: 10}
	}
	return result, r.err
}

func performanceMonitorFixture(t *testing.T) (*AccountInspectionService, *inspectionAccountRepoStub, *performanceMonitorRepo) {
	t.Helper()
	accounts := &inspectionAccountRepoStub{accounts: []domain.Account{{
		ID: 92731, Platform: domain.PlatformOpenAI, Status: domain.StatusActive, Schedulable: true, Type: domain.AccountTypeOAuth,
	}}}
	repo := &performanceMonitorRepo{accounts: accounts.accounts}
	repo.stats = listUsageRows{92731: {Health: &usagestats.AccountHealthStats{SuccessfulRequests: 10}}}
	svc := NewAccountInspectionService(accounts, &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}, &inspectionSettingRepoStub{values: map[string]string{}})
	t.Cleanup(func() {
		svc.Stop()
		gatewayprotocol.ClearAccountPerformanceScores()
	})
	return svc, accounts, repo
}

func TestAccountPerformanceMonitorPauseRequiresBothSwitches(t *testing.T) {
	for _, switches := range [][2]bool{{false, false}, {true, false}, {false, true}, {true, true}} {
		svc, accounts, repo := performanceMonitorFixture(t)
		settings := DefaultAccountInspectionSettings()
		threshold := 30.0
		settings.Performance.Enabled, settings.Performance.CachePercent.Min = true, &threshold
		settings.AutoDisable, settings.Performance.AutoDisable = switches[0], switches[1]
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		state, err := svc.RunNow(t.Context(), "manual")
		require.NoError(t, err)
		require.Equal(t, 1, repo.calls)
		require.Equal(t, []string{"performance_cache_percent_below_min"}, state.Results[0].Reasons)
		require.Equal(t, switches[0] && switches[1], len(accounts.updated) > 0)
		require.Equal(t, switches[0] && switches[1], accounts.accounts[0].InspectionAutoPaused())
	}
}

func TestAccountPerformanceMonitorFailsWithoutSideEffects(t *testing.T) {
	svc, accounts, repo := performanceMonitorFixture(t)
	settings := DefaultAccountInspectionSettings()
	minRate := 10.0
	settings.Performance.Enabled, settings.Performance.AutoDisable, settings.Performance.CachePercent.Min = true, true, &minRate
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	repo.err = errors.New("no fresh evidence")
	_, err = svc.RunNow(t.Context(), "manual")
	require.ErrorIs(t, err, repo.err)
	require.Empty(t, accounts.updated)
	repo.err = nil
	repo.afterRead = func() {
		settings.Performance.AutoDisable = false
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
	}
	_, err = svc.RunNow(t.Context(), "manual")
	require.ErrorContains(t, err, "settings changed")
	require.Empty(t, accounts.updated)
}

func TestAccountPerformanceRefreshUsesDedicatedEvidenceAndClearsDisabled(t *testing.T) {
	svc, accounts, repo := performanceMonitorFixture(t)
	settings := DefaultAccountInspectionSettings()
	require.NoError(t, svc.refreshPerformanceScores(t.Context()))
	require.Zero(t, repo.calls)
	settings.Performance.SchedulingEnabled, settings.Performance.CacheWeight = true, 12
	settings.Performance.WindowMinutes = 25
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	id := accounts.accounts[0].ID
	rate := 1.0
	svc.usageService.cache.listPerformanceCache.Store(id, &usagestats.AccountHourlyUsageStats{Performance: &usagestats.AccountPerformanceStats{
		WindowMinutes: 25, CapturedAt: time.Now(), AvgCacheHitRate: &rate, CacheSamples: 10,
	}})
	require.NoError(t, svc.refreshPerformanceScores(t.Context()))
	require.Equal(t, 1, repo.calls)
	require.Equal(t, -6.0, gatewayprotocol.AccountPerformanceScoreDelta(id, time.Now()))
	cached, _ := svc.usageService.cache.listPerformanceCache.Load(id)
	raw, ok := cached.(*usagestats.AccountHourlyUsageStats)
	require.True(t, ok)
	visible := AccountListUsageWithObservations(raw, &accounts.accounts[0], time.Now())
	require.Equal(t, -6.0, visible.Performance.SchedulerDelta)
	require.Zero(t, raw.Performance.SchedulerDelta)
	settings.Performance.SchedulingEnabled = false
	_, err = svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	require.Zero(t, gatewayprotocol.AccountPerformanceScoreDelta(id, time.Now()))
	require.Empty(t, accounts.updated)
}

func TestAccountPerformanceRefreshRejectsSupersededPolicy(t *testing.T) {
	svc, accounts, repo := performanceMonitorFixture(t)
	settings := DefaultAccountInspectionSettings()
	settings.Performance.SchedulingEnabled, settings.Performance.CacheWeight = true, 12
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	repo.afterRead = func() {
		settings.Performance.CacheWeight = 6
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
	}
	require.ErrorContains(t, svc.refreshPerformanceScores(t.Context()), "policy changed")
	id := accounts.accounts[0].ID
	require.Zero(t, gatewayprotocol.AccountPerformanceScoreDelta(id, time.Now()))
	repo.afterRead = nil
	require.NoError(t, svc.refreshPerformanceScores(t.Context()))
	require.Equal(t, -3.0, gatewayprotocol.AccountPerformanceScoreDelta(id, time.Now()))
}

func TestAccountPerformanceRefreshPublishesAllPagesTogether(t *testing.T) {
	svc, _, repo := performanceMonitorFixture(t)
	settings := DefaultAccountInspectionSettings()
	settings.Performance.SchedulingEnabled, settings.Performance.CacheWeight = true, 12
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	repo.accounts = make([]domain.Account, 10001)
	for i := range repo.accounts {
		repo.accounts[i].ID = int64(i + 1)
	}
	repo.afterRead = func() {
		require.Zero(t, gatewayprotocol.AccountPerformanceScoreDelta(1, time.Now()), "no partial score rollout")
	}
	require.NoError(t, svc.refreshPerformanceScores(t.Context()))
	require.Equal(t, -6.0, gatewayprotocol.AccountPerformanceScoreDelta(1, time.Now()))
	require.Equal(t, -6.0, gatewayprotocol.AccountPerformanceScoreDelta(10001, time.Now()))
}

func TestAccountPerformanceReportOnlyDoesNotBlockRecovery(t *testing.T) {
	for _, auto := range []bool{false, true} {
		svc, probe, writer, accounts, results, settings := inspectionRecoveryFixture(t, domain.AccountAutoEnableSourceInspection)
		minimum := 80.0
		settings.Performance.Enabled, settings.Performance.CachePercent.Min = true, &minimum
		settings.Performance.AutoDisable = auto
		_, err := svc.UpdateSettings(t.Context(), &settings)
		require.NoError(t, err)
		results[0].Status, results[0].Reasons = "flagged", []string{"performance_cache_percent_below_min"}
		svc.recoverInspectionAccounts(t.Context(), accounts, results, settings)
		require.Equal(t, !auto, len(probe.calls) == 1)
		require.Equal(t, !auto, len(writer.ids) == 1)
		require.Equal(t, !auto, results[0].Schedulable)
	}
}
