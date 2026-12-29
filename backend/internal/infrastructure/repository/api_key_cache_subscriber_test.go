package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyCacheVersionedFillRejectsStaleRevision(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	cache, ok := NewAPIKeyCache(client).(*apiKeyCache)
	require.True(t, ok)
	ctx := context.Background()
	entry := &domain.APIKeyAuthCacheEntry{NotFound: true}

	key := "key-versioned"
	_, revision, err := cache.GetAuthCacheForFill(ctx, key)
	require.NoError(t, err)
	require.Equal(t, "0", revision)
	require.NoError(t, cache.DeleteAuthCache(ctx, key))
	written, err := cache.SetAuthCacheIfCurrent(ctx, key, entry, time.Minute, revision)
	require.NoError(t, err)
	require.False(t, written)
	_, err = cache.GetAuthCache(ctx, key)
	require.ErrorIs(t, err, redis.Nil)
}

func TestAPIKeyCacheSubscriber_BlocksUntilContextCancellation(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer func() { _ = client.Close() }()
	cache := NewAPIKeyCache(client)
	ctx, cancel := context.WithCancel(context.Background())
	received := make(chan string, 1)
	returned := make(chan error, 1)
	go func() {
		returned <- cache.SubscribeAuthCacheInvalidation(ctx, func(value string) {
			// Readiness retries may leave duplicate messages queued; they must not
			// block the subscriber from observing cancellation.
			select {
			case received <- value:
			default:
			}
		})
	}()

	var value string
	require.Eventually(t, func() bool {
		require.NoError(t, client.Publish(context.Background(), authCacheInvalidateChannel, "hash").Err())
		select {
		case value = <-received:
			return true
		default:
			return false
		}
	}, time.Second, 10*time.Millisecond)
	require.Equal(t, "hash", value)
	select {
	case err := <-returned:
		t.Fatalf("subscriber returned while connection was active: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-returned:
		require.True(t, errors.Is(err, context.Canceled))
	case <-time.After(time.Second):
		t.Fatal("subscriber did not stop after context cancellation")
	}
}
