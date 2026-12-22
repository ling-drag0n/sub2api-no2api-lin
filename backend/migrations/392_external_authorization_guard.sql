-- Durable state for external OpenAI/Codex OAuth authorization jobs.
-- Secrets are application-encrypted ciphertext only.

CREATE TABLE IF NOT EXISTS external_authorization_registrations (
    id                      TEXT PRIMARY KEY,
    creator_id              BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    client_item_id          TEXT NOT NULL,
    -- Keep the original local ID even after a hard delete. A missing account
    -- must become a superseded registration, never an implicit new import.
    account_id              BIGINT,
    client_account_id       BIGINT,
    email                   TEXT NOT NULL,
    name                    TEXT NOT NULL,
    enabled                 BOOLEAN NOT NULL DEFAULT TRUE,
    auto_recover            BOOLEAN NOT NULL DEFAULT TRUE,
    revision                BIGINT NOT NULL DEFAULT 1 CHECK (revision > 0),
    login_ciphertext        TEXT NOT NULL,
    draft                   JSONB NOT NULL DEFAULT '{}'::jsonb,
    expected_workspace_id   TEXT NOT NULL DEFAULT '',
    schedule_version        BIGINT NOT NULL DEFAULT 0,
    pause_version           BIGINT,
    last_checked_at         TIMESTAMPTZ,
    next_inspection_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_reason             TEXT NOT NULL DEFAULT '',
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT external_authorization_registrations_client_item_uq
        UNIQUE (creator_id, client_item_id)
);

CREATE UNIQUE INDEX IF NOT EXISTS external_authorization_registrations_account_uq
    ON external_authorization_registrations (account_id)
    WHERE account_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS external_authorization_registrations_inspection_idx
    ON external_authorization_registrations (enabled, next_inspection_at);

CREATE TABLE IF NOT EXISTS external_authorization_jobs (
    id                      TEXT PRIMARY KEY,
    registration_id         TEXT NOT NULL REFERENCES external_authorization_registrations(id) ON DELETE CASCADE,
    account_id              BIGINT REFERENCES accounts(id) ON DELETE SET NULL,
    kind                    TEXT NOT NULL CHECK (kind IN ('automatic', 'manual', 'import')),
    trigger                 TEXT NOT NULL,
    status                  TEXT NOT NULL,
    stage                   TEXT NOT NULL,
    reason                  TEXT NOT NULL DEFAULT '',
    config_version          BIGINT NOT NULL DEFAULT 1,
    secret_version          BIGINT NOT NULL DEFAULT 1,
    attempt                 INTEGER NOT NULL DEFAULT 1 CHECK (attempt > 0),
    baseline_ciphertext     TEXT NOT NULL DEFAULT '',
    challenge_ciphertext    TEXT NOT NULL DEFAULT '',
    lease_token             TEXT NOT NULL DEFAULT '',
    lease_until             TIMESTAMPTZ,
    next_run_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deadline                TIMESTAMPTZ NOT NULL,
    resumed                 BOOLEAN NOT NULL DEFAULT FALSE,
    created_at              TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at              TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS external_authorization_jobs_due_idx
    ON external_authorization_jobs (status, next_run_at);
CREATE INDEX IF NOT EXISTS external_authorization_jobs_registration_created_idx
    ON external_authorization_jobs (registration_id, created_at DESC, id DESC);
DROP INDEX IF EXISTS external_authorization_jobs_active_uq;
CREATE UNIQUE INDEX external_authorization_jobs_active_uq
    ON external_authorization_jobs (registration_id)
    WHERE status IN ('queued', 'running', 'retry_wait');

-- Any account status/scheduling mutation invalidates automatic recovery's
-- ownership token. The registration row is updated only when it exists.
CREATE OR REPLACE FUNCTION external_authorization_guard_account_schedule_version()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.status IS DISTINCT FROM OLD.status
       OR NEW.schedulable IS DISTINCT FROM OLD.schedulable THEN
        UPDATE external_authorization_registrations
           SET schedule_version = schedule_version + 1,
               updated_at = NOW()
         WHERE account_id = NEW.id;
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS trg_external_authorization_guard_account_schedule
    ON accounts;
CREATE TRIGGER trg_external_authorization_guard_account_schedule
AFTER UPDATE OF status, schedulable ON accounts
FOR EACH ROW
EXECUTE FUNCTION external_authorization_guard_account_schedule_version();

INSERT INTO settings (key, value)
VALUES (
    'external_authorization_guard_v1',
    '{"version":1,"enabled":false,"endpoint_url":"","allow_private":false,"auto_recover":true,"inspection_enabled":false,"interval_minutes":30,"concurrency":2,"max_attempts":3,"key_ciphertext":"","trust_version":1}'
)
ON CONFLICT (key) DO NOTHING;
