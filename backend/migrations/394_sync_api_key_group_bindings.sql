-- 主组未变时，备选顺序、倍率上限和历史绑定修复也必须使鉴权快照失效。
CREATE OR REPLACE FUNCTION enqueue_api_key_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        PERFORM enqueue_auth_cache_invalidation(OLD.key);
        RETURN OLD;
    END IF;
    IF OLD.key IS DISTINCT FROM NEW.key
       OR OLD.status IS DISTINCT FROM NEW.status
       OR OLD.deleted_at IS DISTINCT FROM NEW.deleted_at
       OR OLD.user_id IS DISTINCT FROM NEW.user_id
       OR OLD.group_id IS DISTINCT FROM NEW.group_id
       OR OLD.group_bindings IS DISTINCT FROM NEW.group_bindings
       OR OLD.ip_whitelist IS DISTINCT FROM NEW.ip_whitelist
       OR OLD.ip_blacklist IS DISTINCT FROM NEW.ip_blacklist
       OR OLD.expires_at IS DISTINCT FROM NEW.expires_at THEN
        PERFORM enqueue_auth_cache_invalidation(OLD.key);
        IF NEW.deleted_at IS NULL AND NEW.key IS DISTINCT FROM OLD.key THEN
            PERFORM enqueue_auth_cache_invalidation(NEW.key);
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE FUNCTION enqueue_user_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    target_user_id BIGINT;
BEGIN
    target_user_id := OLD.id;
    IF TG_OP = 'UPDATE'
       AND OLD.status IS NOT DISTINCT FROM NEW.status
       AND OLD.role IS NOT DISTINCT FROM NEW.role
       AND OLD.request_scheduling_tier IS NOT DISTINCT FROM NEW.request_scheduling_tier
       AND OLD.restrict_public_groups IS NOT DISTINCT FROM NEW.restrict_public_groups
       AND OLD.deleted_at IS NOT DISTINCT FROM NEW.deleted_at THEN
        RETURN NEW;
    END IF;

    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM api_keys AS k
    WHERE k.user_id = target_user_id
      AND k.deleted_at IS NULL
      AND k.key <> '';
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;

-- 184 只覆盖专属主组。限制公开组的用户和有备选组的 Key 同样需要撤销旧权限。
CREATE OR REPLACE FUNCTION enqueue_allowed_group_auth_cache_invalidation()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND (OLD.user_id, OLD.group_id) = (NEW.user_id, NEW.group_id) THEN
        RETURN NULL;
    END IF;
    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT DISTINCT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM (VALUES (OLD.user_id, OLD.group_id), (NEW.user_id, NEW.group_id)) AS delta(uid, gid)
    JOIN users u ON u.id = delta.uid
    JOIN groups g ON g.id = delta.gid
    JOIN api_keys k ON k.user_id = delta.uid
    WHERE k.deleted_at IS NULL AND k.key <> ''
      AND (g.is_exclusive OR u.restrict_public_groups)
      AND (k.group_id = g.id OR k.group_bindings @> jsonb_build_array(jsonb_build_object('group_id', g.id)));
    RETURN NULL;
END;
$$;

-- 旧管理端只改过 group_id。按管理员选择修复冲突，解绑时不恢复旧候选。
-- 正常多组配置保持原样。改组时保留目标已有的倍率保护，单候选沿用原上限。
UPDATE api_keys AS k
SET group_bindings = CASE
        WHEN k.group_id IS NULL THEN '[]'::jsonb
        WHEN jsonb_array_length(k.group_bindings) = 1 THEN
            jsonb_build_array((k.group_bindings->0) || jsonb_build_object('group_id', k.group_id))
        ELSE jsonb_build_array(COALESCE(
            (SELECT b FROM jsonb_array_elements(k.group_bindings) AS b
             WHERE b->>'group_id' = k.group_id::text LIMIT 1),
            jsonb_build_object('group_id', k.group_id)
        ))
    END,
    updated_at = NOW()
WHERE k.deleted_at IS NULL
  AND jsonb_typeof(k.group_bindings) = 'array'
  AND ((k.group_id IS NULL AND k.group_bindings <> '[]'::jsonb)
    OR (k.group_id IS NOT NULL AND (k.group_bindings->0->>'group_id') IS DISTINCT FROM k.group_id::text));
