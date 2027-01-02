# ADR-0005: PostgreSQL transactional outbox

- **Status:** Proposed
- **Date:** 2026-12-26
- **Decision owners:** AccordRail maintainers

## Context

Persisted commercial changes will need durable follow-up work and external event delivery without losing work when a process fails between database commit and publication.

## Decision

Propose writing business state and an outbox event in the same PostgreSQL transaction, then processing records at least once with idempotent consumers, bounded retries, and visible terminal failures. Do not add a broker before throughput or integration requirements justify one.

## Alternatives considered

- In-process goroutines: unsafe across restarts and process failure.
- Broker-first: adds infrastructure before there is a measured need.

## Consequences

Database and event intent remain atomic. Consumers and external side effects still require idempotency; exactly-once delivery is not promised. An initial PostgreSQL outbox schema (`migrations/0002_transactional_outbox.up.sql`), per-aggregate ordering partial index (`migrations/0003_outbox_aggregate_ordering.up.sql`), and store/worker implementation (`internal/workflow/outbox`) exist, while domain producers and registered handlers are not yet wired.

## Validation required

Validate event envelope, per-aggregate ordering semantics under real traffic, claim/lease strategy, retry policy, retention, poison-event handling, and integration publication guarantees with the first concrete workflow.
