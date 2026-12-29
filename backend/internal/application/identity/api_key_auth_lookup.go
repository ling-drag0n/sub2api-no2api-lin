package identity

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/DR-lin-eng/sub2api-no2api/internal/domain"
)

// GetByKey 根据Key字符串获取API Key（用于认证）
func (s *APIKeyService) GetByKey(ctx context.Context, key string) (*domain.APIKey, error) {
	// 非 UTF-8 的 key 不可能存在（生成和自定义的 key 都是 ASCII），且 Postgres 会以
	// invalid byte sequence 拒绝该参数；直接按不存在处理，避免返回 500。
	if len(key) == 0 || len(key) > MaxAPIKeyCredentialBytes || !utf8.ValidString(key) {
		return nil, domain.ErrAPIKeyNotFound
	}
	digest := authCacheDigest(key)
	if entry, ok := s.getAuthHotCacheEntry(digest, time.Now()); ok {
		if apiKey, used, err := s.applyAuthHotCacheEntry(key, entry); used {
			if err != nil {
				return nil, fmt.Errorf("get api key: %w", err)
			}
			return apiKey, nil
		}
	}
	cacheKey := authCacheKeyFromDigest(digest)
	epoch := &s.authEpoch[s.authEpochIndex(cacheKey)]
	generation := epoch.Load()
	promote := func(entry *domain.APIKeyAuthCacheEntry) {
		if epoch.Load() != generation {
			return
		}
		s.setAuthHotCacheEntry(digest, key, entry)
		if epoch.Load() != generation {
			s.clearAuthHotCacheEntry(cacheKey)
		}
	}

	var revision string
	entry, cached := s.getLocalAuthCacheEntry(cacheKey, generation)
	if !cached {
		if s.authBloomRejects(ctx, digest) {
			return nil, fmt.Errorf("get api key: %w", domain.ErrAPIKeyNotFound)
		}
		entry, revision = s.getAuthCacheEntry(ctx, cacheKey, generation)
		cached = entry != nil
		if epoch.Load() != generation {
			entry, revision, cached = nil, "", false
		}
	}
	if cached {
		promote(entry)
		if epoch.Load() == generation {
			if apiKey, used, err := s.ApplyAuthCacheEntry(key, entry); used {
				if err != nil {
					return nil, fmt.Errorf("get api key: %w", err)
				}
				return apiKey, nil
			}
		}
	}

	if s.authCfg.singleflight {
		value, err, _ := s.authGroup.Do(fmt.Sprintf("%s:%d:%s", cacheKey, generation, revision), func() (any, error) {
			return s.loadAuthCacheEntry(ctx, key, cacheKey, generation, revision)
		})
		if err != nil {
			return nil, err
		}
		entry, _ := value.(*domain.APIKeyAuthCacheEntry)
		if epoch.Load() == generation {
			promote(entry)
			if apiKey, used, err := s.ApplyAuthCacheEntry(key, entry); used {
				if err != nil {
					return nil, fmt.Errorf("get api key: %w", err)
				}
				return apiKey, nil
			}
		}
	} else {
		entry, err := s.loadAuthCacheEntry(ctx, key, cacheKey, generation, revision)
		if err != nil {
			return nil, err
		}
		if epoch.Load() == generation {
			promote(entry)
			if apiKey, used, err := s.ApplyAuthCacheEntry(key, entry); used {
				if err != nil {
					return nil, fmt.Errorf("get api key: %w", err)
				}
				return apiKey, nil
			}
		}
	}

	apiKey, err := s.lookupAPIKeyForAuth(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}
	apiKey.Key = key
	s.compileAPIKeyIPRules(apiKey)
	return apiKey, nil
}
