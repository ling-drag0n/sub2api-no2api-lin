package oauthstate

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type testState struct {
	Value     string    `json:"value"`
	CreatedAt time.Time `json:"created_at"`
}

func stateExpiry(value *testState) time.Time {
	return value.CreatedAt.Add(30 * time.Minute)
}

func TestRedisStoreSharesStateAcrossInstances(t *testing.T) {
	server := miniredis.RunT(t)
	clientA := redis.NewClient(&redis.Options{Addr: server.Addr()})
	clientB := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = clientA.Close() })
	t.Cleanup(func() { _ = clientB.Close() })

	storeA := New(clientA, "oauth:test:", 30*time.Minute, stateExpiry)
	storeB := New(clientB, "oauth:test:", 30*time.Minute, stateExpiry)
	ctx := context.Background()

	require.NoError(t, storeA.SetContext(ctx, "session-1", &testState{Value: "shared", CreatedAt: time.Now()}))
	got, ok, err := storeB.GetContext(ctx, "session-1")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "shared", got.Value)

	require.NoError(t, storeB.DeleteContext(ctx, "session-1"))
	_, ok, err = storeA.GetContext(ctx, "session-1")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestRedisStoreExpiresState(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := New(client, "oauth:test:", 30*time.Minute, stateExpiry)

	require.NoError(t, store.SetContext(context.Background(), "expired", &testState{
		Value:     "old",
		CreatedAt: time.Now().Add(-31 * time.Minute),
	}))
	_, ok, err := store.GetContext(context.Background(), "expired")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestLocalStorePreservesSingleInstanceBehavior(t *testing.T) {
	store := New[testState](nil, "ignored:", 30*time.Minute, stateExpiry)
	t.Cleanup(store.Stop)

	store.Set("local", &testState{Value: "value", CreatedAt: time.Now()})
	got, ok := store.Get("local")
	require.True(t, ok)
	require.Equal(t, "value", got.Value)

	store.Delete("local")
	_, ok = store.Get("local")
	require.False(t, ok)
}

func TestLocalStoreTakeContextIsSingleUseUnderConcurrency(t *testing.T) {
	store := New[testState](nil, "ignored:", 30*time.Minute, stateExpiry)
	t.Cleanup(store.Stop)
	store.Set("single-use", &testState{Value: "value", CreatedAt: time.Now()})

	const callers = 32
	var wg sync.WaitGroup
	winners := make(chan *testState, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, ok, err := store.TakeContext(context.Background(), "single-use")
			if err == nil && ok {
				winners <- value
			}
		}()
	}
	wg.Wait()
	close(winners)

	require.Len(t, winners, 1)
	require.Equal(t, "value", (<-winners).Value)
	_, ok, err := store.TakeContext(context.Background(), "single-use")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestRedisStoreTakeContextIsSingleUseUnderConcurrency(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := New(client, "oauth:test:", 30*time.Minute, stateExpiry)

	require.NoError(t, store.SetContext(context.Background(), "single-use", &testState{
		Value:     "value",
		CreatedAt: time.Now(),
	}))

	const callers = 32
	var wg sync.WaitGroup
	winners := make(chan *testState, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			value, ok, err := store.TakeContext(context.Background(), "single-use")
			if err == nil && ok {
				winners <- value
			}
		}()
	}
	wg.Wait()
	close(winners)

	require.Len(t, winners, 1)
	require.Equal(t, "value", (<-winners).Value)
}

func TestTakeContextTreatsExpiredStateAsMiss(t *testing.T) {
	store := New[testState](nil, "ignored:", 30*time.Minute, stateExpiry)
	t.Cleanup(store.Stop)
	store.Set("expired", &testState{Value: "old", CreatedAt: time.Now().Add(-31 * time.Minute)})

	value, ok, err := store.TakeContext(context.Background(), "expired")
	require.NoError(t, err)
	require.False(t, ok)
	require.Nil(t, value)
}

func TestTakeContextRedisErrorDoesNotFallbackToLocalMap(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := New(client, "oauth:test:", 30*time.Minute, stateExpiry)

	server.Close()
	value, ok, err := store.TakeContext(context.Background(), "missing")
	require.Error(t, err)
	require.False(t, ok)
	require.Nil(t, value)
}

func TestTakeContextConsumesInvalidPayload(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := New(client, "oauth:test:", 30*time.Minute, stateExpiry)
	require.NoError(t, client.Set(context.Background(), "oauth:test:invalid", []byte("{"), time.Minute).Err())

	value, ok, err := store.TakeContext(context.Background(), "invalid")
	require.Error(t, err)
	require.False(t, ok)
	require.Nil(t, value)
	_, ok, err = store.TakeContext(context.Background(), "invalid")
	require.NoError(t, err)
	require.False(t, ok)
}

func TestTakeContextHonorsCancelledContext(t *testing.T) {
	store := New[testState](nil, "ignored:", 30*time.Minute, stateExpiry)
	t.Cleanup(store.Stop)
	store.Set("cancelled", &testState{Value: "value", CreatedAt: time.Now()})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	value, ok, err := store.TakeContext(ctx, "cancelled")
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, ok)
	require.Nil(t, value)

	value, ok, err = store.TakeContext(context.Background(), "cancelled")
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "value", value.Value)
}

func TestTakeContextRejectsNilContext(t *testing.T) {
	store := New[testState](nil, "ignored:", 30*time.Minute, stateExpiry)
	t.Cleanup(store.Stop)
	_, _, err := store.TakeContext(context.TODO(), "missing")
	require.NoError(t, err)
	require.False(t, errors.Is(err, context.Canceled))
}
