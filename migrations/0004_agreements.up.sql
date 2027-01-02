-- Agreements aggregate and strictly append-only commercial version history.
-- Stores exact minor units as decimal strings inside line_items JSONB (never floats)
-- and reserves nullable content_digest for PR #94 (#50 canonical version hashing).
CREATE TABLE agreements (
    id text PRIMARY KEY CHECK (btrim(id) <> ''),
    buyer_org_id text NOT NULL CHECK (btrim(buyer_org_id) <> ''),
    supplier_org_id text NOT NULL CHECK (btrim(supplier_org_id) <> ''),
    status text NOT NULL CHECK (status IN ('draft', 'proposed', 'active', 'expired', 'terminated')),
    current_version_number bigint NOT NULL CHECK (current_version_number >= 1),
    revision integer NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT chk_agreements_distinct_parties CHECK (buyer_org_id <> supplier_org_id)
);

CREATE INDEX idx_agreements_buyer_org_created
    ON agreements (buyer_org_id, created_at DESC);

CREATE INDEX idx_agreements_supplier_org_created
    ON agreements (supplier_org_id, created_at DESC);

CREATE TABLE agreement_versions (
    agreement_id text NOT NULL REFERENCES agreements (id) ON DELETE RESTRICT,
    version_number bigint NOT NULL CHECK (version_number >= 1),
    effective_at timestamptz NOT NULL,
    expires_at timestamptz,
    currency_code char(3) NOT NULL CHECK (currency_code ~ '^[A-Z]{3}$'),
    acceptance_criteria text NOT NULL CHECK (btrim(acceptance_criteria) <> ''),
    payment_term_days bigint NOT NULL CHECK (payment_term_days >= 0),
    line_items jsonb NOT NULL CHECK (jsonb_typeof(line_items) = 'array' AND jsonb_array_length(line_items) > 0),
    content_digest text CHECK (content_digest IS NULL OR btrim(content_digest) <> ''),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (agreement_id, version_number),
    CONSTRAINT chk_agreement_versions_period CHECK (expires_at IS NULL OR expires_at >= effective_at)
);

CREATE OR REPLACE FUNCTION prevent_agreement_version_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'agreement_versions rows are immutable and cannot be updated or deleted';
END;
$$;

CREATE TRIGGER trg_agreement_versions_immutable
    BEFORE UPDATE OR DELETE ON agreement_versions
    FOR EACH ROW
    EXECUTE FUNCTION prevent_agreement_version_mutation();
