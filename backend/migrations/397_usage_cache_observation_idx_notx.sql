CREATE INDEX CONCURRENTLY IF NOT EXISTS usage_logs_cache_conversation_idx
    ON usage_logs (
        api_key_id,
        (cache_observation->>'conversation'),
        ((cache_observation->>'completed_at')::bigint) DESC,
        id DESC
    )
    WHERE cache_observation->>'conversation' IS NOT NULL;
