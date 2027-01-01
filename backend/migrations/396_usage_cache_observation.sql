-- 保留旧记录原状。仅新请求有脱敏后的上游快照，随用量记录一起清理。
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS cache_observation jsonb;
