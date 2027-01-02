DROP TRIGGER IF EXISTS trg_audit_events_immutable ON audit_events;
DROP FUNCTION IF EXISTS prevent_audit_event_mutation();
DROP INDEX IF EXISTS idx_audit_events_org_actor_occurred;
DROP INDEX IF EXISTS idx_audit_events_org_resource_occurred;
DROP INDEX IF EXISTS idx_audit_events_org_occurred;
DROP TABLE IF EXISTS audit_events;
