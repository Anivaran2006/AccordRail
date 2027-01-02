-- Quarantine and asynchronous malware-scanning lifecycle for evidence metadata.
-- Binary bytes live in S3-compatible object storage (ADR-0007); no credentials
-- or file contents are stored in PostgreSQL.
-- Intentionally omits FKs to organizations/transactions because those tables
-- do not exist in migrations/ yet (matching 0004_agreements.up.sql).
CREATE TABLE evidence_artifacts (
    id text PRIMARY KEY CHECK (btrim(id) <> ''),
    organization_id text NOT NULL CHECK (btrim(organization_id) <> ''),
    transaction_id text CHECK (transaction_id IS NULL OR btrim(transaction_id) <> ''),
    bucket text NOT NULL CHECK (btrim(bucket) <> ''),
    object_key text NOT NULL CHECK (btrim(object_key) <> ''),
    object_version_id text CHECK (object_version_id IS NULL OR btrim(object_version_id) <> ''),
    filename text NOT NULL CHECK (btrim(filename) <> ''),
    content_type text NOT NULL CHECK (btrim(content_type) <> ''),
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    sha256 char(64) NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
    lifecycle_state text NOT NULL DEFAULT 'quarantined'
        CHECK (lifecycle_state IN ('quarantined', 'available', 'rejected')),
    last_scan_outcome text
        CHECK (last_scan_outcome IS NULL OR last_scan_outcome IN (
            'clean', 'infected', 'unsupported', 'timeout', 'error', 'indeterminate'
        )),
    revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_by text NOT NULL CHECK (btrim(created_by) <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    available_at timestamptz,
    rejected_at timestamptz,
    CONSTRAINT chk_evidence_available_requires_clean
        CHECK (lifecycle_state <> 'available' OR last_scan_outcome = 'clean'),
    CONSTRAINT chk_evidence_available_at
        CHECK ((lifecycle_state = 'available') = (available_at IS NOT NULL)),
    CONSTRAINT chk_evidence_rejected_at
        CHECK ((lifecycle_state = 'rejected') = (rejected_at IS NOT NULL)),
    CONSTRAINT uq_evidence_object_ref
        UNIQUE NULLS NOT DISTINCT (bucket, object_key, object_version_id)
);

CREATE INDEX idx_evidence_artifacts_org_created
    ON evidence_artifacts (organization_id, created_at DESC);

CREATE INDEX idx_evidence_artifacts_state_created
    ON evidence_artifacts (lifecycle_state, created_at DESC);

CREATE TABLE evidence_scan_jobs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    evidence_id text NOT NULL REFERENCES evidence_artifacts (id) ON DELETE RESTRICT,
    organization_id text NOT NULL CHECK (btrim(organization_id) <> ''),
    status text NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'processing', 'completed', 'failed', 'dead_letter')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 3 CHECK (max_attempts > 0),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    locked_at timestamptz,
    locked_by text,
    last_outcome text
        CHECK (last_outcome IS NULL OR last_outcome IN (
            'clean', 'infected', 'unsupported', 'timeout', 'error', 'indeterminate'
        )),
    last_error text,
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz,
    CONSTRAINT chk_evidence_scan_jobs_lease_state CHECK (
        (status = 'processing' AND locked_at IS NOT NULL AND locked_by IS NOT NULL AND btrim(locked_by) <> '')
        OR (status <> 'processing' AND locked_at IS NULL AND locked_by IS NULL)
    ),
    CONSTRAINT chk_evidence_scan_jobs_completed_at CHECK (
        (status = 'completed') = (completed_at IS NOT NULL)
    )
);

CREATE INDEX idx_evidence_scan_jobs_claimable
    ON evidence_scan_jobs (next_attempt_at, created_at)
    WHERE status IN ('pending', 'failed');

CREATE INDEX idx_evidence_scan_jobs_stale_lease
    ON evidence_scan_jobs (locked_at)
    WHERE status = 'processing';

CREATE INDEX idx_evidence_scan_jobs_evidence
    ON evidence_scan_jobs (evidence_id, created_at DESC);

-- Append-only, attributable scan evaluation history (zero file bytes, zero credentials).
CREATE TABLE evidence_scan_results (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    evidence_id text NOT NULL REFERENCES evidence_artifacts (id) ON DELETE RESTRICT,
    scan_job_id uuid REFERENCES evidence_scan_jobs (id) ON DELETE RESTRICT,
    idempotency_key text NOT NULL CHECK (btrim(idempotency_key) <> ''),
    scanner_name text NOT NULL CHECK (btrim(scanner_name) <> ''),
    scanner_version text NOT NULL CHECK (btrim(scanner_version) <> ''),
    outcome text NOT NULL CHECK (outcome IN (
        'clean', 'infected', 'unsupported', 'timeout', 'error', 'indeterminate'
    )),
    attempt integer NOT NULL CHECK (attempt >= 1),
    scanned_at timestamptz NOT NULL,
    diagnostic_code text NOT NULL CHECK (btrim(diagnostic_code) <> ''),
    diagnostic_message text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT uq_evidence_scan_results_idempotency
        UNIQUE (evidence_id, idempotency_key)
);

CREATE INDEX idx_evidence_scan_results_evidence_created
    ON evidence_scan_results (evidence_id, created_at DESC);

CREATE OR REPLACE FUNCTION prevent_evidence_scan_result_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'evidence_scan_results rows are immutable and cannot be updated or deleted';
END;
$$;

CREATE TRIGGER trg_evidence_scan_results_immutable
    BEFORE UPDATE OR DELETE ON evidence_scan_results
    FOR EACH ROW
    EXECUTE FUNCTION prevent_evidence_scan_result_mutation();
