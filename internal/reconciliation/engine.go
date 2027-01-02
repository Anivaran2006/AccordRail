package reconciliation

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

// ruleSetV1 is the released behaviour of RuleSetV1. Do not change its results:
// a change to the rules is a new RuleSet.
type ruleSetV1 struct{}

func (ruleSetV1) Version() string { return RuleSetV1 }

// Reconcile applies the v1 rules.
//
// Input that cannot be evaluated returns an error and no run. A contract and an
// invoice in different currencies is a finding, not an error: the run records a
// currency_mismatch and skips the rules that would compare amounts across the
// two currencies. An invoice whose own amounts use different currencies is
// rejected with ErrCurrencyMismatch.
func (ruleSetV1) Reconcile(in ReconciliationInput) (ReconciliationRun, error) {
	if err := validate(in); err != nil {
		return ReconciliationRun{}, err
	}
	// Drop any monotonic reading and zone name so equal instants encode equally.
	in.EvaluatedAt = in.EvaluatedAt.UTC().Round(0)

	sameCurrency := in.ContractUnitPrice.Currency() == in.InvoicedSubtotal.Currency()

	// Both products are computed before any finding so that an input is either
	// evaluated in full or rejected.
	invoicedLines, err := in.InvoicedUnitPrice.MulInt64(in.InvoicedQuantity)
	if err != nil {
		return ReconciliationRun{}, fmt.Errorf("invoiced quantity times unit price: %w", err)
	}
	invoicedSum, err := in.InvoicedSubtotal.Add(in.InvoicedTax)
	if err != nil {
		return ReconciliationRun{}, fmt.Errorf("invoiced subtotal plus tax: %w", err)
	}
	var acceptedValue money.Money
	if sameCurrency {
		acceptedValue, err = in.ContractUnitPrice.MulInt64(in.AcceptedQuantity)
		if err != nil {
			return ReconciliationRun{}, fmt.Errorf("accepted quantity times contract price: %w", err)
		}
	}

	found := []Discrepancy{}
	compare := func(category Category, expected, actual int64, unit, explanation string) {
		found = append(found, Discrepancy{
			Category:       category,
			Expected:       strconv.FormatInt(expected, 10),
			Actual:         strconv.FormatInt(actual, 10),
			Difference:     strconv.FormatInt(actual-expected, 10), // both are non-negative
			UnitOrCurrency: unit,
			Explanation:    explanation,
		})
	}

	currency := in.InvoicedSubtotal.Currency().Code()
	contractCurrency := in.ContractUnitPrice.Currency().Code()
	if !sameCurrency {
		found = append(found, Discrepancy{
			Category:       CategoryCurrencyMismatch,
			Expected:       contractCurrency,
			Actual:         currency,
			UnitOrCurrency: "currency",
			Explanation: fmt.Sprintf("The agreement is priced in %s but the invoice is in %s; prices and amounts were not compared.",
				contractCurrency, currency),
		})
	}

	switch contracted, delivered := in.ContractedQuantity, in.DeliveredQuantity; {
	case delivered < contracted:
		compare(CategoryDeliveryShortfall, contracted, delivered, in.Unit,
			fmt.Sprintf("Delivered %d of %d contracted %s; %d are outstanding.", delivered, contracted, in.Unit, contracted-delivered))
	case delivered > contracted:
		compare(CategoryDeliveryExcess, contracted, delivered, in.Unit,
			fmt.Sprintf("Delivered %d %s, %d more than the %d contracted.", delivered, in.Unit, delivered-contracted, contracted))
	}

	switch delivered, accepted := in.DeliveredQuantity, in.AcceptedQuantity; {
	case accepted < delivered:
		compare(CategoryAcceptanceShortfall, delivered, accepted, in.Unit,
			fmt.Sprintf("Accepted %d of %d delivered %s; %d were not accepted.", accepted, delivered, in.Unit, delivered-accepted))
	case accepted > delivered:
		compare(CategoryAcceptanceExceedsDelivered, delivered, accepted, in.Unit,
			fmt.Sprintf("Accepted %d %s although only %d were delivered; check the records.", accepted, in.Unit, delivered))
	}

	switch accepted, invoiced := in.AcceptedQuantity, in.InvoicedQuantity; {
	case invoiced > accepted:
		compare(CategoryInvoiceQuantityExceedsAccepted, accepted, invoiced, in.Unit,
			fmt.Sprintf("Invoiced %d %s but only %d were accepted.", invoiced, in.Unit, accepted))
	case invoiced < accepted:
		compare(CategoryInvoiceQuantityBelowAccepted, accepted, invoiced, in.Unit,
			fmt.Sprintf("Invoiced %d %s although %d were accepted.", invoiced, in.Unit, accepted))
	}

	if sameCurrency && in.InvoicedUnitPrice.Amount() != in.ContractUnitPrice.Amount() {
		compare(CategoryUnitPriceMismatch, in.ContractUnitPrice.Amount(), in.InvoicedUnitPrice.Amount(), currency,
			fmt.Sprintf("The invoiced unit price is %d %s minor units; the agreement says %d.",
				in.InvoicedUnitPrice.Amount(), currency, in.ContractUnitPrice.Amount()))
	}

	if in.InvoicedSubtotal.Amount() != invoicedLines.Amount() {
		compare(CategoryInvoiceSubtotalMismatch, invoicedLines.Amount(), in.InvoicedSubtotal.Amount(), currency,
			fmt.Sprintf("The invoice subtotal is %d %s minor units, but its quantity times its unit price is %d.",
				in.InvoicedSubtotal.Amount(), currency, invoicedLines.Amount()))
	}

	if sameCurrency && in.InvoicedSubtotal.Amount() != acceptedValue.Amount() {
		compare(CategoryInvoiceAmountMismatch, acceptedValue.Amount(), in.InvoicedSubtotal.Amount(), currency,
			fmt.Sprintf("The accepted quantity at the agreed price is %d %s minor units; the invoice subtotal is %d.",
				acceptedValue.Amount(), currency, in.InvoicedSubtotal.Amount()))
	}

	if in.InvoicedTotal.Amount() != invoicedSum.Amount() {
		compare(CategoryInvoiceTotalMismatch, invoicedSum.Amount(), in.InvoicedTotal.Amount(), currency,
			fmt.Sprintf("The invoice total is %d %s minor units, but its subtotal plus tax is %d.",
				in.InvoicedTotal.Amount(), currency, invoicedSum.Amount()))
	}

	return ReconciliationRun{Input: in, Status: statusFor(found), Discrepancies: found}, nil
}

// statusFor treats only fulfilment shortfalls as partial. Anything else, including
// a category added later, counts as a discrepancy.
func statusFor(found []Discrepancy) Status {
	if len(found) == 0 {
		return StatusMatched
	}
	for _, d := range found {
		if d.Category != CategoryDeliveryShortfall && d.Category != CategoryAcceptanceShortfall {
			return StatusDiscrepancyDetected
		}
	}
	return StatusPartiallyReconciled
}

func validate(in ReconciliationInput) error {
	for _, field := range []struct{ name, value string }{
		{"transaction ID", in.TransactionID},
		{"agreement version ID", in.AgreementVersionID},
		{"unit", in.Unit},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidInput, field.name)
		}
	}
	if in.EvaluatedAt.IsZero() {
		return fmt.Errorf("%w: evaluation timestamp is required", ErrInvalidInput)
	}
	if _, offset := in.EvaluatedAt.Zone(); offset != 0 {
		return fmt.Errorf("%w: evaluation timestamp must be UTC", ErrInvalidInput)
	}

	for _, field := range []struct {
		name  string
		value int64
	}{
		{"contracted quantity", in.ContractedQuantity},
		{"delivered quantity", in.DeliveredQuantity},
		{"accepted quantity", in.AcceptedQuantity},
		{"invoiced quantity", in.InvoicedQuantity},
	} {
		if field.value < 0 {
			return fmt.Errorf("%w: %s", ErrNegativeValue, field.name)
		}
	}

	for _, field := range []struct {
		name   string
		amount money.Money
	}{
		{"contract unit price", in.ContractUnitPrice},
		{"invoiced unit price", in.InvoicedUnitPrice},
		{"invoiced subtotal", in.InvoicedSubtotal},
		{"invoiced tax", in.InvoicedTax},
		{"invoiced total", in.InvoicedTotal},
	} {
		if !field.amount.Currency().IsValid() {
			return fmt.Errorf("%w: %s", ErrInvalidCurrency, field.name)
		}
		if field.amount.IsNegative() {
			return fmt.Errorf("%w: %s", ErrNegativeValue, field.name)
		}
	}

	invoiceCurrency := in.InvoicedSubtotal.Currency()
	for _, amount := range []money.Money{in.InvoicedUnitPrice, in.InvoicedTax, in.InvoicedTotal} {
		if amount.Currency() != invoiceCurrency {
			return fmt.Errorf("%w: %s and %s", ErrCurrencyMismatch, invoiceCurrency.Code(), amount.Currency().Code())
		}
	}
	return nil
}
