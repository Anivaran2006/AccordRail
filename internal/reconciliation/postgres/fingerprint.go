package postgres

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
	"github.com/Raizeo/AccordRail/internal/reconciliation"
)

// DefaultOperation is the operation scope used when Submission.Operation is empty.
const DefaultOperation = "reconciliation.run.submit"

var (
	// ErrInvalidSubmission indicates a reconciliation submission failed validation
	// before evaluation or persistence.
	ErrInvalidSubmission = errors.New("reconciliation submission: invalid input")

	// ErrIdempotencyConflict indicates an existing run shares the same
	// (organization_id, operation, idempotency_key) with a different normalized
	// input fingerprint or rule-set version.
	ErrIdempotencyConflict = errors.New("reconciliation submission: idempotency key conflict")

	// ErrNotFound indicates no reconciliation run exists for the requested ID
	// within the caller's organization scope.
	ErrNotFound = errors.New("reconciliation submission: run not found")
)

// Submission represents an idempotent request to evaluate and persist a
// reconciliation run. It reuses reconciliation.ReconciliationInput directly.
type Submission struct {
	OrganizationID *string
	Operation      string
	IdempotencyKey string
	InitiatedBy    string
	Input          reconciliation.ReconciliationInput
}

// NormalizeSubmission trims identifiers and normalizes EvaluatedAt to a
// monotonic-free, zone-name-free UTC instant while leaving exact quantities and
// monetary minor units untouched. Domain validation is delegated to
// reconciliation.Reconcile.
func NormalizeSubmission(sub Submission) (Submission, error) {
	if sub.OrganizationID != nil {
		org := strings.TrimSpace(*sub.OrganizationID)
		if !isUUID(org) {
			return Submission{}, fmt.Errorf("%w: organization_id must be a valid UUID", ErrInvalidSubmission)
		}
		org = strings.ToLower(org)
		sub.OrganizationID = &org
	}

	sub.Operation = strings.TrimSpace(sub.Operation)
	if sub.Operation == "" {
		sub.Operation = DefaultOperation
	}

	sub.IdempotencyKey = strings.TrimSpace(sub.IdempotencyKey)
	if sub.IdempotencyKey == "" {
		return Submission{}, fmt.Errorf("%w: idempotency_key is required", ErrInvalidSubmission)
	}

	sub.InitiatedBy = strings.TrimSpace(sub.InitiatedBy)
	if sub.InitiatedBy == "" {
		return Submission{}, fmt.Errorf("%w: initiated_by is required", ErrInvalidSubmission)
	}

	in := sub.Input
	in.TransactionID = strings.TrimSpace(in.TransactionID)
	in.AgreementVersionID = strings.TrimSpace(in.AgreementVersionID)
	in.InvoiceID = strings.TrimSpace(in.InvoiceID)
	in.RuleSetVersion = strings.TrimSpace(in.RuleSetVersion)
	in.Unit = strings.TrimSpace(in.Unit)
	if !in.EvaluatedAt.IsZero() {
		if _, offset := in.EvaluatedAt.Zone(); offset == 0 {
			in.EvaluatedAt = in.EvaluatedAt.UTC().Round(0)
		}
	}
	sub.Input = in
	return sub, nil
}

// canonicalFingerprintPayload fixes JSON field ordering and types so SHA-256
// digests remain stable across equivalent representations.
// InitiatedBy is intentionally excluded so authorized retries within the same
// organization and operation remain idempotent, while the original initiator is
// preserved immutably on the persisted run row.
type canonicalFingerprintPayload struct {
	OrganizationID     *string              `json:"organization_id"`
	Operation          string               `json:"operation"`
	RuleSetVersion     string               `json:"rule_set_version"`
	TransactionID      string               `json:"transaction_id"`
	AgreementVersionID string               `json:"agreement_version_id"`
	InvoiceID          string               `json:"invoice_id"`
	EvaluatedAt        string               `json:"evaluated_at"`
	Unit               string               `json:"unit"`
	ContractedQuantity int64                `json:"contracted_quantity"`
	ContractUnitPrice  reconciliation.Money `json:"contract_unit_price"`
	DeliveredQuantity  int64                `json:"delivered_quantity"`
	AcceptedQuantity   int64                `json:"accepted_quantity"`
	InvoicedQuantity   int64                `json:"invoiced_quantity"`
	InvoicedUnitPrice  reconciliation.Money `json:"invoiced_unit_price"`
	InvoicedSubtotal   reconciliation.Money `json:"invoiced_subtotal"`
	InvoicedTax        reconciliation.Money `json:"invoiced_tax"`
	InvoicedTotal      reconciliation.Money `json:"invoiced_total"`
}

// Preserve the original integer minor_units representation in stored
// fingerprints even though the shared money type marshals decimal strings.
func fingerprintAmount(m money.Money) reconciliation.Money {
	return reconciliation.Money{MinorUnits: m.Amount(), Currency: m.Currency().Code()}
}

// FingerprintSubmission computes a deterministic lowercase-hex SHA-256 digest
// over the normalized organization scope, operation, rule-set version, and
// reconciliation input snapshot.
func FingerprintSubmission(sub Submission) (string, error) {
	norm, err := NormalizeSubmission(sub)
	if err != nil {
		return "", err
	}
	in := norm.Input
	if in.RuleSetVersion == "" {
		return "", fmt.Errorf("%w: rule_set_version is required", ErrInvalidSubmission)
	}
	if in.EvaluatedAt.IsZero() {
		return "", fmt.Errorf("%w: evaluated_at is required", ErrInvalidSubmission)
	}
	if _, offset := in.EvaluatedAt.Zone(); offset != 0 {
		return "", fmt.Errorf("%w: evaluated_at must be UTC", ErrInvalidSubmission)
	}

	payload := canonicalFingerprintPayload{
		OrganizationID:     norm.OrganizationID,
		Operation:          norm.Operation,
		RuleSetVersion:     in.RuleSetVersion,
		TransactionID:      in.TransactionID,
		AgreementVersionID: in.AgreementVersionID,
		InvoiceID:          in.InvoiceID,
		EvaluatedAt:        in.EvaluatedAt.UTC().Round(0).Format(time.RFC3339Nano),
		Unit:               in.Unit,
		ContractedQuantity: in.ContractedQuantity,
		ContractUnitPrice:  fingerprintAmount(in.ContractUnitPrice),
		DeliveredQuantity:  in.DeliveredQuantity,
		AcceptedQuantity:   in.AcceptedQuantity,
		InvoicedQuantity:   in.InvoicedQuantity,
		InvoicedUnitPrice:  fingerprintAmount(in.InvoicedUnitPrice),
		InvoicedSubtotal:   fingerprintAmount(in.InvoicedSubtotal),
		InvoicedTax:        fingerprintAmount(in.InvoicedTax),
		InvoicedTotal:      fingerprintAmount(in.InvoicedTotal),
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal canonical reconciliation payload: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}
