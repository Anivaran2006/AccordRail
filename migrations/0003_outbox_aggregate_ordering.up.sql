-- Supports per-aggregate head-of-line checks in outbox reclaim and claim queries.
-- Matches nonterminal rows ordered by (created_at, id) within
-- (aggregate_type, aggregate_id, organization_id) with null-safe org scoping.
-- Note: migrations run inside a transaction, so CONCURRENTLY is not used here.
CREATE INDEX idx_outbox_events_nonterminal_aggregate_order
    ON outbox_events (aggregate_type, aggregate_id, organization_id, created_at, id)
    WHERE status IN ('pending', 'failed', 'processing');
