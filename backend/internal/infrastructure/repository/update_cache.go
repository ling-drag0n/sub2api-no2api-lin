package repository

import (
	"context"
	"time"

	"github.com/DR-lin-eng/sub2api-no2api/internal/ports"
	"github.com/redis/go-redis/v9"
)

// 切换发行仓库后，不复用旧实例缓存的版本和下载链接。
func updateCacheKey(repo string) string {
	return "update:latest:" + repo
}

type updateCache struct {
	rdb *redis.Client
}

func NewUpdateCache(rdb *redis.Client) ports.UpdateCache {
	return &updateCache{rdb: rdb}
}

func (c *updateCache) GetUpdateInfo(ctx context.Context, repo string) (string, error) {
	return c.rdb.Get(ctx, updateCacheKey(repo)).Result()
}

func (c *updateCache) SetUpdateInfo(ctx context.Context, repo, data string, ttl time.Duration) error {
	return c.rdb.Set(ctx, updateCacheKey(repo), data, ttl).Err()
}
