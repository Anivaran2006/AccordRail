-- Append-only audit trail for attributable business decisions and state changes.
-- Enforces required actor, organization, action, and resource identifiers,
-- structured JSON object metadata, and database-level immutability.
CREATE TABLE audit_events (
    id text PRIMARY KEY CHECK (btrim(id) <> ''),
    organization_id text NOT NULL CHECK (btrim(organization_id) <> ''),
    actor_id text NOT NULL CHECK (btrim(actor_id) <> ''),
    action text NOT NULL CHECK (btrim(action) <> ''),
    resource_type text NOT NULL CHECK (btrim(resource_type) <> ''),
    resource_id text NOT NULL CHECK (btrim(resource_id) <> ''),
    occurred_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now(),
    metadata jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(metadata) = 'object')
);

CREATE INDEX idx_audit_events_org_occurred
    ON audit_events (organization_id, occurred_at DESC, id DESC);

CREATE INDEX idx_audit_events_org_resource_occurred
    ON audit_events (organization_id, resource_type, resource_id, occurred_at DESC, id DESC);

CREATE INDEX idx_audit_events_org_actor_occurred
    ON audit_events (organization_id, actor_id, occurred_at DESC, id DESC);

CREATE OR REPLACE FUNCTION prevent_audit_event_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'audit_events rows are append-only and cannot be updated or deleted';
END;
$$;

CREATE TRIGGER trg_audit_events_immutable
    BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW
    EXECUTE FUNCTION prevent_audit_event_mutation();
