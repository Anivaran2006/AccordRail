-- Transactional consumer inbox for idempotent at-least-once event handling.
-- Stores deduplication markers without event payloads so duplicate handling
-- cannot leak commercial or sensitive payload data.
CREATE TABLE consumer_inbox (
    consumer_id text NOT NULL CHECK (btrim(consumer_id) <> '' AND char_length(consumer_id) <= 255),
    event_id text NOT NULL CHECK (btrim(event_id) <> '' AND char_length(event_id) <= 255),
    event_type text CHECK (event_type IS NULL OR (btrim(event_type) <> '' AND char_length(event_type) <= 255)),
    organization_id uuid,
    processed_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (consumer_id, event_id),
    CONSTRAINT chk_consumer_inbox_expires_after_processed CHECK (expires_at > processed_at)
);

CREATE INDEX idx_consumer_inbox_expires_at
    ON consumer_inbox (expires_at);
