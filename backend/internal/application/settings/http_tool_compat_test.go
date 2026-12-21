package settings

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/DR-lin-eng/sub2api-no2api/internal/testutil"
	"github.com/stretchr/testify/require"
)

type httpToolCompatSettingRepo struct {
	*testutil.SettingRepositoryStub
	gets   atomic.Int64
	getErr error
}

func (r *httpToolCompatSettingRepo) GetValue(ctx context.Context, key string) (string, error) {
	r.gets.Add(1)
	if r.getErr != nil {
		return "", r.getErr
	}
	value, err := r.Get(ctx, key)
	if err != nil {
		return "", err
	}
	return value.Value, nil
}

func newHTTPToolCompatSettingRepo() *httpToolCompatSettingRepo {
	return &httpToolCompatSettingRepo{SettingRepositoryStub: testutil.NewSettingRepositoryStub()}
}

func (r *httpToolCompatSettingRepo) raw(key string) string {
	value, _ := r.SettingRepositoryStub.GetValue(context.Background(), key)
	return value
}

func TestHTTPToolCompatDefaultsAndSnapshotDoesNotReadDB(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	before := repo.gets.Load()

	for range 10 {
		mode, revision := svc.HTTPToolCompatForKey(7)
		require.Equal(t, HTTPToolCompatOff, mode)
		require.Zero(t, revision)
	}
	require.Equal(t, before, repo.gets.Load())

	settings, revision, err := svc.GetHTTPToolCompatSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, defaultHTTPToolCompatSettings(), settings)
	require.Zero(t, revision)
}

func TestHTTPToolCompatNormalizesAndScopesKeys(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	svc := NewSettingService(repo, &config.Config{})

	updated, err := svc.SetHTTPToolCompatSettings(t.Context(), HTTPToolCompatSettings{
		Mode:      " SHADOW ",
		Scope:     "selected",
		APIKeyIDs: []int64{9, 2, 9, 4},
	})
	require.NoError(t, err)
	require.Equal(t, HTTPToolCompatSettings{Mode: HTTPToolCompatShadow, Scope: "selected", APIKeyIDs: []int64{2, 4, 9}}, updated)

	mode, revision := svc.HTTPToolCompatForKey(2)
	require.Equal(t, HTTPToolCompatShadow, mode)
	require.Equal(t, uint64(1), revision)
	mode, _ = svc.HTTPToolCompatForKey(3)
	require.Equal(t, HTTPToolCompatOff, mode)

	updated, err = svc.SetHTTPToolCompatSettings(t.Context(), HTTPToolCompatSettings{
		Mode:  HTTPToolCompatOn,
		Scope: "all",
	})
	require.NoError(t, err)
	require.Equal(t, []int64{}, updated.APIKeyIDs)
	mode, revision = svc.HTTPToolCompatForKey(3)
	require.Equal(t, HTTPToolCompatOn, mode)
	require.Equal(t, uint64(2), revision)
}

func TestHTTPToolCompatRejectsInvalidRanges(t *testing.T) {
	tooMany := make([]int64, 101)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	for _, settings := range []HTTPToolCompatSettings{
		{Mode: "invalid", Scope: "selected", APIKeyIDs: []int64{1}},
		{Mode: HTTPToolCompatOn, Scope: "selected"},
		{Mode: HTTPToolCompatOn, Scope: "all", APIKeyIDs: []int64{1}},
		{Mode: HTTPToolCompatOn, Scope: "selected", APIKeyIDs: []int64{0}},
		{Mode: HTTPToolCompatOn, Scope: "selected", APIKeyIDs: []int64{-1}},
		{Mode: HTTPToolCompatOn, Scope: "selected", APIKeyIDs: []int64{9007199254740992}},
		{Mode: HTTPToolCompatOn, Scope: "selected", APIKeyIDs: tooMany},
	} {
		repo := newHTTPToolCompatSettingRepo()
		svc := NewSettingService(repo, &config.Config{})
		_, err := svc.SetHTTPToolCompatSettings(t.Context(), settings)
		require.Error(t, err)
		require.Empty(t, repo.raw(domain.SettingKeyHTTPToolCompatSettings))
	}
}

func TestHTTPToolCompatSnapshotOwnsIDsAndInvalidatesSkippedTransitions(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	writer := NewSettingService(repo, &config.Config{})
	reader := NewSettingService(repo, &config.Config{})
	original := []int64{7, 3}
	value := HTTPToolCompatSettings{Mode: HTTPToolCompatOn, Scope: "selected", APIKeyIDs: original}
	updated, err := writer.SetHTTPToolCompatSettings(t.Context(), value)
	require.NoError(t, err)
	require.Equal(t, []int64{7, 3}, original)
	updated.APIKeyIDs[0] = 9
	read, rev, err := reader.GetHTTPToolCompatSettings(t.Context())
	require.NoError(t, err)
	read.APIKeyIDs[0] = 9
	for _, svc := range []*SettingService{writer, reader} {
		mode, _ := svc.HTTPToolCompatForKey(3)
		require.Equal(t, HTTPToolCompatOn, mode)
		require.Zero(t, testing.AllocsPerRun(100, func() { svc.HTTPToolCompatForKey(3) }))
	}
	_, err = writer.SetHTTPToolCompatSettings(t.Context(), defaultHTTPToolCompatSettings())
	require.NoError(t, err)
	_, err = writer.SetHTTPToolCompatSettings(t.Context(), value)
	require.NoError(t, err)
	require.NoError(t, reader.LoadHTTPToolCompatSettings(t.Context()))
	mode, actual := reader.HTTPToolCompatForKey(3)
	require.Equal(t, HTTPToolCompatOn, mode)
	require.Greater(t, actual, rev)
}

func TestHTTPToolCompatMalformedPersistedValueFailsClosed(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	require.NoError(t, repo.Set(t.Context(), domain.SettingKeyHTTPToolCompatSettings, `{malformed`))
	svc := NewSettingService(repo, &config.Config{})

	settings, revision, err := svc.GetHTTPToolCompatSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, defaultHTTPToolCompatSettings(), settings)
	require.Zero(t, revision)

	for _, raw := range []string{
		`{"mode":"on","scope":"all","revision":1}`,
		`{"mode":"on","scope":"all","api_key_ids":null,"revision":1}`,
		`{"mode":"off","mode":"on","scope":"all","api_key_ids":[],"revision":1}`,
	} {
		require.NoError(t, repo.Set(t.Context(), domain.SettingKeyHTTPToolCompatSettings, raw))
		require.NoError(t, svc.LoadHTTPToolCompatSettings(t.Context()))
		mode, _ := svc.HTTPToolCompatForKey(1)
		require.Equal(t, HTTPToolCompatOff, mode)
	}

	require.NoError(t, repo.Set(t.Context(), domain.SettingKeyHTTPToolCompatSettings,
		`{"mode":"on","scope":"selected","api_key_ids":[],"revision":9}`))
	settings, revision, err = svc.GetHTTPToolCompatSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, defaultHTTPToolCompatSettings(), settings)
	require.Zero(t, revision)
}

func TestHTTPToolCompatRefreshFailureAndRecoveryChangeGeneration(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	writer := NewSettingService(repo, &config.Config{})
	reader := NewSettingService(repo, &config.Config{})
	on := HTTPToolCompatSettings{Mode: HTTPToolCompatOn, Scope: "all"}
	_, err := writer.SetHTTPToolCompatSettings(t.Context(), on)
	require.NoError(t, err)
	require.NoError(t, reader.LoadHTTPToolCompatSettings(t.Context()))
	mode, initial := reader.HTTPToolCompatForKey(1)
	require.Equal(t, HTTPToolCompatOn, mode)

	repo.getErr = errors.New("unavailable")
	require.Error(t, reader.LoadHTTPToolCompatSettings(t.Context()))
	mode, disabled := reader.HTTPToolCompatForKey(1)
	require.Equal(t, HTTPToolCompatOff, mode)
	require.Greater(t, disabled, initial)
	repo.getErr = nil
	require.NoError(t, reader.LoadHTTPToolCompatSettings(t.Context()))
	mode, recovered := reader.HTTPToolCompatForKey(1)
	require.Equal(t, HTTPToolCompatOn, mode)
	require.Greater(t, recovered, disabled)

	// 另一台实例在两次成功轮询间关闭再开启，此时持久版本可能恰好等于本地代次。
	_, err = writer.SetHTTPToolCompatSettings(t.Context(), defaultHTTPToolCompatSettings())
	require.NoError(t, err)
	_, err = writer.SetHTTPToolCompatSettings(t.Context(), on)
	require.NoError(t, err)
	require.NoError(t, reader.LoadHTTPToolCompatSettings(t.Context()))
	_, final := reader.HTTPToolCompatForKey(1)
	require.Greater(t, final, recovered)
}

func TestHTTPToolCompatRevisionOnlyChangesOnPolicyChange(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	value := HTTPToolCompatSettings{Mode: HTTPToolCompatOn, Scope: "all"}

	_, err := svc.SetHTTPToolCompatSettings(t.Context(), value)
	require.NoError(t, err)
	_, revision, err := svc.GetHTTPToolCompatSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, uint64(1), revision)

	_, err = svc.SetHTTPToolCompatSettings(t.Context(), value)
	require.NoError(t, err)
	_, revision, err = svc.GetHTTPToolCompatSettings(t.Context())
	require.NoError(t, err)
	require.Equal(t, uint64(1), revision)

	var persisted persistedHTTPToolCompatSettings
	require.NoError(t, json.Unmarshal([]byte(repo.raw(domain.SettingKeyHTTPToolCompatSettings)), &persisted))
	require.Equal(t, uint64(1), persisted.Revision)
}

func TestHTTPToolCompatRefreshesAcrossInstances(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	first := NewSettingService(repo, &config.Config{})
	second := NewSettingService(repo, &config.Config{})

	_, err := first.SetHTTPToolCompatSettings(t.Context(), HTTPToolCompatSettings{Mode: HTTPToolCompatShadow, Scope: "all"})
	require.NoError(t, err)
	mode, _ := second.HTTPToolCompatForKey(3)
	require.Equal(t, HTTPToolCompatOff, mode)

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	second.startHTTPToolCompatSettingsSync(ctx, 5*time.Millisecond)
	require.Eventually(t, func() bool {
		mode, revision := second.HTTPToolCompatForKey(3)
		return mode == HTTPToolCompatShadow && revision == 1
	}, time.Second, 5*time.Millisecond)
}

func TestHTTPToolCompatConcurrentReadsRemainStable(t *testing.T) {
	repo := newHTTPToolCompatSettingRepo()
	svc := NewSettingService(repo, &config.Config{})
	_, err := svc.SetHTTPToolCompatSettings(t.Context(), HTTPToolCompatSettings{Mode: HTTPToolCompatOn, Scope: "all"})
	require.NoError(t, err)

	var wg sync.WaitGroup
	var failed atomic.Bool
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				mode, revision := svc.HTTPToolCompatForKey(42)
				if mode != HTTPToolCompatOn || revision != 1 {
					failed.Store(true)
					return
				}
			}
		}()
	}
	wg.Wait()
	require.False(t, failed.Load())
}
