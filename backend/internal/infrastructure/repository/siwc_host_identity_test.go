package repository

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/DR-lin-eng/sub2api-no2api/internal/platform/config"
	"github.com/stretchr/testify/require"
)

func testSIWCHostConfig(dir, nodeID string) *config.Config {
	return &config.Config{Deployment: config.DeploymentConfig{
		NodeID: nodeID, NodeIDFile: filepath.Join(dir, "configured-node-id"),
	}}
}

func TestSIWCHostIdentityPersistsAndUsesNodeSpecificFiles(t *testing.T) {
	dir := t.TempDir()
	first := NewSIWCHostIdentity(testSIWCHostConfig(dir, ""))
	firstID, err := first.HostID(context.Background())
	require.NoError(t, err)
	require.Regexp(t, `^urn:uuid:[0-9a-f-]+$`, firstID)

	second := NewSIWCHostIdentity(testSIWCHostConfig(dir, ""))
	secondID, err := second.HostID(context.Background())
	require.NoError(t, err)
	require.Equal(t, firstID, secondID)

	nodeA := NewSIWCHostIdentity(testSIWCHostConfig(dir, "node/a"))
	nodeB := NewSIWCHostIdentity(testSIWCHostConfig(dir, "node:b"))
	_, err = nodeA.HostID(context.Background())
	require.NoError(t, err)
	_, err = nodeB.HostID(context.Background())
	require.NoError(t, err)
	files, err := filepath.Glob(filepath.Join(dir, ".siwc-host-id.node_*-*"))
	require.NoError(t, err)
	require.Len(t, files, 2)
}

func TestSIWCHostIdentityConcurrentCreationConverges(t *testing.T) {
	host := NewSIWCHostIdentity(testSIWCHostConfig(t.TempDir(), ""))
	const workers = 32
	results := make(chan string, workers)
	errorsCh := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := host.HostID(context.Background())
			if err != nil {
				errorsCh <- err
				return
			}
			results <- id
		}()
	}
	wg.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		require.NoError(t, err)
	}
	var first string
	for id := range results {
		if first == "" {
			first = id
		}
		require.Equal(t, first, id)
	}
}

func TestSIWCHostIdentityRejectsCorruptFileWithoutReplacingIt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".siwc-host-id")
	require.NoError(t, os.WriteFile(path, []byte("not-a-host-id\n"), 0o600))
	host := NewSIWCHostIdentity(testSIWCHostConfig(dir, ""))
	_, err := host.HostID(context.Background())
	require.Error(t, err)
	data, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.Equal(t, "not-a-host-id\n", string(data))
}

func TestSIWCHostIdentityHonorsContextCancellation(t *testing.T) {
	host := NewSIWCHostIdentity(testSIWCHostConfig(t.TempDir(), ""))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := host.HostID(ctx)
	require.ErrorIs(t, err, context.Canceled)
}
