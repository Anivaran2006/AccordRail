// Package reconciliation compares the terms of a transaction with what was
// delivered, accepted and invoiced, and reports every difference.
//
// The package is pure: it performs no I/O, reads no clock and uses no
// floating-point arithmetic, so a run can be reproduced from its recorded inputs
// and rule-set version. It never approves anything. A run only states what
// matched and what did not; approval for settlement belongs to an authorized
// actor elsewhere.
package reconciliation

import (
	"errors"
	"fmt"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

// RuleSetV1 is the first rule set. A change to the rules needs a new version so
// that earlier runs stay reproducible.
const RuleSetV1 = "v1"

// RuleSetV2 supports multi-line-item agreements, partial delivery and acceptance
// aggregation, and multi-invoice reconciliation with deterministic ordering.
const RuleSetV2 = "v2"

// Money is an exact amount in the minor units of its currency, such as cents for
// USD. The package never converts between currencies or minor-unit scales.
type Money struct {
	MinorUnits int64  `json:"minor_units"`
	Currency   string `json:"currency"` // three upper-case letters (ISO 4217)
}

// ReconciliationInput holds everything one run depends on. Quantities are whole
// numbers of Unit. All fields are values, so a copy is an independent snapshot.
type ReconciliationInput inputFields[money.Money]

// Keep the field order identical for domain values and recorded v1 inputs.
type inputFields[M any] struct {
	TransactionID      string    `json:"transaction_id"`
	AgreementVersionID string    `json:"agreement_version_id"`
	InvoiceID          string    `json:"invoice_id,omitempty"` // optional
	RuleSetVersion     string    `json:"rule_set_version"`
	EvaluatedAt        time.Time `json:"evaluated_at"` // must be UTC

	Unit               string `json:"unit"`
	ContractedQuantity int64  `json:"contracted_quantity"`
	ContractUnitPrice  M      `json:"contract_unit_price"`
	DeliveredQuantity  int64  `json:"delivered_quantity"`
	AcceptedQuantity   int64  `json:"accepted_quantity"`

	InvoicedQuantity  int64 `json:"invoiced_quantity"`
	InvoicedUnitPrice M     `json:"invoiced_unit_price"`
	InvoicedSubtotal  M     `json:"invoiced_subtotal"`
	InvoicedTax       M     `json:"invoiced_tax"`
	InvoicedTotal     M     `json:"invoiced_total"`
}

// Status is the outcome of a run. No status means "approved".
type Status string

const (
	// StatusMatched means no rule found a difference.
	StatusMatched Status = "matched"
	// StatusPartiallyReconciled means less was delivered or accepted than
	// contracted, while the invoice agrees with what was accepted.
	StatusPartiallyReconciled Status = "partially_reconciled"
	// StatusDiscrepancyDetected means at least one other difference exists.
	StatusDiscrepancyDetected Status = "discrepancy_detected"
)

// Category names the rule that found a difference.
type Category string

const (
	CategoryCurrencyMismatch               Category = "currency_mismatch"
	CategoryUnmatchedLine                  Category = "unmatched_line"
	CategoryUnitMismatch                   Category = "unit_mismatch"
	CategoryDeliveryShortfall              Category = "delivery_shortfall"
	CategoryDeliveryExcess                 Category = "delivery_excess"
	CategoryAcceptanceShortfall            Category = "acceptance_shortfall"
	CategoryAcceptanceExceedsDelivered     Category = "acceptance_exceeds_delivered"
	CategoryInvoiceQuantityExceedsAccepted Category = "invoice_quantity_exceeds_accepted"
	CategoryInvoiceQuantityBelowAccepted   Category = "invoice_quantity_below_accepted"
	CategoryUnitPriceMismatch              Category = "unit_price_mismatch"
	CategoryInvoiceSubtotalMismatch        Category = "invoice_subtotal_mismatch"
	CategoryInvoiceAmountMismatch          Category = "invoice_amount_mismatch"
	CategoryInvoiceTotalMismatch           Category = "invoice_total_mismatch"
)

// Discrepancy is one explicit difference. Values are decimal integers written as
// strings (so that JSON clients do not round large amounts), or currency codes
// for a currency mismatch. Difference is Actual minus Expected and is empty for
// a currency mismatch.
type Discrepancy struct {
	Category       Category `json:"category"`
	LineID         string   `json:"line_id,omitempty"`
	DocumentID     string   `json:"document_id,omitempty"`
	Expected       string   `json:"expected"`
	Actual         string   `json:"actual"`
	Difference     string   `json:"difference,omitempty"`
	UnitOrCurrency string   `json:"unit_or_currency"`
	Explanation    string   `json:"explanation"`
}

// ReconciliationRun is the result of evaluating one input. A rerun produces a
// new value; nothing here rewrites an earlier run.
type ReconciliationRun struct {
	Input         ReconciliationInput `json:"input"`
	Status        Status              `json:"status"`
	Discrepancies []Discrepancy       `json:"discrepancies"` // in rule order, never nil
}

// LineTerm defines one contracted line item in a multi-line agreement.
type LineTerm struct {
	LineID             string `json:"line_id"`
	Unit               string `json:"unit"`
	ContractedQuantity int64  `json:"contracted_quantity"`
	ContractUnitPrice  Money  `json:"contract_unit_price"`
}

// DeliveryRecord represents one delivery receipt / GRN for a single line item.
type DeliveryRecord struct {
	DocumentID string `json:"document_id"`
	LineID     string `json:"line_id"`
	Unit       string `json:"unit"`
	Quantity   int64  `json:"quantity"`
}

// AcceptanceRecord represents one acceptance record for a single line item.
type AcceptanceRecord struct {
	DocumentID string `json:"document_id"`
	LineID     string `json:"line_id"`
	Unit       string `json:"unit"`
	Quantity   int64  `json:"quantity"`
}

// InvoiceLine represents one billed line item within an InvoiceDocument.
type InvoiceLine struct {
	LineID    string `json:"line_id"`
	Unit      string `json:"unit"`
	Quantity  int64  `json:"quantity"`
	UnitPrice Money  `json:"unit_price"`
}

// InvoiceDocument represents an invoice that may span multiple line items.
type InvoiceDocument struct {
	DocumentID string        `json:"document_id"`
	Lines      []InvoiceLine `json:"lines"`
	Subtotal   Money         `json:"subtotal"`
	Tax        Money         `json:"tax"`
	Total      Money         `json:"total"`
}

// MultiLineInput holds everything one multi-line reconciliation run (v2) depends on.
type MultiLineInput struct {
	TransactionID      string             `json:"transaction_id"`
	AgreementVersionID string             `json:"agreement_version_id"`
	RuleSetVersion     string             `json:"rule_set_version"`
	EvaluatedAt        time.Time          `json:"evaluated_at"` // must be UTC
	Lines              []LineTerm         `json:"lines"`
	Deliveries         []DeliveryRecord   `json:"deliveries,omitempty"`
	Acceptances        []AcceptanceRecord `json:"acceptances,omitempty"`
	Invoices           []InvoiceDocument  `json:"invoices,omitempty"`
}

// MultiLineRun is the result of evaluating a MultiLineInput.
type MultiLineRun struct {
	Input         MultiLineInput `json:"input"`
	Status        Status         `json:"status"`
	Discrepancies []Discrepancy  `json:"discrepancies"` // in canonical order, never nil
}

// Errors returned by Reconcile and ReconcileMultiLine. Match them with errors.Is.
var (
	ErrInvalidInput          = errors.New("reconciliation: invalid input")
	ErrNegativeValue         = errors.New("reconciliation: negative quantity or amount")
	ErrInvalidCurrency       = money.ErrInvalidCurrency
	ErrCurrencyMismatch      = money.ErrCurrencyMismatch
	ErrOverflow              = money.ErrOverflow
	ErrUnknownRuleSet        = errors.New("reconciliation: unknown rule set version")
	ErrDuplicateDocument     = errors.New("reconciliation: duplicate document ID")
	ErrDuplicateLine         = errors.New("reconciliation: duplicate line ID")
	ErrInvalidRuleSetVersion = errors.New("reconciliation: invalid rule set version")
	ErrDuplicateRuleSet      = errors.New("reconciliation: rule set version registered twice")
)

// UnknownRuleSetError reports the version that is not registered. It matches
// ErrUnknownRuleSet with errors.Is.
type UnknownRuleSetError struct {
	Version string
}

func (e *UnknownRuleSetError) Error() string {
	return fmt.Sprintf("%v: %q", ErrUnknownRuleSet, e.Version)
}

func (e *UnknownRuleSetError) Unwrap() error { return ErrUnknownRuleSet }
