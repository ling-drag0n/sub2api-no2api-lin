package repository

import (
	"context"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/redis/go-redis/v9"
)

// 切换发行仓库后，不复用旧实例缓存的版本和下载链接。
const updateCacheKey = "update:latest:" + domain.ReleaseRepository

type updateCache struct {
	rdb *redis.Client
}

func NewUpdateCache(rdb *redis.Client) ports.UpdateCache {
	return &updateCache{rdb: rdb}
}

func (c *updateCache) GetUpdateInfo(ctx context.Context) (string, error) {
	return c.rdb.Get(ctx, updateCacheKey).Result()
}

func (c *updateCache) SetUpdateInfo(ctx context.Context, data string, ttl time.Duration) error {
	return c.rdb.Set(ctx, updateCacheKey, data, ttl).Err()
}
