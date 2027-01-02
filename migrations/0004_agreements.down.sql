DROP TRIGGER IF EXISTS trg_agreement_versions_immutable ON agreement_versions;
DROP FUNCTION IF EXISTS prevent_agreement_version_mutation();
DROP TABLE IF EXISTS agreement_versions;
DROP INDEX IF EXISTS idx_agreements_supplier_org_created;
DROP INDEX IF EXISTS idx_agreements_buyer_org_created;
DROP TABLE IF EXISTS agreements;
