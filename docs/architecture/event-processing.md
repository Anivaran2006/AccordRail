# Event processing architecture

The product needs durable coordination for retries, duplicate delivery, partial failures, and process restarts. The intended first implementation is PostgreSQL-backed and uses a transactional outbox; no broker or workflow engine is currently justified.

## Intended write and delivery flow

1. In one PostgreSQL transaction, persist the business state change and an outbox event.
2. A worker claims eligible rows using a concurrency-safe lease or `FOR UPDATE SKIP LOCKED` pattern.
3. A consumer applies the operation idempotently and records delivery/processing outcome.
4. Retry transient failures with bounded backoff; retain terminal failures for operator review.
5. External consumers deduplicate with stable event IDs and source references.

Business state and outbox insertion must commit together. Processing is at least once; exactly-once external effects are not assumed. External handoffs need idempotency keys and explicit reconciliation of uncertain outcomes.

The repository now has a PostgreSQL outbox schema, claim and lease implementation,
retry and dead-letter behavior, and a transport-neutral event envelope contract.
Domain producers and external consumers still need implementation; the envelope
does not add a broker or schema registry.

## V1 event envelope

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
retry, leasing, or dead-letter behavior. Envelope-aware handler dispatch can be
added separately only when the handler contract is intentionally changed.
