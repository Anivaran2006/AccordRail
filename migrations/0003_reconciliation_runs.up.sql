-- Immutable, idempotent reconciliation run submissions and their explicit discrepancies.
-- Intentionally references no organization, transaction, agreement, or invoice tables
-- because those tables do not exist in migrations/ yet.
CREATE TABLE reconciliation_runs (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    organization_id uuid,
    operation text NOT NULL DEFAULT 'reconciliation.run.submit' CHECK (btrim(operation) <> ''),
    idempotency_key text NOT NULL CHECK (btrim(idempotency_key) <> ''),
    request_fingerprint text NOT NULL CHECK (request_fingerprint ~ '^[0-9a-f]{64}$'),
    initiated_by text NOT NULL CHECK (btrim(initiated_by) <> ''),
    transaction_id text NOT NULL CHECK (btrim(transaction_id) <> ''),
    agreement_version_id text NOT NULL CHECK (btrim(agreement_version_id) <> ''),
    invoice_id text,
    rule_set_version text NOT NULL CHECK (btrim(rule_set_version) <> ''),
    evaluated_at timestamptz NOT NULL,
    unit text NOT NULL CHECK (btrim(unit) <> ''),
    status text NOT NULL CHECK (status IN ('matched', 'partially_reconciled', 'discrepancy_detected')),
    input_snapshot jsonb NOT NULL CHECK (jsonb_typeof(input_snapshot) = 'object'),
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT uq_reconciliation_runs_idempotency
        UNIQUE NULLS NOT DISTINCT (organization_id, operation, idempotency_key),
    CONSTRAINT chk_reconciliation_invoice_id
        CHECK (invoice_id IS NULL OR btrim(invoice_id) <> '')
);

CREATE INDEX idx_reconciliation_runs_transaction_created
    ON reconciliation_runs (transaction_id, created_at DESC);

CREATE TABLE reconciliation_discrepancies (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id uuid NOT NULL REFERENCES reconciliation_runs (id) ON DELETE CASCADE,
    ordinal integer NOT NULL CHECK (ordinal >= 0),
    category text NOT NULL CHECK (category IN (
        'currency_mismatch',
        'delivery_shortfall',
        'delivery_excess',
        'acceptance_shortfall',
        'acceptance_exceeds_delivered',
        'invoice_quantity_exceeds_accepted',
        'invoice_quantity_below_accepted',
        'unit_price_mismatch',
        'invoice_subtotal_mismatch',
        'invoice_amount_mismatch',
        'invoice_total_mismatch'
    )),
    expected text NOT NULL CHECK (btrim(expected) <> ''),
    actual text NOT NULL CHECK (btrim(actual) <> ''),
    difference text,
    unit_or_currency text NOT NULL CHECK (btrim(unit_or_currency) <> ''),
    explanation text NOT NULL CHECK (btrim(explanation) <> ''),
    CONSTRAINT uq_reconciliation_discrepancies_run_ordinal
        UNIQUE (run_id, ordinal)
);
