# ADR-0008: Settlement handoff architecture and state machine

- **Status:** Accepted direction; details proposed
- **Date:** 2027-01-02
- **Decision owners:** AccordRail maintainers, product owners, finance/security reviewers

## Context

AccordRail coordinates a seven-stage commercial lifecycle: **Agreement → Obligations → Execution → Evidence → Reconciliation → Exception Resolution → Settlement Handoff** (see [product brief](../product/product-brief.md) and [core workflows](../product/core-workflows.md)). Settlement handoff is the boundary where an internally approved commercial outcome leaves AccordRail and enters an external ERP, accounting, or payment system.

This boundary carries high operational and financial risk:

- Duplicate requests, network timeouts, or worker crashes can cause duplicate external instructions if handoff is not idempotent.
- Partial deliveries, unresolved discrepancies, and post-approval disputes must not silently turn into full-value payouts.
- External financial APIs do not guarantee exactly-once execution; delivery relies on at-least-once processing via the PostgreSQL transactional outbox ([ADR-0005](0005-transactional-outbox.md), [event processing](../architecture/event-processing.md)).
- AccordRail must clearly distinguish internal authorization intent (*approved*, *handed off*) from external payment reality (*confirmed*, *failed*, *reversed*).

No settlement domain package, database table, API endpoint, or external payment adapter is implemented yet. This ADR defines the target boundary and state machine before implementation begins.

## Decision

Adopt a non-custodial, immutable, outbox-backed settlement handoff architecture with an explicit eight-state instruction lifecycle separated from external delivery and payment confirmation records.

### Non-Custodial Boundary

AccordRail operates strictly as a commercial coordination and instruction-preparation layer in the initial release:

- **No fund custody:** AccordRail does not hold, pool, escrow, receive, transmit, or settle customer funds.
- **No payment execution:** AccordRail does not act as a bank, money-services business, or payment processor and does not directly initiate clearing or settlement rails.
- **No bank credential storage:** AccordRail does not store raw bank account credentials, routing secrets, card numbers, ACH/SWIFT credentials, or payment-provider signing secrets inside domain records or PostgreSQL business tables.
- Outbound adapters ([integration architecture](../architecture/integration-architecture.md)) receive only minimal, attributable instruction metadata and opaque payer/payee references; any integration credentials reside outside source control in secret management.

### Financial Basis & Discrepancy Handling

Every `SettlementInstruction` is anchored to an immutable **Financial Basis Snapshot** constructed from deterministic, versioned records:

- **Provenance references:** `transaction_id`, `agreement_id`, `agreement_version_number`, specific `reconciliation_run_id` and `rule_set_version` (for example, `v1` or `v2-tax-adjustments`), referenced `invoice_id` values, and any approved credit/debit adjustment references.
- **Exact arithmetic:** All monetary amounts use exact integer minor units paired with a single explicit ISO 4217 `currency_code` (never binary floating-point arithmetic).
- **Integrity marker:** Canonical `basis_digest` (SHA-256 over the serialized snapshot) and UTC `calculated_at` timestamp.
- **Basis classification:** Explicit `basis_type` distinguishing a `full` settlement basis from a `partial` settlement basis; partial settlement is never silently represented as full settlement.

Discrepancy handling follows fail-closed rules:

1. **Blocking unresolved discrepancies:** Unresolved discrepancies affecting price, currency, unmatched adjustment references, over-invoicing, or unapproved variances **block** submission and approval for the affected scope (`ErrUnresolvedDiscrepancy`).
2. **Partial settlement holdback:** When a transaction has both undisputed and disputed portions, an authorized preparer may construct an explicit `partial` Financial Basis Snapshot covering only the verified, undisputed subset. The disputed discrepancies remain open and preserved on the transaction for separate resolution; they are never auto-cleared or hidden by a partial instruction.
3. **Immutable basis snapshots & recalculation:** If a reconciliation run is rerun or a discrepancy is later resolved, the prior instruction's snapshot is never rewritten. A new instruction must be created referencing the new reconciliation run and linking `supersedes_instruction_id`.

### Instruction State Machine

An instruction progresses through **eight lifecycle states**: `draft`, `pending_approval`, `approved`, `handoff_queued`, `handed_off`, `rejected`, `superseded`, and `cancelled`.

> **Alignment with [domain-model.md](../architecture/domain-model.md) §12.2:** The earlier conceptual sketch listed `CONFIRMED` and `FAILED` alongside instruction states. Per [core workflows](../product/core-workflows.md) (*"Handoff status and external payment confirmation are separate facts"*), external delivery and payment facts (`sending`, `indeterminate`, `accepted_by_provider`, `confirmed`, `external_failed`, `external_rejected`, `reversed`) are recorded on separate append-only **Handoff Attempt** and **External Confirmation** records orthogonal to the instruction's lifecycle state. A `handed_off` instruction **never** implies funds have been paid or settled externally.

```mermaid
stateDiagram-v2
    [*] --> draft
    draft --> pending_approval : "SubmitForApproval"
    draft --> cancelled : "Cancel"
    draft --> superseded : "Supersede"
    pending_approval --> approved : "Approve (SoD)"
    pending_approval --> rejected : "Reject (SoD)"
    pending_approval --> cancelled : "Cancel"
    pending_approval --> superseded : "Supersede"
    approved --> handoff_queued : "QueueHandoff (atomic outbox)"
    approved --> superseded : "Supersede (pre-queue)"
    approved --> cancelled : "Cancel (pre-queue)"
    handoff_queued --> handed_off : "RecordHandoffAccepted"
    handoff_queued --> cancelled : "CancelBeforeDispatch (no attempt)"
    handed_off --> [*]
    rejected --> [*]
    superseded --> [*]
    cancelled --> [*]
```

### State-Transition Matrix

All transitions require an authenticated actor with active organization membership scoped to the payer organization ([ADR-0006](0006-multi-tenant-authorization.md)) and exact optimistic-concurrency version matching (`ErrConcurrencyConflict` on stale revision). Role names below (`finance_preparer`, `finance_approver`, `finance_admin`) are conceptual placeholders pending the final RBAC model in ADR-0006.

| From State | To State | Trigger | Precondition (including actor roles & separation of duties) | Error Condition |
|---|---|---|---|---|
| `draft` | `pending_approval` | `SubmitForApproval` | Valid, non-empty Financial Basis Snapshot with single ISO 4217 currency, exact minor-unit total, valid `basis_digest`, zero unresolved blocking discrepancies for the covered scope; actor has `finance_preparer` (or `finance_admin`) in payer org. | `ErrInvalidBasis`, `ErrUnresolvedDiscrepancy`, `ErrUnauthorized` |
| `draft` | `cancelled` | `Cancel` | Non-empty `cancellation_reason`; actor is instruction creator or `finance_admin` in payer org. | `ErrMissingReason`, `ErrUnauthorized` |
| `draft` | `superseded` | `Supersede` | Atomically creates or links a valid replacement instruction (`superseded_by_instruction_id`); actor has `finance_preparer` or `finance_admin` in payer org. | `ErrInvalidReplacement`, `ErrUnauthorized` |
| `pending_approval` | `approved` | `Approve` | **Separation of duties:** `approver_id != creator_id` AND `approver_id != submitter_id`; actor has `finance_approver` (or authorized approver role) in payer org; `basis_digest` unchanged; zero newly opened blocking discrepancies for the covered scope. | `ErrSeparationOfDutiesViolation`, `ErrBasisDigestMismatch`, `ErrUnresolvedDiscrepancy`, `ErrUnauthorized` |
| `pending_approval` | `rejected` | `Reject` | **Separation of duties:** `approver_id != creator_id` AND `approver_id != submitter_id`; actor has `finance_approver` in payer org; non-empty `rejection_reason`. | `ErrSeparationOfDutiesViolation`, `ErrMissingReason`, `ErrUnauthorized` |
| `pending_approval` | `cancelled` | `Cancel` | Non-empty `cancellation_reason`; actor is submitter or `finance_admin` in payer org, before any approval decision is committed. | `ErrMissingReason`, `ErrUnauthorized` |
| `pending_approval` | `superseded` | `Supersede` | Atomically creates/links replacement instruction referencing updated basis; actor has `finance_preparer` or `finance_admin` in payer org. | `ErrInvalidReplacement`, `ErrUnauthorized` |
| `approved` | `handoff_queued` | `QueueHandoff` | Executed in one PostgreSQL transaction writing status transition **and** `outbox_events` record (`ADR-0005`) with deterministic immutable `handoff_idempotency_key`; no active dispute/hold freeze on covered records; actor is `finance_approver` or authorized system dispatcher. | `ErrHandoffHoldActive`, `ErrMissingIdempotencyKey`, `ErrUnauthorized` |
| `approved` | `superseded` | `Supersede` | Allowed **only before** queuing (`handoff_queued`); atomically creates/links replacement instruction; actor has `finance_approver` or `finance_admin` in payer org. | `ErrInstructionAlreadyQueued`, `ErrInvalidReplacement`, `ErrUnauthorized` |
| `approved` | `cancelled` | `Cancel` | Allowed **only before** queuing (`handoff_queued`); non-empty `cancellation_reason`; actor has `finance_approver` or `finance_admin` in payer org. | `ErrInstructionAlreadyQueued`, `ErrMissingReason`, `ErrUnauthorized` |
| `handoff_queued` | `handed_off` | `RecordHandoffAccepted` | Outbound adapter or verified reconciliation workflow records an explicit, attributable external acceptance (`external_reference`, provider UTC timestamp, non-ambiguous ack). **Never** triggered by timeout, HTTP `5xx`, or connection drop. Valid worker lease required. | `ErrMissingExternalReference`, `ErrIndeterminateOutcome`, `ErrLeaseLost` |
| `handoff_queued` | `cancelled` | `CancelBeforeDispatch` | Allowed **only when zero** outbound dispatch attempts have entered `sending` or `indeterminate` (fenced under row lock / optimistic revision); non-empty `cancellation_reason`; actor has `finance_admin` in payer org. | `ErrDispatchAlreadyAttempted`, `ErrMissingReason`, `ErrUnauthorized` |
| `handed_off` | *(any)* | *(none)* | **Terminal** for the instruction lifecycle. Subsequent external settlement facts (`confirmed`, `external_failed`, `reversed`) append to `external_confirmations`. Any re-payment requires a new instruction referencing the external failure/reversal. | `ErrInvalidTransition`, `ErrTerminalStatus` |
| `rejected` | *(any)* | *(none)* | **Terminal.** Cannot be edited or re-submitted; submit a new `draft` instruction instead. | `ErrInvalidTransition`, `ErrTerminalStatus` |
| `superseded` | *(any)* | *(none)* | **Terminal.** Retains immutable link to `superseded_by_instruction_id`. | `ErrInvalidTransition`, `ErrTerminalStatus` |
| `cancelled` | *(any)* | *(none)* | **Terminal.** Retains immutable `cancellation_reason` and cancelling actor. | `ErrInvalidTransition`, `ErrTerminalStatus` |
| *(any valid state)* | *(same state)* | *(repeated)* | Deterministically rejected (or treated as idempotent read-only replay strictly when the caller supplies the exact same `idempotency_key` and identical recorded outcome; conflicting payloads return conflict error). | `ErrInvalidTransition` / `ErrSameStatus` / `ErrIdempotencyConflict` |
| *(any valid state)* | *(unlisted/unknown)* | *(invalid)* | State pair not in the matrix above or target status not in the eight documented states. | `ErrInvalidTransition`, `ErrInvalidStatus` |

#### Prohibited Mutations on Finalized Instructions

Once an instruction reaches `approved`, `handoff_queued`, `handed_off`, `rejected`, `superseded`, or `cancelled`:

- **No commercial mutation:** `amount_minor`, `currency_code`, `basis_type`, `basis_digest`, `reconciliation_run_id`, `rule_set_version`, `invoice_ids`, adjustment references, `payer_org_id`, and `payee_org_id` MUST NOT change.
- **No identity/key mutation after queuing:** `handoff_idempotency_key` and (once set) `external_reference` MUST NOT be overwritten or regenerated.
- **No deletion:** Rows are append-only/historically retained; corrections occur through superseding or new compensating instructions.
- **Enforcement:** Enforce in both the domain layer and PostgreSQL (check constraints + immutability triggers matching `agreement_versions` and `evidence_scan_results`).

### Idempotent Handoff & Uncertain-Outcome Reconciliation

External delivery across the outbox boundary is **at least once**. AccordRail **never assumes** that an external ERP, accounting, or payment API provides exactly-once execution.

#### Deterministic Idempotency Key Semantics

- Derived **once** when transitioning `approved → handoff_queued` from immutable identifiers and the canonical basis digest:
  ```text
  settlement:{organization_id}:{instruction_id}:basis:{basis_digest}
  ```
- Stored uniquely in PostgreSQL (`UNIQUE (organization_id, handoff_idempotency_key)`) and mapped directly to `outbox_events.idempotency_key` ([event processing](../architecture/event-processing.md)).
- Passed verbatim in the outbound adapter's idempotency header/field where supported by the target system.
- **Never** derived from wall-clock timestamps, retry attempt numbers, worker IDs, or fresh random UUIDs on retry. Generating a new key for the same queued instruction is forbidden.

#### Uncertain-Outcome Reconciliation Protocol (No Blind Retries)

When an outbound handoff attempt encounters a **timeout, connection reset, HTTP `5xx`, process crash mid-flight, or malformed/ambiguous provider response**, the outcome is **unknown** — the external system may or may not have accepted the instruction:

1. **Record `indeterminate`:** Persist the attempt in `handoff_attempts` with outcome `indeterminate`, UTC timestamp, and sanitized diagnostic metadata (zero credentials, zero raw sensitive account data). **Do not** mark the instruction `handed_off` and **do not** treat the failure as safe to blindly re-submit.
2. **Pause blind re-POST:** Keep the instruction in `handoff_queued` and set `reconciliation_pending` so automated workers do not blindly re-send a potentially duplicate payment instruction.
3. **Reconcile explicitly** via one of three sanctioned paths:
   - **Status query / lookup:** Query the external provider using `handoff_idempotency_key` or correlation reference.
   - **Webhook / inbound event:** Process a signature-verified, idempotent provider callback ([integration architecture](../architecture/integration-architecture.md)).
   - **Operator verification:** Authorized finance operator confirms the provider state and attaches attributable evidence/reference.
4. **Apply only positively verified outcomes:**
   - External system confirms **accepted** (with `external_reference`) → transition instruction `handoff_queued → handed_off`.
   - External system confirms **not found / definitively rejected prior to execution** (within provider guarantees) → allow a bounded retry using the **exact same** `handoff_idempotency_key`.
   - External system reports **confirmed**, **failed**, or **reversed** → append to `external_confirmations` as a separate fact from `handed_off`.
5. **Escalation:** Attempts remaining `indeterminate` beyond the configured reconciliation window move to `dead_letter` / operator review queue. They **never** silently transition to `handed_off` or `cancelled`.

### Accepted Decisions vs. Open Product Questions

Per `AGENTS.md`, settled architectural direction is separated explicitly from unresolved product/policy decisions that must not be hard-coded prematurely.

#### Accepted Decisions

1. **Non-custodial boundary:** No fund custody, no payment execution, no bank credential storage.
2. **Immutable financial basis:** Anchored to a specific versioned reconciliation run, exact integer minor units, single ISO 4217 currency, and canonical `basis_digest`.
3. **Fail-closed discrepancy handling:** Unresolved blocking discrepancies halt settlement of affected amounts; partial settlement requires an explicit `partial` basis snapshot.
4. **Eight-state instruction lifecycle:** `draft`, `pending_approval`, `approved`, `handoff_queued`, `handed_off`, `rejected`, `superseded`, `cancelled` — orthogonal to external payment confirmations (`confirmed`, `failed`, `reversed`).
5. **Separation of duties:** Approver/rejector MUST differ from creator and submitter (`maker != checker`).
6. **Transactional outbox queuing:** Atomic commit of `approved → handoff_queued` with the outbox event and deterministic, immutable `handoff_idempotency_key`.
7. **Explicit reconciliation of uncertain outcomes:** Timeouts and indeterminate external responses pause blind retries and require explicit reconciliation.
8. **Append-only finalized records:** No in-place modification or deletion of finalized instructions, handoff attempts, or external confirmations.

#### Open Product Questions (Proposed / Unresolved)

1. **Dual-approval & tiered thresholds:** Exact monetary thresholds (per currency, transaction, or daily org aggregate) that require two or more independent approvers or executive sign-off.
2. **Partial-release rules:** Minimum release thresholds, milestone-linked release caps, holdback/retention percentages, and whether multiple concurrent partial instructions may share one transaction.
3. **Jurisdiction-specific cutoffs & calendars:** Payment-rail cutoff times, time zones, business-day calendars, bank holidays, and SLA timers for queuing and reconciliation escalation.
4. **Multi-currency & FX settlement:** Whether cross-currency agreements/invoices vs. payout currencies are supported and which system owns FX rate locking and gain/loss attribution.
5. **Approval expiry / staleness:** Whether an `approved` instruction that has not been queued within `N` days auto-cancels or requires re-approval.
6. **First external provider & contract:** Which ERP, accounting, or payment-rail API ships first, its exact idempotency-key retention window, lookup endpoint semantics, and webhook signature scheme.
7. **External failure / reversal workflow:** Whether an external bounce, failure, or reversal requires a compensating new instruction, dispute reopening, or manual reconciliation workflow.
8. **Final RBAC role taxonomy & counterparty visibility:** Exact permissions mapping `finance_preparer`, `finance_approver`, and `finance_admin` and what status/reference fields the payee organization can observe (depends on [ADR-0006](0006-multi-tenant-authorization.md)).
9. **Retention & legal hold:** Archival periods, legal-hold rules, and audit export requirements for finalized instructions and confirmation proofs.

## Alternatives considered

- **Direct custody / embedded payment execution:** Rejected because it introduces banking/regulatory licensing obligations, credential-custody risk, and violates the initial product scope.
- **Synchronous external HTTP call inside the approval database transaction:** Rejected because network timeouts or crashes split database state from external side effects and cannot safely be retried.
- **Blind automatic retries on timeout / HTTP `5xx`:** Rejected because external providers may have committed the instruction before the failure, risking duplicate payouts.
- **Collapsing `confirmed` and `failed` into instruction approval states:** Rejected because it conflates AccordRail's internal authorization state with external financial-system reality.
- **Mutable instruction rows updated after approval or reconciliation:** Rejected because it destroys financial auditability and breaks reconciliation traceability.

## Consequences

- **Benefits:** Strong duplicate-payment protection, clear maker-checker accountability, exact financial traceability, honest non-custodial liability boundary, and clean isolation between domain rules and external adapters.
- **Costs & risks:** Uncertain (`indeterminate`) handoffs introduce operational latency and require reconciliation tooling, alerting, and operator runbooks rather than silent retries.
- **Follow-up work:** Align [domain-model.md](../architecture/domain-model.md) §12.2 with the eight-state instruction lifecycle and separate `handoff_attempts` / `external_confirmations` model when `internal/settlement` is designed; implement PostgreSQL constraints and immutability triggers in an ordered migration when persistence is introduced.

## Validation required

Before implementing `internal/settlement`, database migrations, or any outbound ERP/payment adapter, product, finance, legal, and security owners must resolve the Open Product Questions above — specifically dual-approval thresholds, partial-release rules, jurisdiction-specific cutoffs, approval staleness, first external provider selection and idempotency guarantees, reversal handling, final RBAC roles ([ADR-0006](0006-multi-tenant-authorization.md)), and record retention/legal-hold policy.
