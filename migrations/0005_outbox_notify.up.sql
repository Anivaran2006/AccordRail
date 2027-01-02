-- Lightweight wake-up signal for outbox workers using PostgreSQL LISTEN/NOTIFY.
-- Emits an empty payload so no commercial data, tenant IDs, or secrets ever
-- traverse notifications. PostgreSQL delivers NOTIFY only after transaction commit.
CREATE OR REPLACE FUNCTION notify_outbox_event()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    PERFORM pg_notify('accordrail_outbox', '');
    RETURN NULL;
END;
$$;

CREATE TRIGGER trg_outbox_events_notify
    AFTER INSERT ON outbox_events
    FOR EACH STATEMENT
    EXECUTE FUNCTION notify_outbox_event();
