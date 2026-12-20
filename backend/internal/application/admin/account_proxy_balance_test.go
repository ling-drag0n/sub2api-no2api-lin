package admin

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
)

type balanceStoreStub struct {
	snapshot ProxyBalanceSnapshot
	writes   []domain.ProxyBalanceChange
	commit   error
	reads    int
}

func (s *balanceStoreStub) ReadProxyBalance(_ context.Context, _, _ []int64) (*ProxyBalanceSnapshot, error) {
	s.reads++
	return &s.snapshot, nil
}

func (s *balanceStoreStub) ApplyProxyBalance(_ context.Context, _, _ []int64, decide ProxyBalanceDecision) error {
	plan, err := decide(&s.snapshot)
	if err != nil {
		return err
	}
	if s.commit == nil {
		s.writes = plan.Changes
	}
	return s.commit
}

func newBalanceTestInput() (*balanceStoreStub, ProxyBalanceInput) {
	return &balanceStoreStub{snapshot: ProxyBalanceSnapshot{
		Accounts: []domain.ProxyBalanceAccount{{ID: 1, ProxyID: 10}, {ID: 2}, {ID: 3, ParentID: 1}},
		Loads: []domain.ProxyBalanceLoad{
			{ProxyID: 10, Before: 1},
			{ProxyID: 20, Before: 0},
		},
		Targets: []ProxyBalanceTarget{
			{ID: 10, Name: "first", Protocol: "http", Host: "127.0.0.1", Port: 8000},
			{ID: 20, Name: "second", Protocol: "http", Host: "127.0.0.1", Port: 8001},
		},
		ProxyVersions: []string{"route-a", "route-b"},
	}}, ProxyBalanceInput{AccountIDs: []int64{3, 1, 2, 2}, ProxyIDs: []int64{20, 10}, Mode: "unbound"}
}

func TestAccountProxyBalanceOnlyWritesAConfirmedPlan(t *testing.T) {
	store, in := newBalanceTestInput()
	svc := NewAccountProxyBalanceService(store, nil)
	p, err := svc.Preview(t.Context(), in)
	require.NoError(t, err)
	require.Len(t, p.PlanToken, 64)
	require.Equal(t, []int64{3, 1, 2, 2}, in.AccountIDs)
	require.Equal(t, 1, p.Changed)
	require.Equal(t, 1, p.SkippedBound)
	require.Equal(t, 1, p.SkippedShadows)
	require.Equal(t, int64(1), p.Loads[1].After)
	require.Empty(t, store.writes)

	in.AccountIDs = []int64{1, 2, 3}
	store.commit = errors.New("commit failed")
	changed, err := svc.Apply(t.Context(), in, p.PlanToken)
	require.ErrorIs(t, err, store.commit)
	require.Zero(t, changed)
	store.commit = nil
	changed, err = svc.Apply(t.Context(), in, p.PlanToken)
	require.NoError(t, err)
	require.Equal(t, 1, changed)
	require.Equal(t, []domain.ProxyBalanceChange{{AccountID: 2, ProxyID: 20}}, store.writes)
	require.Equal(t, 1, store.reads)
}

func TestAccountProxyBalancePreviewKeyIsSharedOnlyWithinDeployment(t *testing.T) {
	store, in := newBalanceTestInput()
	cfg := &config.Config{}
	cfg.JWT.Secret = "test-deployment-a"
	preview, err := NewAccountProxyBalanceService(store, cfg).Preview(t.Context(), in)
	require.NoError(t, err)
	other := &config.Config{}
	other.JWT.Secret = "test-deployment-b"
	_, err = NewAccountProxyBalanceService(store, other).Apply(t.Context(), in, preview.PlanToken)
	require.ErrorIs(t, err, ErrProxyBalanceStale)
	require.Empty(t, store.writes)
	changed, err := NewAccountProxyBalanceService(store, cfg).Apply(t.Context(), in, preview.PlanToken)
	require.NoError(t, err)
	require.Equal(t, 1, changed)
}

func TestAccountProxyBalanceRejectsStaleSelectionAndProxyChanges(t *testing.T) {
	for name, change := range map[string]func(*ProxyBalanceSnapshot, *ProxyBalanceInput){
		"mode":     func(_ *ProxyBalanceSnapshot, in *ProxyBalanceInput) { in.Mode = "rebalance" },
		"proxy":    func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.ProxyVersions[1] = "replacement" },
		"egress":   func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.Accounts[1].EgressMode = "direct" },
		"binding":  func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.Accounts[1].BindingID = 5 },
		"load":     func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.Loads[0].Before++ },
		"fallback": func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.Accounts[0].FallbackOriginID = 9 },
		"missing":  func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.Accounts = s.Accounts[:2] },
		"wrong-id": func(s *ProxyBalanceSnapshot, _ *ProxyBalanceInput) { s.Accounts[2].ID = 4 },
	} {
		t.Run(name, func(t *testing.T) {
			store, in := newBalanceTestInput()
			svc := NewAccountProxyBalanceService(store, nil)
			p, err := svc.Preview(t.Context(), in)
			require.NoError(t, err)
			change(&store.snapshot, &in)
			changed, err := svc.Apply(t.Context(), in, p.PlanToken)
			require.ErrorIs(t, err, ErrProxyBalanceStale)
			require.Zero(t, changed)
			require.Empty(t, store.writes)
		})
	}
}

func TestAccountProxyBalanceRequiresMatchingTargetsAndVersions(t *testing.T) {
	for name, change := range map[string]func(*ProxyBalanceSnapshot){
		"missing-targets": func(s *ProxyBalanceSnapshot) { s.Targets = nil },
		"wrong-target":    func(s *ProxyBalanceSnapshot) { s.Targets[1].ID = 10 },
		"wrong-load":      func(s *ProxyBalanceSnapshot) { s.Loads[1].ProxyID = 30 },
		"missing-version": func(s *ProxyBalanceSnapshot) { s.ProxyVersions = nil },
		"empty-version":   func(s *ProxyBalanceSnapshot) { s.ProxyVersions[0] = "" },
	} {
		t.Run(name, func(t *testing.T) {
			store, in := newBalanceTestInput()
			svc := NewAccountProxyBalanceService(store, nil)
			preview, err := svc.Preview(t.Context(), in)
			require.NoError(t, err)
			change(&store.snapshot)
			_, err = svc.Preview(t.Context(), in)
			require.ErrorIs(t, err, ErrProxyBalancePool)
			_, err = svc.Apply(t.Context(), in, preview.PlanToken)
			require.ErrorIs(t, err, ErrProxyBalancePool)
			require.Empty(t, store.writes)
		})
	}
}

func TestAccountProxyBalanceValidatesBeforeQuery(t *testing.T) {
	store, in := newBalanceTestInput()
	svc := NewAccountProxyBalanceService(store, nil)
	for _, bad := range []ProxyBalanceInput{
		{nil, in.ProxyIDs, in.Mode},
		{in.AccountIDs, []int64{0}, in.Mode},
		{[]int64{-1}, in.ProxyIDs, in.Mode},
		{in.AccountIDs, in.ProxyIDs, "all"},
		{make([]int64, maxBalanceAccounts+1), in.ProxyIDs, in.Mode},
		{in.AccountIDs, make([]int64, maxBalanceProxies+1), in.Mode},
	} {
		_, err := svc.Preview(t.Context(), bad)
		require.Error(t, err)
	}
	_, err := svc.Apply(t.Context(), in, "")
	require.Error(t, err)
	_, err = svc.Apply(t.Context(), in, strings.Repeat("0", 64))
	require.ErrorIs(t, err, ErrProxyBalanceStale)
	require.Empty(t, store.writes)
	require.Zero(t, store.reads)
}
