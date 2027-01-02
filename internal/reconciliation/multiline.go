package reconciliation

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// categoryOrder defines the canonical rule order for deterministic output.
var categoryOrder = map[Category]int{
	CategoryUnmatchedLine:                  1,
	CategoryUnitMismatch:                   2,
	CategoryCurrencyMismatch:               3,
	CategoryDeliveryShortfall:              4,
	CategoryDeliveryExcess:                 5,
	CategoryAcceptanceShortfall:            6,
	CategoryAcceptanceExceedsDelivered:     7,
	CategoryInvoiceQuantityExceedsAccepted: 8,
	CategoryInvoiceQuantityBelowAccepted:   9,
	CategoryUnitPriceMismatch:              10,
	CategoryInvoiceSubtotalMismatch:        11,
	CategoryInvoiceAmountMismatch:          12,
	CategoryInvoiceTotalMismatch:           13,
}

// ReconcileMultiLine evaluates a multi-line transaction against RuleSetV2.
//
// It aggregates partial deliveries, acceptances, and split/multi-line invoices
// per (line_id, unit), rejects duplicate document or line IDs, never silently
// converts units or currencies, and emits discrepancies in canonical order
// (line_id, document_id, rule order) regardless of input slice ordering.
func ReconcileMultiLine(in MultiLineInput) (MultiLineRun, error) {
	if err := validateMultiLine(in); err != nil {
		return MultiLineRun{}, err
	}
	// Drop any monotonic reading and zone name so equal instants encode equally.
	in.EvaluatedAt = in.EvaluatedAt.UTC().Round(0)

	contractLines := make(map[string]LineTerm, len(in.Lines))
	for _, line := range in.Lines {
		contractLines[line.LineID] = line
	}

	found := []Discrepancy{}
	compare := func(category Category, lineID, docID string, expected, actual int64, unit, explanation string) {
		found = append(found, Discrepancy{
			Category:       category,
			LineID:         lineID,
			DocumentID:     docID,
			Expected:       strconv.FormatInt(expected, 10),
			Actual:         strconv.FormatInt(actual, 10),
			Difference:     strconv.FormatInt(actual-expected, 10), // both are non-negative
			UnitOrCurrency: unit,
			Explanation:    explanation,
		})
	}

	deliveredByLine := make(map[string]int64, len(in.Lines))
	for _, d := range in.Deliveries {
		line, ok := contractLines[d.LineID]
		if !ok {
			found = append(found, Discrepancy{
				Category:       CategoryUnmatchedLine,
				LineID:         d.LineID,
				DocumentID:     d.DocumentID,
				Expected:       "contract_line",
				Actual:         d.LineID,
				UnitOrCurrency: d.Unit,
				Explanation:    fmt.Sprintf("Delivery %s references unknown line %q.", d.DocumentID, d.LineID),
			})
			continue
		}
		if d.Unit != line.Unit {
			found = append(found, Discrepancy{
				Category:       CategoryUnitMismatch,
				LineID:         d.LineID,
				DocumentID:     d.DocumentID,
				Expected:       line.Unit,
				Actual:         d.Unit,
				UnitOrCurrency: "unit",
				Explanation:    fmt.Sprintf("Delivery %s for line %s uses unit %q, expected %q; quantity was not summed.", d.DocumentID, d.LineID, d.Unit, line.Unit),
			})
			continue
		}
		sum, err := add(deliveredByLine[d.LineID], d.Quantity)
		if err != nil {
			return MultiLineRun{}, fmt.Errorf("delivered quantity for line %s: %w", d.LineID, err)
		}
		deliveredByLine[d.LineID] = sum
	}

	acceptedByLine := make(map[string]int64, len(in.Lines))
	for _, a := range in.Acceptances {
		line, ok := contractLines[a.LineID]
		if !ok {
			found = append(found, Discrepancy{
				Category:       CategoryUnmatchedLine,
				LineID:         a.LineID,
				DocumentID:     a.DocumentID,
				Expected:       "contract_line",
				Actual:         a.LineID,
				UnitOrCurrency: a.Unit,
				Explanation:    fmt.Sprintf("Acceptance %s references unknown line %q.", a.DocumentID, a.LineID),
			})
			continue
		}
		if a.Unit != line.Unit {
			found = append(found, Discrepancy{
				Category:       CategoryUnitMismatch,
				LineID:         a.LineID,
				DocumentID:     a.DocumentID,
				Expected:       line.Unit,
				Actual:         a.Unit,
				UnitOrCurrency: "unit",
				Explanation:    fmt.Sprintf("Acceptance %s for line %s uses unit %q, expected %q; quantity was not summed.", a.DocumentID, a.LineID, a.Unit, line.Unit),
			})
			continue
		}
		sum, err := add(acceptedByLine[a.LineID], a.Quantity)
		if err != nil {
			return MultiLineRun{}, fmt.Errorf("accepted quantity for line %s: %w", a.LineID, err)
		}
		acceptedByLine[a.LineID] = sum
	}

	invoicedQtyByLine := make(map[string]int64, len(in.Lines))
	invoicedValByLine := make(map[string]int64, len(in.Lines))
	lineCurrencyMismatch := make(map[string]bool, len(in.Lines))

	for _, inv := range in.Invoices {
		var invLinesSum int64
		lineAmounts := make([]int64, len(inv.Lines))
		for idx, il := range inv.Lines {
			lineAmt, err := multiply(il.Quantity, il.UnitPrice.MinorUnits)
			if err != nil {
				return MultiLineRun{}, fmt.Errorf("invoice %s line %s amount: %w", inv.DocumentID, il.LineID, err)
			}
			lineAmounts[idx] = lineAmt
			invLinesSum, err = add(invLinesSum, lineAmt)
			if err != nil {
				return MultiLineRun{}, fmt.Errorf("invoice %s lines subtotal: %w", inv.DocumentID, err)
			}
		}

		invTotalExpected, err := add(inv.Subtotal.MinorUnits, inv.Tax.MinorUnits)
		if err != nil {
			return MultiLineRun{}, fmt.Errorf("invoice %s subtotal plus tax: %w", inv.DocumentID, err)
		}

		invCur := inv.Subtotal.Currency
		if inv.Subtotal.MinorUnits != invLinesSum {
			compare(CategoryInvoiceSubtotalMismatch, "", inv.DocumentID, invLinesSum, inv.Subtotal.MinorUnits, invCur,
				fmt.Sprintf("Invoice %s subtotal is %d %s minor units, but its lines sum to %d.",
					inv.DocumentID, inv.Subtotal.MinorUnits, invCur, invLinesSum))
		}
		if inv.Total.MinorUnits != invTotalExpected {
			compare(CategoryInvoiceTotalMismatch, "", inv.DocumentID, invTotalExpected, inv.Total.MinorUnits, invCur,
				fmt.Sprintf("Invoice %s total is %d %s minor units, but its subtotal plus tax is %d.",
					inv.DocumentID, inv.Total.MinorUnits, invCur, invTotalExpected))
		}

		for idx, il := range inv.Lines {
			line, ok := contractLines[il.LineID]
			if !ok {
				found = append(found, Discrepancy{
					Category:       CategoryUnmatchedLine,
					LineID:         il.LineID,
					DocumentID:     inv.DocumentID,
					Expected:       "contract_line",
					Actual:         il.LineID,
					UnitOrCurrency: il.Unit,
					Explanation:    fmt.Sprintf("Invoice %s references unknown line %q.", inv.DocumentID, il.LineID),
				})
				continue
			}
			if il.Unit != line.Unit {
				found = append(found, Discrepancy{
					Category:       CategoryUnitMismatch,
					LineID:         il.LineID,
					DocumentID:     inv.DocumentID,
					Expected:       line.Unit,
					Actual:         il.Unit,
					UnitOrCurrency: "unit",
					Explanation:    fmt.Sprintf("Invoice %s for line %s uses unit %q, expected %q; quantity was not summed.", inv.DocumentID, il.LineID, il.Unit, line.Unit),
				})
				continue
			}

			qtySum, err := add(invoicedQtyByLine[il.LineID], il.Quantity)
			if err != nil {
				return MultiLineRun{}, fmt.Errorf("invoiced quantity for line %s: %w", il.LineID, err)
			}
			invoicedQtyByLine[il.LineID] = qtySum

			if il.UnitPrice.Currency != line.ContractUnitPrice.Currency {
				lineCurrencyMismatch[il.LineID] = true
				found = append(found, Discrepancy{
					Category:       CategoryCurrencyMismatch,
					LineID:         il.LineID,
					DocumentID:     inv.DocumentID,
					Expected:       line.ContractUnitPrice.Currency,
					Actual:         il.UnitPrice.Currency,
					UnitOrCurrency: "currency",
					Explanation: fmt.Sprintf("Line %s is priced in %s but invoice %s is in %s; prices and amounts were not compared.",
						il.LineID, line.ContractUnitPrice.Currency, inv.DocumentID, il.UnitPrice.Currency),
				})
				continue
			}

			valSum, err := add(invoicedValByLine[il.LineID], lineAmounts[idx])
			if err != nil {
				return MultiLineRun{}, fmt.Errorf("invoiced amount for line %s: %w", il.LineID, err)
			}
			invoicedValByLine[il.LineID] = valSum

			if il.UnitPrice.MinorUnits != line.ContractUnitPrice.MinorUnits {
				compare(CategoryUnitPriceMismatch, il.LineID, inv.DocumentID,
					line.ContractUnitPrice.MinorUnits, il.UnitPrice.MinorUnits, line.ContractUnitPrice.Currency,
					fmt.Sprintf("Invoice %s unit price for line %s is %d %s minor units; the agreement says %d.",
						inv.DocumentID, il.LineID, il.UnitPrice.MinorUnits, line.ContractUnitPrice.Currency, line.ContractUnitPrice.MinorUnits))
			}
		}
	}

	for _, line := range in.Lines {
		delivered := deliveredByLine[line.LineID]
		accepted := acceptedByLine[line.LineID]
		invoicedQty := invoicedQtyByLine[line.LineID]

		var acceptedValue int64
		if !lineCurrencyMismatch[line.LineID] {
			var err error
			acceptedValue, err = multiply(accepted, line.ContractUnitPrice.MinorUnits)
			if err != nil {
				return MultiLineRun{}, fmt.Errorf("accepted quantity times contract price for line %s: %w", line.LineID, err)
			}
		}

		switch contracted := line.ContractedQuantity; {
		case delivered < contracted:
			compare(CategoryDeliveryShortfall, line.LineID, "", contracted, delivered, line.Unit,
				fmt.Sprintf("Line %s: delivered %d of %d contracted %s; %d are outstanding.", line.LineID, delivered, contracted, line.Unit, contracted-delivered))
		case delivered > contracted:
			compare(CategoryDeliveryExcess, line.LineID, "", contracted, delivered, line.Unit,
				fmt.Sprintf("Line %s: delivered %d %s, %d more than the %d contracted.", line.LineID, delivered, line.Unit, delivered-contracted, contracted))
		}

		switch {
		case accepted < delivered:
			compare(CategoryAcceptanceShortfall, line.LineID, "", delivered, accepted, line.Unit,
				fmt.Sprintf("Line %s: accepted %d of %d delivered %s; %d were not accepted.", line.LineID, accepted, delivered, line.Unit, delivered-accepted))
		case accepted > delivered:
			compare(CategoryAcceptanceExceedsDelivered, line.LineID, "", delivered, accepted, line.Unit,
				fmt.Sprintf("Line %s: accepted %d %s although only %d were delivered; check the records.", line.LineID, accepted, line.Unit, delivered))
		}

		switch {
		case invoicedQty > accepted:
			compare(CategoryInvoiceQuantityExceedsAccepted, line.LineID, "", accepted, invoicedQty, line.Unit,
				fmt.Sprintf("Line %s: invoiced %d %s but only %d were accepted.", line.LineID, invoicedQty, line.Unit, accepted))
		case invoicedQty < accepted:
			compare(CategoryInvoiceQuantityBelowAccepted, line.LineID, "", accepted, invoicedQty, line.Unit,
				fmt.Sprintf("Line %s: invoiced %d %s although %d were accepted.", line.LineID, invoicedQty, line.Unit, accepted))
		}

		if !lineCurrencyMismatch[line.LineID] && invoicedValByLine[line.LineID] != acceptedValue {
			compare(CategoryInvoiceAmountMismatch, line.LineID, "", acceptedValue, invoicedValByLine[line.LineID], line.ContractUnitPrice.Currency,
				fmt.Sprintf("Line %s: accepted quantity at agreed price is %d %s minor units; total invoiced line amount is %d.",
					line.LineID, acceptedValue, line.ContractUnitPrice.Currency, invoicedValByLine[line.LineID]))
		}
	}

	slices.SortStableFunc(found, func(a, b Discrepancy) int {
		if a.LineID != b.LineID {
			return strings.Compare(a.LineID, b.LineID)
		}
		if a.DocumentID != b.DocumentID {
			return strings.Compare(a.DocumentID, b.DocumentID)
		}
		return categoryOrder[a.Category] - categoryOrder[b.Category]
	})

	return MultiLineRun{
		Input:         in,
		Status:        statusFor(found),
		Discrepancies: found,
	}, nil
}

func validateMultiLine(in MultiLineInput) error {
	if in.RuleSetVersion != RuleSetV2 {
		return fmt.Errorf("%w: %q", ErrUnknownRuleSet, in.RuleSetVersion)
	}
	for _, field := range []struct{ name, value string }{
		{"transaction ID", in.TransactionID},
		{"agreement version ID", in.AgreementVersionID},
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
	if len(in.Lines) == 0 {
		return fmt.Errorf("%w: at least one contract line is required", ErrInvalidInput)
	}

	seenLines := make(map[string]struct{}, len(in.Lines))
	for _, line := range in.Lines {
		if strings.TrimSpace(line.LineID) == "" {
			return fmt.Errorf("%w: line ID is required", ErrInvalidInput)
		}
		if _, exists := seenLines[line.LineID]; exists {
			return fmt.Errorf("%w: %q", ErrDuplicateLine, line.LineID)
		}
		seenLines[line.LineID] = struct{}{}

		if strings.TrimSpace(line.Unit) == "" {
			return fmt.Errorf("%w: unit is required for line %q", ErrInvalidInput, line.LineID)
		}
		if line.ContractedQuantity < 0 {
			return fmt.Errorf("%w: contracted quantity for line %q", ErrNegativeValue, line.LineID)
		}
		if line.ContractUnitPrice.MinorUnits < 0 {
			return fmt.Errorf("%w: contract unit price for line %q", ErrNegativeValue, line.LineID)
		}
		if !isCurrencyCode(line.ContractUnitPrice.Currency) {
			return fmt.Errorf("%w: contract unit price for line %q needs a three-letter upper-case currency code", ErrInvalidInput, line.LineID)
		}
	}

	seenDeliveries := make(map[string]struct{}, len(in.Deliveries))
	for _, d := range in.Deliveries {
		if strings.TrimSpace(d.DocumentID) == "" {
			return fmt.Errorf("%w: delivery document ID is required", ErrInvalidInput)
		}
		if _, exists := seenDeliveries[d.DocumentID]; exists {
			return fmt.Errorf("%w: delivery %q", ErrDuplicateDocument, d.DocumentID)
		}
		seenDeliveries[d.DocumentID] = struct{}{}
		if strings.TrimSpace(d.LineID) == "" {
			return fmt.Errorf("%w: line ID is required for delivery %q", ErrInvalidInput, d.DocumentID)
		}
		if strings.TrimSpace(d.Unit) == "" {
			return fmt.Errorf("%w: unit is required for delivery %q", ErrInvalidInput, d.DocumentID)
		}
		if d.Quantity < 0 {
			return fmt.Errorf("%w: quantity for delivery %q", ErrNegativeValue, d.DocumentID)
		}
	}

	seenAcceptances := make(map[string]struct{}, len(in.Acceptances))
	for _, a := range in.Acceptances {
		if strings.TrimSpace(a.DocumentID) == "" {
			return fmt.Errorf("%w: acceptance document ID is required", ErrInvalidInput)
		}
		if _, exists := seenAcceptances[a.DocumentID]; exists {
			return fmt.Errorf("%w: acceptance %q", ErrDuplicateDocument, a.DocumentID)
		}
		seenAcceptances[a.DocumentID] = struct{}{}
		if strings.TrimSpace(a.LineID) == "" {
			return fmt.Errorf("%w: line ID is required for acceptance %q", ErrInvalidInput, a.DocumentID)
		}
		if strings.TrimSpace(a.Unit) == "" {
			return fmt.Errorf("%w: unit is required for acceptance %q", ErrInvalidInput, a.DocumentID)
		}
		if a.Quantity < 0 {
			return fmt.Errorf("%w: quantity for acceptance %q", ErrNegativeValue, a.DocumentID)
		}
	}

	seenInvoices := make(map[string]struct{}, len(in.Invoices))
	for _, inv := range in.Invoices {
		if strings.TrimSpace(inv.DocumentID) == "" {
			return fmt.Errorf("%w: invoice document ID is required", ErrInvalidInput)
		}
		if _, exists := seenInvoices[inv.DocumentID]; exists {
			return fmt.Errorf("%w: invoice %q", ErrDuplicateDocument, inv.DocumentID)
		}
		seenInvoices[inv.DocumentID] = struct{}{}

		for _, field := range []struct {
			name   string
			amount Money
		}{
			{"subtotal", inv.Subtotal},
			{"tax", inv.Tax},
			{"total", inv.Total},
		} {
			if field.amount.MinorUnits < 0 {
				return fmt.Errorf("%w: invoice %q %s", ErrNegativeValue, inv.DocumentID, field.name)
			}
			if !isCurrencyCode(field.amount.Currency) {
				return fmt.Errorf("%w: invoice %q %s needs a three-letter upper-case currency code", ErrInvalidInput, inv.DocumentID, field.name)
			}
		}

		invCur := inv.Subtotal.Currency
		if inv.Tax.Currency != invCur {
			return fmt.Errorf("%w: invoice %q mixes %s and %s", ErrCurrencyMismatch, inv.DocumentID, invCur, inv.Tax.Currency)
		}
		if inv.Total.Currency != invCur {
			return fmt.Errorf("%w: invoice %q mixes %s and %s", ErrCurrencyMismatch, inv.DocumentID, invCur, inv.Total.Currency)
		}

		seenInvLines := make(map[string]struct{}, len(inv.Lines))
		for _, il := range inv.Lines {
			if strings.TrimSpace(il.LineID) == "" {
				return fmt.Errorf("%w: line ID is required in invoice %q", ErrInvalidInput, inv.DocumentID)
			}
			if _, exists := seenInvLines[il.LineID]; exists {
				return fmt.Errorf("%w: %q in invoice %q", ErrDuplicateLine, il.LineID, inv.DocumentID)
			}
			seenInvLines[il.LineID] = struct{}{}
			if strings.TrimSpace(il.Unit) == "" {
				return fmt.Errorf("%w: unit is required for line %q in invoice %q", ErrInvalidInput, il.LineID, inv.DocumentID)
			}
			if il.Quantity < 0 {
				return fmt.Errorf("%w: quantity for line %q in invoice %q", ErrNegativeValue, il.LineID, inv.DocumentID)
			}
			if il.UnitPrice.MinorUnits < 0 {
				return fmt.Errorf("%w: unit price for line %q in invoice %q", ErrNegativeValue, il.LineID, inv.DocumentID)
			}
			if !isCurrencyCode(il.UnitPrice.Currency) {
				return fmt.Errorf("%w: unit price for line %q in invoice %q needs a three-letter upper-case currency code", ErrInvalidInput, il.LineID, inv.DocumentID)
			}
			if il.UnitPrice.Currency != invCur {
				return fmt.Errorf("%w: invoice %q line %q mixes %s and %s", ErrCurrencyMismatch, inv.DocumentID, il.LineID, invCur, il.UnitPrice.Currency)
			}
		}
	}

	return nil
}

func isCurrencyCode(code string) bool {
	if len(code) != 3 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return false
		}
	}
	return true
}

// multiply and add expect non-negative operands, which validateMultiLine guarantees.
func multiply(a, b int64) (int64, error) {
	if a != 0 && b > math.MaxInt64/a {
		return 0, ErrOverflow
	}
	return a * b, nil
}

func add(a, b int64) (int64, error) {
	if b > math.MaxInt64-a {
		return 0, ErrOverflow
	}
	return a + b, nil
}
