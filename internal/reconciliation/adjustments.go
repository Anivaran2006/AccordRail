package reconciliation

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

// RuleSetTaxAdjustmentsV1 identifies the deterministic tax-rounding, discount,
// and credit/debit adjustment rule set. It coexists with RuleSetV1 without
// changing any historical v1 output.
const RuleSetTaxAdjustmentsV1 = "v2-tax-adjustments"

// RoundingMode defines deterministic integer tie-breaking when multiplying
// minor-unit amounts by exact rational rates.
type RoundingMode string

const (
	// RoundingHalfEven rounds exact halves to the nearest even integer (banker's rounding).
	RoundingHalfEven RoundingMode = "half_even"
	// RoundingHalfUp rounds exact halves away from zero.
	RoundingHalfUp RoundingMode = "half_up"
	// RoundingHalfDown rounds exact halves toward zero.
	RoundingHalfDown RoundingMode = "half_down"
)

// DiscountKind selects whether a discount is fixed minor units or a rational rate.
type DiscountKind string

const (
	DiscountFixed DiscountKind = "fixed"
	DiscountRate  DiscountKind = "rate"
)

// DiscountOrder determines whether a discount reduces the taxable base.
type DiscountOrder string

const (
	DiscountBeforeTax DiscountOrder = "before_tax"
	DiscountAfterTax  DiscountOrder = "after_tax"
)

// AdjustmentKind distinguishes credit memos (reduce payable) from debit memos (increase payable).
type AdjustmentKind string

const (
	AdjustmentCreditMemo AdjustmentKind = "credit_memo"
	AdjustmentDebitMemo  AdjustmentKind = "debit_memo"
)

// Discrepancy categories produced by ReconcileAdjustments.
const (
	CategoryTaxAmountMismatch            Category = "tax_amount_mismatch"
	CategoryDiscountAmountMismatch       Category = "discount_amount_mismatch"
	CategoryNetPayableMismatch           Category = "net_payable_mismatch"
	CategoryUnmatchedAdjustmentReference Category = "unmatched_adjustment_reference"
)

// Errors returned by exact rate/rounding helpers and ReconcileAdjustments.
var (
	ErrInvalidRoundingMode     = errors.New("reconciliation: invalid rounding mode")
	ErrDuplicateAdjustmentID   = errors.New("reconciliation: duplicate adjustment ID")
	ErrDiscountExceedsSubtotal = errors.New("reconciliation: discount exceeds subtotal")
	ErrRateOutOfRange          = errors.New("reconciliation: discount rate exceeds 100%")
)

// ExactRate represents a non-negative rational rate as Numerator / Denominator
// (for example, 1800 / 10000 for 18.00%). Zero binary floating-point is used.
type ExactRate struct {
	Numerator   int64 `json:"numerator"`
	Denominator int64 `json:"denominator"`
}

// BasisPoints constructs an ExactRate in 1/10,000 units (1800 = 18.00%).
func BasisPoints(bps int64) (ExactRate, error) {
	return NewExactRate(bps, 10_000)
}

// NewExactRate constructs a validated non-negative rational rate.
func NewExactRate(numerator, denominator int64) (ExactRate, error) {
	if denominator <= 0 {
		return ExactRate{}, fmt.Errorf("%w: rate denominator must be positive", ErrInvalidInput)
	}
	if numerator < 0 {
		return ExactRate{}, fmt.Errorf("%w: rate numerator", ErrNegativeValue)
	}
	return ExactRate{Numerator: numerator, Denominator: denominator}, nil
}

func (r ExactRate) validate() error {
	if r.Denominator <= 0 {
		return fmt.Errorf("%w: rate denominator must be positive", ErrInvalidInput)
	}
	if r.Numerator < 0 {
		return fmt.Errorf("%w: rate numerator", ErrNegativeValue)
	}
	return nil
}

// String formats the rate as "<numerator>/<denominator>".
func (r ExactRate) String() string {
	return strconv.FormatInt(r.Numerator, 10) + "/" + strconv.FormatInt(r.Denominator, 10)
}

// RoundRat rounds an exact rational value to an int64 using mode.
// Exact halves are resolved strictly as:
//   - RoundingHalfEven: nearest even integer (50.5 -> 50, 51.5 -> 52, -50.5 -> -50, -51.5 -> -52)
//   - RoundingHalfUp:   away from zero      (50.5 -> 51, 51.5 -> 52, -50.5 -> -51, -51.5 -> -52)
//   - RoundingHalfDown: toward zero         (50.5 -> 50, 51.5 -> 51, -50.5 -> -50, -51.5 -> -51)
func RoundRat(r *big.Rat, mode RoundingMode) (int64, error) {
	if r == nil {
		return 0, fmt.Errorf("%w: rational value is required", ErrInvalidInput)
	}
	if !validRoundingMode(mode) {
		return 0, fmt.Errorf("%w: %q", ErrInvalidRoundingMode, mode)
	}

	neg := r.Sign() < 0
	absNum := new(big.Int).Abs(r.Num())
	den := r.Denom()

	q, rem := new(big.Int).QuoRem(absNum, den, new(big.Int))
	twiceRem := new(big.Int).Lsh(rem, 1)
	cmp := twiceRem.Cmp(den)

	roundAway := false
	switch {
	case cmp > 0:
		roundAway = true
	case cmp == 0:
		switch mode {
		case RoundingHalfUp:
			roundAway = true
		case RoundingHalfEven:
			roundAway = q.Bit(0) == 1
		case RoundingHalfDown:
			roundAway = false
		}
	}
	if roundAway {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	if !q.IsInt64() {
		return 0, ErrOverflow
	}
	return q.Int64(), nil
}

// MultiplyAndRound computes minorUnits * (rate.Numerator / rate.Denominator)
// using exact rational arithmetic and rounds with mode.
func MultiplyAndRound(minorUnits int64, rate ExactRate, mode RoundingMode) (int64, error) {
	if err := rate.validate(); err != nil {
		return 0, err
	}
	num := new(big.Int).Mul(big.NewInt(minorUnits), big.NewInt(rate.Numerator))
	product := new(big.Rat).SetFrac(num, big.NewInt(rate.Denominator))
	return RoundRat(product, mode)
}

func validRoundingMode(mode RoundingMode) bool {
	return mode == RoundingHalfEven || mode == RoundingHalfUp || mode == RoundingHalfDown
}

// TaxRule defines an agreed tax rate and rounding policy.
type TaxRule struct {
	Rate                ExactRate    `json:"rate"`
	RoundingMode        RoundingMode `json:"rounding_mode"`
	ToleranceMinorUnits int64        `json:"tolerance_minor_units,omitempty"`
}

// Discount defines an optional commercial discount applied before or after tax.
type Discount struct {
	Kind                DiscountKind  `json:"kind"`
	Order               DiscountOrder `json:"order"`
	Rate                ExactRate     `json:"rate,omitempty"`
	Amount              money.Money   `json:"amount,omitempty"`
	RoundingMode        RoundingMode  `json:"rounding_mode,omitempty"`
	ToleranceMinorUnits int64         `json:"tolerance_minor_units,omitempty"`
}

// Adjustment represents a credit memo or debit memo tied to an invoice.
type Adjustment struct {
	ID         string         `json:"id"`
	Kind       AdjustmentKind `json:"kind"`
	InvoiceID  string         `json:"invoice_id"`
	ReasonCode string         `json:"reason_code"`
	Amount     money.Money    `json:"amount"`
}

// AdjustmentInput holds the inputs for deterministic tax, discount, and
// credit/debit adjustment reconciliation.
type AdjustmentInput struct {
	InvoiceID                     string       `json:"invoice_id"`
	KnownInvoiceIDs               []string     `json:"known_invoice_ids,omitempty"`
	EvaluatedAt                   time.Time    `json:"evaluated_at"`
	Subtotal                      money.Money  `json:"subtotal"`
	Tax                           money.Money  `json:"tax"`
	DiscountAmount                money.Money  `json:"discount_amount"`
	NetPayable                    money.Money  `json:"net_payable"`
	TaxRule                       *TaxRule     `json:"tax_rule,omitempty"`
	Discount                      *Discount    `json:"discount,omitempty"`
	Adjustments                   []Adjustment `json:"adjustments,omitempty"`
	NetPayableToleranceMinorUnits int64        `json:"net_payable_tolerance_minor_units,omitempty"`
}

// CalculationBreakdown records every exact intermediate integer as a decimal
// string so auditors can reproduce net payable to the minor unit.
type CalculationBreakdown struct {
	Currency             string        `json:"currency"`
	Subtotal             string        `json:"subtotal"`
	ExpectedDiscount     string        `json:"expected_discount"`
	DiscountOrder        DiscountOrder `json:"discount_order,omitempty"`
	DiscountRoundingMode RoundingMode  `json:"discount_rounding_mode,omitempty"`
	TaxableBase          string        `json:"taxable_base"`
	ExpectedTax          string        `json:"expected_tax"`
	TaxRoundingMode      RoundingMode  `json:"tax_rounding_mode,omitempty"`
	TotalCredits         string        `json:"total_credits"`
	TotalDebits          string        `json:"total_debits"`
	ExpectedNetPayable   string        `json:"expected_net_payable"`
	ActualNetPayable     string        `json:"actual_net_payable"`
}

// AdjustmentRun is the deterministic result of ReconcileAdjustments.
type AdjustmentRun struct {
	Input         AdjustmentInput      `json:"input"`
	Breakdown     CalculationBreakdown `json:"breakdown"`
	Status        Status               `json:"status"`
	Discrepancies []Discrepancy        `json:"discrepancies"`
}

// ReconcileAdjustments validates invoice tax, commercial discounts, and
// credit/debit memo adjustments using exact math/big arithmetic.
func ReconcileAdjustments(in AdjustmentInput) (AdjustmentRun, error) {
	if err := validateAdjustmentInput(in); err != nil {
		return AdjustmentRun{}, err
	}
	in.EvaluatedAt = in.EvaluatedAt.UTC().Round(0)
	currency := in.Subtotal.Currency().Code()
	found := []Discrepancy{}

	var expectedDiscount int64
	var discountOrder DiscountOrder
	var discountRounding RoundingMode
	if in.Discount != nil {
		discountOrder = in.Discount.Order
		switch in.Discount.Kind {
		case DiscountFixed:
			expectedDiscount = in.Discount.Amount.Amount()
		case DiscountRate:
			discountRounding = in.Discount.RoundingMode
			var err error
			expectedDiscount, err = MultiplyAndRound(in.Subtotal.Amount(), in.Discount.Rate, in.Discount.RoundingMode)
			if err != nil {
				return AdjustmentRun{}, fmt.Errorf("discount calculation: %w", err)
			}
		}
		if expectedDiscount > in.Subtotal.Amount() {
			return AdjustmentRun{}, fmt.Errorf("%w: %d > %d", ErrDiscountExceedsSubtotal, expectedDiscount, in.Subtotal.Amount())
		}
		diff := in.DiscountAmount.Amount() - expectedDiscount
		if absInt64Diff(in.DiscountAmount.Amount(), expectedDiscount).Cmp(big.NewInt(in.Discount.ToleranceMinorUnits)) > 0 {
			explanation := fmt.Sprintf(
				"Discount mismatch (%s, %s): expected %d %s minor units, actual %d (tolerance %d).",
				in.Discount.Kind, in.Discount.Order, expectedDiscount, currency,
				in.DiscountAmount.Amount(), in.Discount.ToleranceMinorUnits,
			)
			if in.Discount.Kind == DiscountRate {
				explanation = fmt.Sprintf(
					"Discount mismatch (rate %s, %s, %s): expected %d %s minor units, actual %d (tolerance %d).",
					in.Discount.Rate, in.Discount.Order, in.Discount.RoundingMode, expectedDiscount,
					currency, in.DiscountAmount.Amount(), in.Discount.ToleranceMinorUnits,
				)
			}
			found = append(found, Discrepancy{
				Category:       CategoryDiscountAmountMismatch,
				Expected:       strconv.FormatInt(expectedDiscount, 10),
				Actual:         strconv.FormatInt(in.DiscountAmount.Amount(), 10),
				Difference:     strconv.FormatInt(diff, 10),
				UnitOrCurrency: currency,
				Explanation:    explanation,
			})
		}
	}

	taxableBase := in.Subtotal.Amount()
	if in.Discount != nil && in.Discount.Order == DiscountBeforeTax {
		taxableBase = in.Subtotal.Amount() - expectedDiscount
	}

	expectedTax := in.Tax.Amount()
	var taxRounding RoundingMode
	if in.TaxRule != nil {
		taxRounding = in.TaxRule.RoundingMode
		var err error
		expectedTax, err = MultiplyAndRound(taxableBase, in.TaxRule.Rate, in.TaxRule.RoundingMode)
		if err != nil {
			return AdjustmentRun{}, fmt.Errorf("tax calculation: %w", err)
		}
		if absInt64Diff(in.Tax.Amount(), expectedTax).Cmp(big.NewInt(in.TaxRule.ToleranceMinorUnits)) > 0 {
			diff := new(big.Int).Sub(big.NewInt(in.Tax.Amount()), big.NewInt(expectedTax))
			found = append(found, Discrepancy{
				Category:       CategoryTaxAmountMismatch,
				Expected:       strconv.FormatInt(expectedTax, 10),
				Actual:         strconv.FormatInt(in.Tax.Amount(), 10),
				Difference:     diff.String(),
				UnitOrCurrency: currency,
				Explanation: fmt.Sprintf(
					"Tax mismatch on taxable base %d at rate %s (%s): expected %d %s minor units, actual %d (tolerance %d).",
					taxableBase, in.TaxRule.Rate, in.TaxRule.RoundingMode, expectedTax,
					currency, in.Tax.Amount(), in.TaxRule.ToleranceMinorUnits,
				),
			})
		}
	}

	knownInvoices := make(map[string]struct{}, len(in.KnownInvoiceIDs)+1)
	knownInvoices[in.InvoiceID] = struct{}{}
	for _, id := range in.KnownInvoiceIDs {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			knownInvoices[trimmed] = struct{}{}
		}
	}

	totalCredits := big.NewInt(0)
	totalDebits := big.NewInt(0)
	for _, adj := range in.Adjustments {
		if _, ok := knownInvoices[adj.InvoiceID]; !ok {
			found = append(found, Discrepancy{
				Category:       CategoryUnmatchedAdjustmentReference,
				Expected:       in.InvoiceID,
				Actual:         adj.InvoiceID,
				UnitOrCurrency: "invoice_id",
				Explanation: fmt.Sprintf(
					"Adjustment %q (%s, reason %s) references unknown invoice %q and was not applied.",
					adj.ID, adj.Kind, adj.ReasonCode, adj.InvoiceID,
				),
			})
			continue
		}
		amt := big.NewInt(adj.Amount.Amount())
		if adj.Kind == AdjustmentCreditMemo {
			totalCredits.Add(totalCredits, amt)
		} else {
			totalDebits.Add(totalDebits, amt)
		}
	}

	// net_payable = subtotal - discount + tax - credits + debits (exact big.Int).
	expectedNet := big.NewInt(in.Subtotal.Amount())
	expectedNet.Sub(expectedNet, big.NewInt(expectedDiscount))
	expectedNet.Add(expectedNet, big.NewInt(expectedTax))
	expectedNet.Sub(expectedNet, totalCredits)
	expectedNet.Add(expectedNet, totalDebits)

	if !expectedNet.IsInt64() {
		return AdjustmentRun{}, fmt.Errorf("net payable: %w", ErrOverflow)
	}
	if !totalCredits.IsInt64() || !totalDebits.IsInt64() {
		return AdjustmentRun{}, fmt.Errorf("adjustment totals: %w", ErrOverflow)
	}

	actualNet := big.NewInt(in.NetPayable.Amount())
	netDiff := new(big.Int).Sub(actualNet, expectedNet)
	absNetDiff := new(big.Int).Abs(netDiff)
	if absNetDiff.Cmp(big.NewInt(in.NetPayableToleranceMinorUnits)) > 0 {
		found = append(found, Discrepancy{
			Category:       CategoryNetPayableMismatch,
			Expected:       expectedNet.String(),
			Actual:         actualNet.String(),
			Difference:     netDiff.String(),
			UnitOrCurrency: currency,
			Explanation: fmt.Sprintf(
				"Net payable mismatch: expected subtotal(%d) - discount(%d) + tax(%d) - credits(%s) + debits(%s) = %s %s minor units, actual %d (tolerance %d).",
				in.Subtotal.Amount(), expectedDiscount, expectedTax,
				totalCredits.String(), totalDebits.String(), expectedNet.String(),
				currency, in.NetPayable.Amount(), in.NetPayableToleranceMinorUnits,
			),
		})
	}

	breakdown := CalculationBreakdown{
		Currency:             currency,
		Subtotal:             strconv.FormatInt(in.Subtotal.Amount(), 10),
		ExpectedDiscount:     strconv.FormatInt(expectedDiscount, 10),
		DiscountOrder:        discountOrder,
		DiscountRoundingMode: discountRounding,
		TaxableBase:          strconv.FormatInt(taxableBase, 10),
		ExpectedTax:          strconv.FormatInt(expectedTax, 10),
		TaxRoundingMode:      taxRounding,
		TotalCredits:         totalCredits.String(),
		TotalDebits:          totalDebits.String(),
		ExpectedNetPayable:   expectedNet.String(),
		ActualNetPayable:     actualNet.String(),
	}

	status := StatusMatched
	if len(found) > 0 {
		status = StatusDiscrepancyDetected
	}
	return AdjustmentRun{
		Input:         in,
		Breakdown:     breakdown,
		Status:        status,
		Discrepancies: found,
	}, nil
}

func absInt64Diff(a, b int64) *big.Int {
	diff := new(big.Int).Sub(big.NewInt(a), big.NewInt(b))
	return diff.Abs(diff)
}

func validateAdjustmentInput(in AdjustmentInput) error {
	if strings.TrimSpace(in.InvoiceID) == "" {
		return fmt.Errorf("%w: invoice ID is required", ErrInvalidInput)
	}
	if in.EvaluatedAt.IsZero() {
		return fmt.Errorf("%w: evaluation timestamp is required", ErrInvalidInput)
	}
	if _, offset := in.EvaluatedAt.Zone(); offset != 0 {
		return fmt.Errorf("%w: evaluation timestamp must be UTC", ErrInvalidInput)
	}
	if in.NetPayableToleranceMinorUnits < 0 {
		return fmt.Errorf("%w: net payable tolerance", ErrNegativeValue)
	}

	currency := in.Subtotal.Currency()
	for _, field := range []struct {
		name   string
		amount money.Money
	}{
		{"subtotal", in.Subtotal},
		{"tax", in.Tax},
		{"discount amount", in.DiscountAmount},
	} {
		if field.amount.Amount() < 0 {
			return fmt.Errorf("%w: %s", ErrNegativeValue, field.name)
		}
		if !field.amount.Currency().IsValid() {
			return fmt.Errorf("%w: %s needs a valid ISO 4217 currency code", ErrInvalidCurrency, field.name)
		}
		if field.amount.Currency() != currency {
			return fmt.Errorf("%w: %s uses %s, expected %s", ErrCurrencyMismatch, field.name, field.amount.Currency().Code(), currency.Code())
		}
	}
	if !in.NetPayable.Currency().IsValid() {
		return fmt.Errorf("%w: net payable needs a valid ISO 4217 currency code", ErrInvalidCurrency)
	}
	if in.NetPayable.Currency() != currency {
		return fmt.Errorf("%w: net payable uses %s, expected %s", ErrCurrencyMismatch, in.NetPayable.Currency().Code(), currency.Code())
	}
	if in.NetPayable.Amount() == math.MinInt64 {
		// Guard only against pathological values when computing tolerances; valid int64 otherwise.
		return fmt.Errorf("net payable: %w", ErrOverflow)
	}

	if in.TaxRule != nil {
		if err := in.TaxRule.Rate.validate(); err != nil {
			return err
		}
		if !validRoundingMode(in.TaxRule.RoundingMode) {
			return fmt.Errorf("%w: %q", ErrInvalidRoundingMode, in.TaxRule.RoundingMode)
		}
		if in.TaxRule.ToleranceMinorUnits < 0 {
			return fmt.Errorf("%w: tax tolerance", ErrNegativeValue)
		}
	}

	if in.Discount != nil {
		if in.Discount.Order != DiscountBeforeTax && in.Discount.Order != DiscountAfterTax {
			return fmt.Errorf("%w: invalid discount order %q", ErrInvalidInput, in.Discount.Order)
		}
		if in.Discount.ToleranceMinorUnits < 0 {
			return fmt.Errorf("%w: discount tolerance", ErrNegativeValue)
		}
		switch in.Discount.Kind {
		case DiscountFixed:
			if in.Discount.Amount.Amount() < 0 {
				return fmt.Errorf("%w: fixed discount amount", ErrNegativeValue)
			}
			if !in.Discount.Amount.Currency().IsValid() {
				return fmt.Errorf("%w: fixed discount needs a valid ISO 4217 currency code", ErrInvalidCurrency)
			}
			if in.Discount.Amount.Currency() != currency {
				return fmt.Errorf("%w: fixed discount uses %s, expected %s", ErrCurrencyMismatch, in.Discount.Amount.Currency().Code(), currency.Code())
			}
		case DiscountRate:
			if err := in.Discount.Rate.validate(); err != nil {
				return err
			}
			if in.Discount.Rate.Numerator > in.Discount.Rate.Denominator {
				return fmt.Errorf("%w: %s", ErrRateOutOfRange, in.Discount.Rate)
			}
			if !validRoundingMode(in.Discount.RoundingMode) {
				return fmt.Errorf("%w: %q", ErrInvalidRoundingMode, in.Discount.RoundingMode)
			}
		default:
			return fmt.Errorf("%w: invalid discount kind %q", ErrInvalidInput, in.Discount.Kind)
		}
	}

	seenAdj := make(map[string]struct{}, len(in.Adjustments))
	for _, adj := range in.Adjustments {
		id := strings.TrimSpace(adj.ID)
		if id == "" {
			return fmt.Errorf("%w: adjustment ID is required", ErrInvalidInput)
		}
		if _, dup := seenAdj[id]; dup {
			return fmt.Errorf("%w: %q", ErrDuplicateAdjustmentID, id)
		}
		seenAdj[id] = struct{}{}

		if adj.Kind != AdjustmentCreditMemo && adj.Kind != AdjustmentDebitMemo {
			return fmt.Errorf("%w: invalid adjustment kind %q", ErrInvalidInput, adj.Kind)
		}
		if strings.TrimSpace(adj.InvoiceID) == "" {
			return fmt.Errorf("%w: adjustment %q requires invoice_id", ErrInvalidInput, id)
		}
		if strings.TrimSpace(adj.ReasonCode) == "" {
			return fmt.Errorf("%w: adjustment %q requires reason_code", ErrInvalidInput, id)
		}
		if adj.Amount.Amount() < 0 {
			return fmt.Errorf("%w: adjustment %q amount", ErrNegativeValue, id)
		}
		if !adj.Amount.Currency().IsValid() {
			return fmt.Errorf("%w: adjustment %q needs a valid ISO 4217 currency code", ErrInvalidCurrency, id)
		}
		if adj.Amount.Currency() != currency {
			return fmt.Errorf("%w: adjustment %q uses %s, expected %s", ErrCurrencyMismatch, id, adj.Amount.Currency().Code(), currency.Code())
		}
	}

	return nil
}
