package admin

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/stretchr/testify/require"
)

type quotaRefreshSchedulerSpy struct {
	wakes int
}

func (s *quotaRefreshSchedulerSpy) ScheduleQuotaRefresh() {
	s.wakes++
}

func TestScheduleAccountGrantChecksOnlyQueuesActiveOpenAIOAuth(t *testing.T) {
	spy := &quotaRefreshSchedulerSpy{}
	svc := &adminServiceImpl{quotaRefreshScheduler: spy}

	active := &domain.Account{ID: 41, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusActive}
	svc.ScheduleAccountGrantChecks(t.Context(), active)
	svc.ScheduleAccountGrantChecks(t.Context(), &domain.Account{ID: 42, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeAPIKey, Status: domain.StatusActive})
	svc.ScheduleAccountGrantChecks(t.Context(), &domain.Account{ID: 43, Platform: domain.PlatformOpenAI, Type: domain.AccountTypeOAuth, Status: domain.StatusError})
	svc.ScheduleAccountGrantChecks(t.Context(), &domain.Account{ID: 44, Platform: domain.PlatformAnthropic, Type: domain.AccountTypeOAuth, Status: domain.StatusActive})

	require.Equal(t, 1, spy.wakes)
}
