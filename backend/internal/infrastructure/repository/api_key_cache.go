package repository

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/application/identity"
	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/redis/go-redis/v9"
)

const (
	apiKeyRateLimitKeyPrefix   = "apikey:ratelimit:"
	apiKeyRateLimitDuration    = 24 * time.Hour
	apiKeyCreateCountKeyPrefix = "apikey:create_count:"
	apiKeyAuthCachePrefix      = "apikey:auth:"
	apiKeyAuthRevisionPrefix   = "apikey:auth-rev:"
	authCacheInvalidateChannel = "auth:cache:invalidate"
)

// apiKeyRateLimitKey generates the Redis key for API key creation rate limiting.
func apiKeyRateLimitKey(userID int64) string {
	return fmt.Sprintf("%s%d", apiKeyRateLimitKeyPrefix, userID)
}

func apiKeyCreateCountKey(userID int64) string {
	return fmt.Sprintf("%s%d", apiKeyCreateCountKeyPrefix, userID)
}

// apiKeyCreateCountScript increments a fixed-window counter. The TTL is set
// only when missing, so later creations never extend the window and a key can
// never be left without expiry. Works on Redis versions without EXPIRE NX.
var apiKeyCreateCountScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return n
`)

func apiKeyAuthCacheKey(key string) string {
	name, _ := apiKeyAuthCacheNames(key)
	return name
}

func apiKeyAuthCacheNames(key string) (string, string) {
	if len(key) != 2*sha256.Size || strings.Trim(key, "0123456789abcdef") != "" {
		key = fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	}
	return apiKeyAuthCachePrefix + key, apiKeyAuthRevisionPrefix + key[:3]
}

type apiKeyCache struct {
	rdb *redis.Client
}

func NewAPIKeyCache(rdb *redis.Client) ports.APIKeyCache {
	return &apiKeyCache{rdb: rdb}
}

func (c *apiKeyCache) GetCreateAttemptCount(ctx context.Context, userID int64) (int, error) {
	key := apiKeyRateLimitKey(userID)
	count, err := c.rdb.Get(ctx, key).Int()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return count, err
}

func (c *apiKeyCache) IncrementCreateAttemptCount(ctx context.Context, userID int64) error {
	key := apiKeyRateLimitKey(userID)
	pipe := c.rdb.Pipeline()
	pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, apiKeyRateLimitDuration)
	_, err := pipe.Exec(ctx)
	return err
}

func (c *apiKeyCache) IncrementCreateCount(ctx context.Context, userID int64, window time.Duration) (int64, error) {
	return apiKeyCreateCountScript.Run(ctx, c.rdb, []string{apiKeyCreateCountKey(userID)}, window.Milliseconds()).Int64()
}

func (c *apiKeyCache) IncrementDailyUsage(ctx context.Context, apiKey string) error {
	return c.rdb.Incr(ctx, apiKey).Err()
}

func (c *apiKeyCache) SetDailyUsageExpiry(ctx context.Context, apiKey string, ttl time.Duration) error {
	return c.rdb.Expire(ctx, apiKey, ttl).Err()
}

func (c *apiKeyCache) GetAuthCache(ctx context.Context, key string) (*domain.APIKeyAuthCacheEntry, error) {
	val, err := c.rdb.Get(ctx, apiKeyAuthCacheKey(key)).Bytes()
	if err != nil {
		return nil, err
	}
	var entry domain.APIKeyAuthCacheEntry
	if err := json.Unmarshal(val, &entry); err != nil {
		return nil, err
	}
	return &entry, nil
}

func (c *apiKeyCache) SetAuthCache(ctx context.Context, key string, entry *domain.APIKeyAuthCacheEntry, ttl time.Duration) error {
	if entry == nil {
		return nil
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return c.rdb.Set(ctx, apiKeyAuthCacheKey(key), payload, ttl).Err()
}

func (c *apiKeyCache) GetAuthCacheForFill(ctx context.Context, key string) (*domain.APIKeyAuthCacheEntry, string, error) {
	name, revisionKey := apiKeyAuthCacheNames(key)
	values, err := c.rdb.MGet(ctx, name, revisionKey).Result()
	if err != nil {
		return nil, "", err
	}
	if len(values) != 2 {
		return nil, "", errors.New("unexpected auth cache MGET response")
	}
	revision := "0"
	if values[1] != nil {
		raw, ok := values[1].(string)
		n, parseErr := strconv.ParseUint(raw, 10, 63)
		if !ok || parseErr != nil || strconv.FormatUint(n, 10) != raw {
			return nil, "", errors.New("invalid auth cache revision")
		}
		revision = raw
	}
	if values[0] == nil {
		return nil, revision, nil
	}
	raw, ok := values[0].(string)
	if !ok {
		return nil, "", errors.New("invalid auth cache value")
	}
	var entry domain.APIKeyAuthCacheEntry
	if err := json.Unmarshal([]byte(raw), &entry); err != nil {
		return nil, "", err
	}
	return &entry, revision, nil
}

var setAuthCacheIfCurrentScript = redis.NewScript(`
local revision = redis.call("GET", KEYS[2]) or "0"
if revision ~= ARGV[1] then return 0 end
local kind = redis.call("TYPE", KEYS[1])
if type(kind) == "table" then kind = kind.ok end
if kind ~= "none" and kind ~= "string" then
  return redis.error_reply("unexpected auth cache type")
end
redis.call("SET", KEYS[1], ARGV[2], "PX", ARGV[3])
return 1
`)

func (c *apiKeyCache) SetAuthCacheIfCurrent(ctx context.Context, key string, entry *domain.APIKeyAuthCacheEntry, ttl time.Duration, revision string) (bool, error) {
	if entry == nil || revision == "" || ttl <= 0 {
		return false, nil
	}
	payload, err := json.Marshal(entry)
	if err != nil {
		return false, err
	}
	name, revisionKey := apiKeyAuthCacheNames(key)
	written, err := setAuthCacheIfCurrentScript.Run(ctx, c.rdb, []string{name, revisionKey}, revision, payload, max(ttl.Milliseconds(), int64(1))).Int64()
	return written == 1, err
}

func (c *apiKeyCache) DeleteAuthCache(ctx context.Context, key string) error {
	name, revisionKey := apiKeyAuthCacheNames(key)
	pipe := c.rdb.TxPipeline()
	pipe.Incr(ctx, revisionKey)
	pipe.Del(ctx, name)
	_, err := pipe.Exec(ctx)
	return err
}

// PublishAuthCacheInvalidation publishes a cache invalidation message to all instances
func (c *apiKeyCache) PublishAuthCacheInvalidation(ctx context.Context, cacheKey string) error {
	return c.rdb.Publish(ctx, authCacheInvalidateChannel, cacheKey).Err()
}

// SubscribeAuthCacheInvalidation subscribes to cache invalidation messages
func (c *apiKeyCache) SubscribeAuthCacheInvalidation(ctx context.Context, handler func(cacheKey string)) error {
	pubsub := c.rdb.Subscribe(ctx, authCacheInvalidateChannel)

	// Verify subscription is working
	first, err := pubsub.Receive(ctx)
	if err != nil {
		_ = pubsub.Close()
		return fmt.Errorf("subscribe to auth cache invalidation: %w", err)
	}
	ack, ok := first.(*redis.Subscription)
	if !ok || ack.Kind != "subscribe" || ack.Channel != authCacheInvalidateChannel {
		_ = pubsub.Close()
		return errors.New("auth cache subscription not acknowledged")
	}

	defer func() {
		if err := pubsub.Close(); err != nil {
			log.Printf("Warning: failed to close auth cache invalidation pubsub: %v", err)
		}
	}()
	identity.NotifyAuthCacheSubscriptionReady(ctx)

	ch := pubsub.ChannelWithSubscriptions()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case event, ok := <-ch:
			if !ok {
				return errors.New("auth cache invalidation pubsub channel closed")
			}
			switch msg := event.(type) {
			case *redis.Subscription:
				if msg.Kind != "subscribe" || msg.Channel != authCacheInvalidateChannel {
					return errors.New("auth cache invalidation subscription lost")
				}
				identity.NotifyAuthCacheSubscriptionReady(ctx)
			case *redis.Message:
				if msg.Channel == authCacheInvalidateChannel {
					handler(msg.Payload)
				}
			}
		}
	}
}
