CREATE TABLE IF NOT EXISTS idempotency_keys (
    organization_id       TEXT        NOT NULL,
    actor_id              TEXT        NOT NULL,
    operation             TEXT        NOT NULL,
    idempotency_key       TEXT        NOT NULL,
    request_fingerprint   TEXT        NOT NULL,
    status                TEXT        NOT NULL CHECK (status IN ('in_progress', 'completed')),
    response_status       INTEGER,
    response_content_type TEXT,
    response_body         BYTEA,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at            TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (organization_id, actor_id, operation, idempotency_key)
);

CREATE INDEX IF NOT EXISTS idx_idempotency_keys_expires_at
    ON idempotency_keys (expires_at);
