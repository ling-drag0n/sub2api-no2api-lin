package accounts

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	appsettings "github.com/DR-lin-eng/sub2api-no2api/internal/application/settings"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/shared/usagestats"
	"github.com/stretchr/testify/require"
)

func TestAccountInspectionSeparatesRawFailuresFromAccountHealth(t *testing.T) {
	a := &domain.Account{ID: 1, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: true, Credentials: map[string]any{"auth_mode": "siwc"}}
	for _, tc := range []struct {
		name   string
		health *usagestats.AccountHealthStats
		want   string
	}{
		{"rate limits leave real successes healthy", &usagestats.AccountHealthStats{SuccessfulRequests: 25}, "healthy"},
		{"rate limits without samples do not prove failure", &usagestats.AccountHealthStats{}, "healthy"},
		{"actual provider failures still flag", &usagestats.AccountHealthStats{SuccessfulRequests: 1, FailedRequests: 24}, "flagged"},
		{"missing classification remains unknown", nil, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stats := &usagestats.AccountHourlyUsageStats{TotalRequests: 100, SuccessfulRequests: 25, SuccessRate: 0.25, Health: tc.health}
			result := evaluateAccountInspection(a, stats, DefaultAccountInspectionSettings(), time.Now())
			require.Equal(t, tc.want, result.Status)
			require.InDelta(t, 0.25, *result.SuccessRate, 0.00001, "raw rate remains truthful")
			require.Nil(t, result.QuotaUsedPercent)
		})
	}
}

type inspectionRecoveryProbeStub struct {
	mu     sync.Mutex
	calls  []int64
	result *domain.ScheduledTestResult
	err    error
	onCall func(context.Context)
}

func (p *inspectionRecoveryProbeStub) RunQualityTestBackground(ctx context.Context, id int64, _, _, _ string) (*domain.ScheduledTestResult, error) {
	p.mu.Lock()
	p.calls = append(p.calls, id)
	p.mu.Unlock()
	if p.onCall != nil {
		p.onCall(ctx)
	}
	return p.result, p.err
}

type inspectionRecoveryWriterStub struct {
	mu      sync.Mutex
	ids     []int64
	enabled bool
	err     error
}

func (r *inspectionRecoveryWriterStub) ResumeAccountAfterInspection(_ context.Context, a *domain.Account, _ time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, a.ID)
	return r.enabled, r.err
}

func inspectionRecoveryFixture(t *testing.T, source string) (*AccountInspectionService, *inspectionRecoveryProbeStub, *inspectionRecoveryWriterStub, []domain.Account, []appsettings.AccountInspectionAccountResult, AccountInspectionSettings) {
	t.Helper()
	settings := DefaultAccountInspectionSettings()
	settings.Enabled = true
	repo := &inspectionSettingRepoStub{values: map[string]string{}}
	svc := NewAccountInspectionService(nil, nil, repo)
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	probe := &inspectionRecoveryProbeStub{result: &domain.ScheduledTestResult{Status: "success", ResponseText: "OK", LatencyMs: 100}}
	writer := &inspectionRecoveryWriterStub{enabled: true}
	svc.recoveryProbe, svc.recoveryRepo = probe, writer
	accounts := []domain.Account{{ID: 7, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth,
		Status: domain.StatusActive, Schedulable: false, Credentials: map[string]any{"auth_mode": "siwc"},
		Extra: map[string]any{domain.AccountAutoEnableSourceExtraKey: source}}}
	results := []appsettings.AccountInspectionAccountResult{{AccountID: 7, Status: "healthy", Schedulable: false, Reasons: []string{}}}
	return svc, probe, writer, accounts, results, settings
}

func TestAccountInspectionRecoveryRequiresSuccessfulFreshProbe(t *testing.T) {
	for _, tc := range []struct {
		name  string
		probe *domain.ScheduledTestResult
		err   error
		want  bool
	}{
		{"completed text", &domain.ScheduledTestResult{Status: "success", ResponseText: "OK", LatencyMs: 100}, nil, true},
		{"no response", nil, nil, false},
		{"empty response", &domain.ScheduledTestResult{Status: "success"}, nil, false},
		{"failed protocol", &domain.ScheduledTestResult{Status: "failed", ResponseText: "partial"}, nil, false},
		{"timeout", nil, context.DeadlineExceeded, false},
		{"long complete output is not TTFT", &domain.ScheduledTestResult{Status: "success", ResponseText: "OK", LatencyMs: 30_001}, nil, true},
		{"deferred by cooldown", nil, errQualityProbeDeferred, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, probe, writer, accounts, results, settings := inspectionRecoveryFixture(t, domain.AccountAutoEnableSourceInspection)
			probe.result, probe.err = tc.probe, tc.err
			svc.recoverInspectionAccounts(t.Context(), accounts, results, settings)
			require.Equal(t, tc.want, results[0].Schedulable)
			if tc.want {
				require.Equal(t, []int64{7}, writer.ids)
				require.Equal(t, appsettings.AccountInspectionActionEnabled, results[0].Action)
				require.Equal(t, 1, summarizeInspectionResults(results).Enabled)
			} else {
				require.Empty(t, writer.ids)
			}
		})
	}
}

func TestAccountInspectionRecoveryPreservesIndependentPauseAndCooldown(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		change       func(*domain.Account, *appsettings.AccountInspectionAccountResult)
	}{
		{"manual", domain.AccountAutoEnableSourceManual, nil},
		{"quality", domain.AccountAutoEnableSourceQualityProbe, nil},
		{"auth circuit", domain.AccountAutoEnableSourceOpenAIOAuthFailure, nil},
		{"unmarked legacy pause", "", nil},
		{"real health issue remains", domain.AccountAutoEnableSourceInspection, func(_ *domain.Account, r *appsettings.AccountInspectionAccountResult) { r.Status = "flagged" }},
		{"expired", domain.AccountAutoEnableSourceInspection, func(a *domain.Account, _ *appsettings.AccountInspectionAccountResult) {
			past := time.Now().Add(-time.Hour)
			a.ExpiresAt = &past
		}},
		{"inactive", domain.AccountAutoEnableSourceInspection, func(a *domain.Account, _ *appsettings.AccountInspectionAccountResult) { a.Status = domain.StatusError }},
		{"rate limited", domain.AccountAutoEnableSourceInspection, func(a *domain.Account, _ *appsettings.AccountInspectionAccountResult) {
			future := time.Now().Add(time.Hour)
			a.RateLimitResetAt = &future
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, probe, writer, accounts, results, settings := inspectionRecoveryFixture(t, tc.source)
			if tc.change != nil {
				tc.change(&accounts[0], &results[0])
			}
			svc.recoverInspectionAccounts(t.Context(), accounts, results, settings)
			require.Empty(t, probe.calls)
			require.Empty(t, writer.ids)
			require.False(t, results[0].Schedulable)
		})
	}
}

func TestAccountInspectionRecoveryHonorsPolicyChangeAndLostOwnership(t *testing.T) {
	for _, tc := range []string{"policy change", "ownership changed", "write failed", "cancelled probe"} {
		t.Run(tc, func(t *testing.T) {
			svc, probe, writer, accounts, results, settings := inspectionRecoveryFixture(t, domain.AccountAutoEnableSourceInspection)
			ctx := t.Context()
			switch tc {
			case "policy change":
				probe.onCall = func(ctx context.Context) {
					next := settings
					next.AutoDisable = false
					_, err := svc.UpdateSettings(ctx, &next)
					require.NoError(t, err)
				}
			case "ownership changed":
				writer.enabled = false
			case "write failed":
				writer.err = errors.New("database unavailable")
			case "cancelled probe":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				probe.onCall = func(context.Context) { cancel() }
			}
			svc.recoverInspectionAccounts(ctx, accounts, results, settings)
			require.False(t, results[0].Schedulable)
			require.NotEqual(t, appsettings.AccountInspectionActionEnabled, results[0].Action)
		})
	}
}

func TestAccountInspectionRecoveryFirstOutputDeadline(t *testing.T) {
	svc, probe, writer, accounts, results, settings := inspectionRecoveryFixture(t, domain.AccountAutoEnableSourceInspection)
	settings.TTFTThresholdMs = 1
	_, err := svc.UpdateSettings(t.Context(), &settings)
	require.NoError(t, err)
	probe.onCall = func(ctx context.Context) { <-ctx.Done() }
	svc.recoverInspectionAccounts(t.Context(), accounts, results, settings)
	require.Empty(t, writer.ids)
	require.False(t, results[0].Schedulable)
}
