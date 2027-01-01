//go:build unit

package handler

import (
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/service"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponsesWebSocket_AccountSwitchMetrics(t *testing.T) {
	service.EnableOpenAIAdvancedSchedulerStickyWeightedForTest(t)
	for _, tc := range []struct {
		name        string
		maxSwitches int
		withBackup  bool
		want        int64
	}{
		{"budget exhausted", 0, true, 0},
		{"no backup", 2, false, 0},
		{"dispatched to backup", 2, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := runWSFirstDispatchFailover(t, tc.maxSwitches, tc.withBackup)
			require.Equal(t, tc.want, svc.SnapshotOpenAIAccountSchedulerMetrics().AccountSwitchTotal)
		})
	}
}
