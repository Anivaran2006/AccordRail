# Glossary

This page explains the main terms used in AccordRail's docs, issues and pull requests, in a few short lines each. The definitions come from [`domain-model.md`](../architecture/domain-model.md). The last term, Transactional Outbox, comes from [ADR-0005](../decisions/0005-transactional-outbox.md). For the full details, read those two files.

Most of these terms describe the planned design. The code today only covers the platform foundation. To see what exists now, read the [codebase walkthrough](codebase-walkthrough.md).

## Organizations and access

- **Organization**: A business that uses AccordRail. Each organization's data is kept separate. Another organization can't see it just because both are on the platform.
- **User**: One person's identity on the platform. A user is separate from the organizations they belong to.
- **Membership**: Links a user to an organization and gives them a role. One user can belong to several organizations, and their permissions depend on the organization they are currently working in.
- **CounterpartyRelationship**: A business relationship between two organizations. It doesn't give either side access to all of the other's data. Access to a specific agreement or transaction has to be set up separately.

## Agreements and transactions

- **Agreement**: The commercial agreement between the organizations. It lasts a long time, and each version holds the terms that applied at a certain point.
- **AgreementVersion**: One fixed revision of an agreement's terms. Once a transaction has used a version, its meaning must not change. Any change creates a new version or a clear amendment.
- **CommercialTransaction**: One run of business under an agreement. It is the central record that ties together obligations, events, evidence, invoices, reconciliation and settlement.

## Execution and evidence

- **Obligation**: Something one side is expected to do under an agreement, for example a supplier delivering a set number of goods by a due date.
- **Milestone**: A checkpoint inside an obligation, like "shipment dispatched" or "inspection completed". It shows how far the work has got.
- **OperationalEvent**: Something that happened and affects a transaction, like goods being received or an invoice being submitted. Receiving an event doesn't automatically make it verified evidence.
- **EvidenceArtifact**: A document or record that backs up a claim, like a delivery receipt or an inspection report. If a document is replaced, the earlier record must not be silently lost.
- **Invoice**: A request for payment from one organization to another. A transaction can have more than one invoice. An approved invoice doesn't necessarily mean it has been paid.

## Reconciliation, disputes and settlement

- **ReconciliationRun**: One check that compares a set of transaction records against a set of rules. You should be able to repeat it from the saved inputs and the rule-set version.
- **Discrepancy**: A mismatch found during reconciliation, for example an invoice for more items than were accepted. It has to be saved as a proper record, not just shown as a warning.
- **Dispute**: A formal process for settling a discrepancy or a contested result. When it is resolved, the original discrepancy stays on record and the decision is saved separately.
- **SettlementInstruction**: An approved instruction to pass a payment outcome to an outside finance or accounting system. Repeating it must never create a duplicate payment instruction (this is called being idempotent). An approved instruction is not the same as a confirmed payment.

## Audit and messaging

- **AuditEvent**: A record of an important action, like an agreement being approved or a dispute being resolved. The application should only add audit records and never change old ones.
- **Transactional Outbox** (proposed): A way of saving business data and an outgoing event in the same PostgreSQL transaction, so the event isn't lost if something fails right after. Saved events would then be processed at least once, with limited retries and visible failures. This is still only a proposal. The repository doesn't have an outbox schema or a worker that processes one yet.