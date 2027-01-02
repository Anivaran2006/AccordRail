# ADR-0007: S3-compatible evidence object storage

- **Status:** Accepted direction; provider and controls proposed
- **Date:** 2026-12-26
- **Decision owners:** AccordRail maintainers

## Context

Evidence may include documents and other binary artifacts that do not belong in PostgreSQL rows. It must remain associated with organization-scoped metadata, provenance, and review history.

## Decision

Use an S3-compatible object-storage boundary for binary evidence and PostgreSQL for metadata, ownership, content hashes, and lifecycle records. Local development provides MinIO. Application access must be authorized before issuing short-lived object access; object URLs are not authorization.

## Alternatives considered

- Store all bytes in PostgreSQL: not selected for the initial architecture because binary lifecycle and database backups have different operational needs.
- Provider-specific application logic: rejected in favour of an adapter boundary.

## Consequences

The platform can scale document storage independently while preserving relational metadata. Upload validation, malware scanning, encryption, retention, legal hold, and deletion semantics still need policy.

## Validation required

Select production provider, bucket policy, encryption/key ownership, size/type limits, malware scanner provider, retention, residency, and signed access duration with security and product owners. Evidence metadata validation, the fail-closed quarantine/scanning lifecycle, the provider-neutral `Scanner` boundary, and PostgreSQL metadata/scan-job persistence (`migrations/0006_evidence_quarantine_scan.*`) are implemented; S3 object upload/download wiring is not implemented yet.
