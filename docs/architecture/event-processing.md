# Event processing architecture

The product needs durable coordination for retries, duplicate delivery, partial failures, and process restarts. The intended first implementation is PostgreSQL-backed and uses a transactional outbox; no broker or workflow engine is currently justified.

## Intended write and delivery flow

1. In one PostgreSQL transaction, persist the business state change and an outbox event.
2. A worker claims eligible rows using a concurrency-safe lease or `FOR UPDATE SKIP LOCKED` pattern.
3. A consumer applies the operation idempotently and records delivery/processing outcome.
4. Retry transient failures with bounded backoff; retain terminal failures for operator review.
5. External consumers deduplicate with stable event IDs and source references.

Business state and outbox insertion must commit together. Processing is at least once; exactly-once external effects are not assumed. External handoffs need idempotency keys and explicit reconciliation of uncertain outcomes.


## Per-aggregate ordering

Claiming and stale-lease reclamation preserve per-aggregate order without serializing unrelated aggregates:

- An aggregate stream is scoped by `(aggregate_type, aggregate_id, organization_id)` using null-safe comparison (`IS NOT DISTINCT FROM`) so `NULL` organization events only order against other `NULL` organization events for the same aggregate.
- Among rows visible to a claim, events within an aggregate stream are ordered by `(created_at, id)` ascending, giving a deterministic tie-break when multiple events share the same timestamp (for example, events inserted in one transaction). This is a deterministic order for visible rows. It cannot establish commit order across concurrent producers or anticipate uncommitted events.
- Both stale-lease reclamation and due event claiming exclude a candidate row when any earlier nonterminal row (`pending`, `failed`, or `processing`, including rows whose `next_attempt_at` is in the future or whose lease is still active) exists in the same aggregate stream.
- Only terminal states (`succeeded` and `dead_letter`) release the next event in the aggregate stream. The claim transaction runs a bounded dead-letter sweep for expired, exhausted leases first so a dead-lettered head releases its successor in the same transaction.
- Sweep, reclaim, and due claim queries use `FOR UPDATE ... SKIP LOCKED` (specifically `FOR UPDATE OF e SKIP LOCKED` for candidate selection) and deterministic `id ASC` tie-breaks so independent aggregates remain claimable concurrently even when another aggregate's head row is locked.
- Partial index `idx_outbox_events_nonterminal_aggregate_order` on `(aggregate_type, aggregate_id, organization_id, created_at, id) WHERE status IN ('pending', 'failed', 'processing')` supports the nonterminal head-of-line check.
- `idempotency_key` deduplication, bounded batch/sweep limits, and optimistic lease fencing on `(id, status = 'processing', locked_by, attempts)` remain enforced.

## Current status

The repository includes the PostgreSQL outbox schema (`migrations/0002_transactional_outbox.up.sql`, `migrations/0003_outbox_aggregate_ordering.up.sql`), the store and worker claim loop (`internal/workflow/outbox`), and worker process wiring (`services/worker`). No domain producers or registered event handlers exist yet. Event envelopes, retention/pruning, poison-event operational workflows, and external publication guarantees still need validation before the first producer is built.

## V1 event envelope

The repository now has a PostgreSQL outbox schema, claim and lease implementation,
retry and dead-letter behavior, and a transport-neutral event envelope contract.
Domain producers and external consumers still need implementation; the envelope
does not add a broker or schema registry.

The Go contract is implemented in `internal/events/Envelope`:

```json
{
  "schema_version": 1,
  "event_id": "2aa1e456-9ef2-4f0e-a4c1-8aee8c4e71a2",
  "event_type": "invoice.created",
  "aggregate_type": "invoice",
  "aggregate_id": "inv_123",
  "organization_id": "11111111-1111-1111-1111-111111111111",
  "occurred_at": "2027-01-01T12:30:00Z",
  "payload": {
    "invoice_id": "inv_123",
    "amount_minor": 100,
    "currency": "USD"
  }
}
```

Required fields are:

- `schema_version`
- `event_id`
- `event_type`
- `aggregate_type`
- `aggregate_id`
- `occurred_at`
- `payload`

`organization_id` is optional.

`payload` must be a valid JSON object. It remains opaque to the envelope
contract. JSON numbers are preserved without floating-point conversion.

Schema version `1` is the currently supported major envelope version.
Unsupported major versions return `ErrUnsupportedSchemaVersion`. A decoder
must not silently reinterpret an identified unsupported envelope as a legacy
business payload.

Unknown top-level envelope fields are accepted as additive optional fields.
Older consumers may ignore them while supported required fields remain
unchanged. Renaming fields, changing field types, or changing field meaning
requires a new major schema version.

## Outbox compatibility

The `internal/workflow/outbox` adapter stores the complete V1 envelope in the
existing `payload` JSONB column. It also copies `event_type`,
`aggregate_type`, `aggregate_id`, and `organization_id` into their existing
outbox columns.

`Envelope.EventID` is mapped to `NewEvent.IdempotencyKey`. The database-generated
`outbox_events.id` remains a separate internal row identifier and must not be
used as the producer-supplied event ID.

Persisted envelopes use an explicit reserved discriminator:

```json
"_accordrail_envelope": {
  "format": "accordrail.event-envelope",
  "version": 1
}
```

This object is stored alongside the public V1 envelope fields in the existing
`payload` JSONB column. For example:

```json
{
  "_accordrail_envelope": {
    "format": "accordrail.event-envelope",
    "version": 1
  },
  "schema_version": 1,
  "event_id": "evt_123",
  "event_type": "invoice.created",
  "aggregate_type": "invoice",
  "aggregate_id": "inv_123",
  "occurred_at": "2027-01-01T12:30:00Z",
  "payload": {}
}
```

Only a payload with the exact discriminator object is identified as persisted
envelope data. The public `events.Envelope` JSON contract remains unchanged; the
discriminator is persisted outbox metadata that older consumers ignore because
top-level unknown fields are accepted.

If `_accordrail_envelope` is present but is not the exact object shown above,
the payload is treated as a malformed discriminator-bearing persisted envelope
and returns `events.ErrInvalidEnvelope`; it is never downgraded to legacy
handling.

The presence of `schema_version`, `event_id`, `occurred_at`, or an
envelope-like field alone does not identify an envelope. A payload without the
exact discriminator remains legacy and is preserved as-is in a compatibility
envelope.

For a positively identified envelope, malformed or unsupported envelope payloads
return typed errors. The adapter never downgrades them to legacy payloads.

Decoded envelope metadata is checked against the duplicated outbox columns.
Event type, aggregate type and ID, organization ID, and idempotency key/event ID
must agree or the adapter returns `ErrEnvelopeMetadataMismatch`.

Legacy payloads are wrapped for adapter consumers using the existing database
row metadata and `CreatedAt`. Their compatibility `EventID` is derived from the
database row ID and is explicitly not a producer-supplied event ID.

Existing worker handlers continue receiving `Event.Payload` unchanged. The
adapter does not replace handler payloads or change worker dispatch, Ack/Fail,
retry, leasing, or dead-letter behavior. Envelope-aware handler dispatch can
be added separately only when the handler contract is intentionally changed.

## Transactional consumer inbox

The repository also provides a PostgreSQL-backed consumer inbox primitive
(`migrations/0006_consumer_inbox.up.sql` and `internal/workflow/inbox`) for
idempotent at-least-once event handling.

### Keying and concurrency semantics

- Deduplication markers are keyed by `(consumer_id, event_id)` as the table
  primary key, allowing independent consumers to process the same event
  independently while preventing any single consumer from committing the same
  event twice.
- `Store.Record` and `Store.RecordEnvelope` require a caller-owned `pgx.Tx` and
  execute `INSERT ... ON CONFLICT (consumer_id, event_id) DO NOTHING`. Under
  PostgreSQL `READ COMMITTED`, concurrent transactions attempting to record the
  same `(consumer_id, event_id)` serialize on the unique index: at most one
  committed transaction receives `StatusAccepted`, while concurrent duplicates
  wait for the first transaction's outcome and receive `StatusDuplicate` if it
  commits (or may retry/acquire if it rolls back).
- Duplicate responses return the originally recorded metadata (`ConsumerID`,
  `EventID`, `EventType`, `OrganizationID`, `ProcessedAt`, `ExpiresAt`) without
  persisting or returning event payload data.

### Transaction boundaries and external side-effect limitations

- **Local database mutations:** Callers must pass the same `pgx.Tx` used for
  their local PostgreSQL state changes to `Store.Record` / `Store.RecordEnvelope`.
  If the local mutation fails and the transaction rolls back, the inbox marker
  also rolls back so a subsequent retry can process the event.
- **External / remote side effects:** The consumer inbox does **not** make
  remote HTTP calls, webhooks, S3 writes, or third-party provider side effects
  atomic or exactly-once. A process crash or timeout between calling an external
  system and committing the PostgreSQL transaction can still leave the external
  effect applied without an inbox marker. Remote handoffs must still use
  provider idempotency keys and explicit reconciliation.

### Identifier validation and retention

- `consumer_id`, `event_id`, and optional `event_type` must be non-empty, at
  most 255 bytes, and free of whitespace or control characters. Optional
  `organization_id` must be a valid UUID.
- Every inbox marker records `processed_at` (UTC) and `expires_at` (defaulting
  to 30 days via `DefaultRetention`, minimum 1 second).
- `Store.PruneExpired` deletes expired rows in bounded batches (`expires_at <= now()`).
  Retention must exceed the maximum expected redelivery window of the event
  source: once an expired marker is pruned, a later redelivery of the same
  `event_id` will be treated as `StatusAccepted`.


