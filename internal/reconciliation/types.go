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

// ReconciliationInput holds everything one run depends on. Quantities are whole
// numbers of Unit. All fields are values, so a copy is an independent snapshot.
type ReconciliationInput struct {
	TransactionID      string    `json:"transaction_id"`
	AgreementVersionID string    `json:"agreement_version_id"`
	InvoiceID          string    `json:"invoice_id,omitempty"` // optional
	RuleSetVersion     string    `json:"rule_set_version"`
	EvaluatedAt        time.Time `json:"evaluated_at"` // must be UTC

	Unit               string      `json:"unit"`
	ContractedQuantity int64       `json:"contracted_quantity"`
	ContractUnitPrice  money.Money `json:"contract_unit_price"`
	DeliveredQuantity  int64       `json:"delivered_quantity"`
	AcceptedQuantity   int64       `json:"accepted_quantity"`

	InvoicedQuantity  int64       `json:"invoiced_quantity"`
	InvoicedUnitPrice money.Money `json:"invoiced_unit_price"`
	InvoicedSubtotal  money.Money `json:"invoiced_subtotal"`
	InvoicedTax       money.Money `json:"invoiced_tax"`
	InvoicedTotal     money.Money `json:"invoiced_total"`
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

// Errors returned by Reconcile. Match them with errors.Is.
var (
	ErrInvalidInput     = errors.New("reconciliation: invalid input")
	ErrNegativeValue    = errors.New("reconciliation: negative quantity or amount")
	ErrInvalidCurrency  = money.ErrInvalidCurrency
	ErrCurrencyMismatch = money.ErrCurrencyMismatch
	ErrOverflow         = money.ErrOverflow
	ErrUnknownRuleSet   = errors.New("reconciliation: unknown rule set version")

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
