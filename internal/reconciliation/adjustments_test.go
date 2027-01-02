package reconciliation

import (
	"errors"
	"math"
	"math/big"
	"testing"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

func moneyOf(minor int64, currency string) money.Money {
	cur, err := money.ParseCurrency(currency)
	if err != nil {
		panic(err)
	}
	m, err := money.New(minor, cur)
	if err != nil {
		panic(err)
	}
	return m
}

func TestMultiplyAndRoundTieBreaking(t *testing.T) {
	rate5, err := BasisPoints(500)
	if err != nil {
		t.Fatalf("BasisPoints(500): %v", err)
	}

	tests := []struct {
		name     string
		amount   int64
		rate     ExactRate
		halfEven int64
		halfUp   int64
		halfDown int64
	}{
		{"below half (50.25)", 1005, rate5, 50, 50, 50},
		{"exact half on even (50.50)", 1010, rate5, 50, 51, 50},
		{"exact half on odd (51.50)", 1030, rate5, 52, 52, 51},
		{"negative exact half on even (-50.50)", -1010, rate5, -50, -51, -50},
		{"negative exact half on odd (-51.50)", -1030, rate5, -52, -52, -51},
		{"above half (50.75)", 1015, rate5, 51, 51, 51},
		{"zero amount", 0, rate5, 0, 0, 0},
		{"100% max int64", math.MaxInt64, ExactRate{1, 1}, math.MaxInt64, math.MaxInt64, math.MaxInt64},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, modeCase := range []struct {
				mode RoundingMode
				want int64
			}{
				{RoundingHalfEven, tc.halfEven},
				{RoundingHalfUp, tc.halfUp},
				{RoundingHalfDown, tc.halfDown},
			} {
				got, err := MultiplyAndRound(tc.amount, tc.rate, modeCase.mode)
				if err != nil {
					t.Fatalf("MultiplyAndRound(%d, %s, %s) error = %v", tc.amount, tc.rate, modeCase.mode, err)
				}
				if got != modeCase.want {
					t.Fatalf("MultiplyAndRound(%d, %s, %s) = %d, want %d", tc.amount, tc.rate, modeCase.mode, got, modeCase.want)
				}
			}
		})
	}
}

func TestRoundRatOverflowAndValidation(t *testing.T) {
	tooBig := new(big.Rat).SetInt(new(big.Int).Add(big.NewInt(math.MaxInt64), big.NewInt(1)))
	if _, err := RoundRat(tooBig, RoundingHalfEven); !errors.Is(err, ErrOverflow) {
		t.Fatalf("RoundRat(MaxInt64+1) error = %v, want ErrOverflow", err)
	}
	if _, err := RoundRat(nil, RoundingHalfEven); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("RoundRat(nil) error = %v, want ErrInvalidInput", err)
	}
	if _, err := RoundRat(big.NewRat(1, 2), RoundingMode("nearest")); !errors.Is(err, ErrInvalidRoundingMode) {
		t.Fatalf("RoundRat(invalid mode) error = %v, want ErrInvalidRoundingMode", err)
	}
	if _, err := BasisPoints(-1); !errors.Is(err, ErrNegativeValue) {
		t.Fatalf("BasisPoints(-1) error = %v, want ErrNegativeValue", err)
	}
	if _, err := NewExactRate(1, 0); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("NewExactRate(1, 0) error = %v, want ErrInvalidInput", err)
	}
}

func TestReconcileAdjustmentsDiscountOrderingAndCurrencies(t *testing.T) {
	rate10, _ := BasisPoints(1000) // 10%
	rate18, _ := BasisPoints(1800) // 18%

	// USD: subtotal=1000, discount=10% before tax -> 100, taxable=900, tax=18% -> 162, net=1062.
	runBefore, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:      "inv-100",
		EvaluatedAt:    evaluatedAt,
		Subtotal:       moneyOf(1000, "USD"),
		DiscountAmount: moneyOf(100, "USD"),
		Tax:            moneyOf(162, "USD"),
		NetPayable:     moneyOf(1062, "USD"),
		Discount:       &Discount{Kind: DiscountRate, Order: DiscountBeforeTax, Rate: rate10, RoundingMode: RoundingHalfEven},
		TaxRule:        &TaxRule{Rate: rate18, RoundingMode: RoundingHalfEven},
	})
	if err != nil {
		t.Fatalf("before-tax error = %v", err)
	}
	if runBefore.Status != StatusMatched || len(runBefore.Discrepancies) != 0 {
		t.Fatalf("before-tax got status=%q discrepancies=%+v, want matched", runBefore.Status, runBefore.Discrepancies)
	}
	if runBefore.Breakdown.TaxableBase != "900" || runBefore.Breakdown.ExpectedNetPayable != "1062" {
		t.Fatalf("unexpected breakdown: %+v", runBefore.Breakdown)
	}

	// JPY (zero-decimal): discount=100 fixed AFTER tax -> taxable=1000, tax=10% -> 100, net=1000.
	runAfterJPY, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:      "inv-jpy",
		EvaluatedAt:    evaluatedAt,
		Subtotal:       moneyOf(1000, "JPY"),
		DiscountAmount: moneyOf(100, "JPY"),
		Tax:            moneyOf(100, "JPY"),
		NetPayable:     moneyOf(1000, "JPY"),
		Discount:       &Discount{Kind: DiscountFixed, Order: DiscountAfterTax, Amount: moneyOf(100, "JPY")},
		TaxRule:        &TaxRule{Rate: rate10, RoundingMode: RoundingHalfUp},
	})
	if err != nil {
		t.Fatalf("after-tax JPY error = %v", err)
	}
	if runAfterJPY.Status != StatusMatched || runAfterJPY.Breakdown.TaxableBase != "1000" {
		t.Fatalf("unexpected JPY run: %+v", runAfterJPY)
	}

	// KWD (three-decimal): 1030 fils at 5% under HALF_EVEN = 52 fils, HALF_DOWN = 51 fils.
	rate5, _ := BasisPoints(500)
	runKWD, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:      "inv-kwd",
		EvaluatedAt:    evaluatedAt,
		Subtotal:       moneyOf(1030, "KWD"),
		DiscountAmount: moneyOf(0, "KWD"),
		Tax:            moneyOf(51, "KWD"),
		NetPayable:     moneyOf(1081, "KWD"),
		TaxRule:        &TaxRule{Rate: rate5, RoundingMode: RoundingHalfEven},
	})
	if err != nil {
		t.Fatalf("KWD error = %v", err)
	}
	if runKWD.Status != StatusDiscrepancyDetected {
		t.Fatalf("KWD status = %q, want discrepancy_detected", runKWD.Status)
	}
	if len(runKWD.Discrepancies) != 2 ||
		runKWD.Discrepancies[0].Category != CategoryTaxAmountMismatch ||
		runKWD.Discrepancies[1].Category != CategoryNetPayableMismatch {
		t.Fatalf("unexpected KWD discrepancies: %+v", runKWD.Discrepancies)
	}
}

func TestReconcileAdjustmentsCreditAndDebitMemos(t *testing.T) {
	rate10, _ := BasisPoints(1000)
	// subtotal=1000, tax=100, credit=150 (shortfall), debit=25 (freight), net=975.
	run, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:       "inv-1",
		KnownInvoiceIDs: []string{"inv-1", "inv-0"},
		EvaluatedAt:     evaluatedAt,
		Subtotal:        moneyOf(1000, "USD"),
		DiscountAmount:  moneyOf(0, "USD"),
		Tax:             moneyOf(100, "USD"),
		NetPayable:      moneyOf(975, "USD"),
		TaxRule:         &TaxRule{Rate: rate10, RoundingMode: RoundingHalfEven},
		Adjustments: []Adjustment{
			{ID: "cr-1", Kind: AdjustmentCreditMemo, InvoiceID: "inv-1", ReasonCode: "short_delivery", Amount: moneyOf(150, "USD")},
			{ID: "db-1", Kind: AdjustmentDebitMemo, InvoiceID: "inv-0", ReasonCode: "freight_add", Amount: moneyOf(25, "USD")},
		},
	})
	if err != nil {
		t.Fatalf("ReconcileAdjustments error = %v", err)
	}
	if run.Status != StatusMatched || len(run.Discrepancies) != 0 {
		t.Fatalf("got status=%q discrepancies=%+v, want matched", run.Status, run.Discrepancies)
	}
	if run.Breakdown.TotalCredits != "150" || run.Breakdown.TotalDebits != "25" || run.Breakdown.ExpectedNetPayable != "975" {
		t.Fatalf("unexpected breakdown: %+v", run.Breakdown)
	}

	// Unknown invoice reference is flagged and NOT applied to net payable.
	runUnmatched, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:      "inv-1",
		EvaluatedAt:    evaluatedAt,
		Subtotal:       moneyOf(1000, "USD"),
		DiscountAmount: moneyOf(0, "USD"),
		Tax:            moneyOf(100, "USD"),
		NetPayable:     moneyOf(1100, "USD"),
		TaxRule:        &TaxRule{Rate: rate10, RoundingMode: RoundingHalfEven},
		Adjustments: []Adjustment{
			{ID: "cr-ghost", Kind: AdjustmentCreditMemo, InvoiceID: "inv-999", ReasonCode: "dispute", Amount: moneyOf(50, "USD")},
		},
	})
	if err != nil {
		t.Fatalf("unmatched error = %v", err)
	}
	if len(runUnmatched.Discrepancies) != 1 || runUnmatched.Discrepancies[0].Category != CategoryUnmatchedAdjustmentReference {
		t.Fatalf("expected unmatched_adjustment_reference, got %+v", runUnmatched.Discrepancies)
	}
}

func TestReconcileAdjustmentsRejectsInvalidInputs(t *testing.T) {
	base := func() AdjustmentInput {
		return AdjustmentInput{
			InvoiceID:      "inv-1",
			EvaluatedAt:    evaluatedAt,
			Subtotal:       moneyOf(1000, "USD"),
			DiscountAmount: moneyOf(0, "USD"),
			Tax:            moneyOf(0, "USD"),
			NetPayable:     moneyOf(1000, "USD"),
		}
	}

	tests := []struct {
		name   string
		mutate func(*AdjustmentInput)
		want   error
	}{
		{
			name: "discount rate over 100%",
			mutate: func(in *AdjustmentInput) {
				in.Discount = &Discount{Kind: DiscountRate, Order: DiscountBeforeTax, Rate: ExactRate{10001, 10000}, RoundingMode: RoundingHalfEven}
			},
			want: ErrRateOutOfRange,
		},
		{
			name: "fixed discount exceeds subtotal",
			mutate: func(in *AdjustmentInput) {
				in.Discount = &Discount{Kind: DiscountFixed, Order: DiscountBeforeTax, Amount: moneyOf(1001, "USD")}
			},
			want: ErrDiscountExceedsSubtotal,
		},
		{
			name: "fixed discount wrong currency",
			mutate: func(in *AdjustmentInput) {
				in.Discount = &Discount{Kind: DiscountFixed, Order: DiscountBeforeTax, Amount: moneyOf(100, "EUR")}
			},
			want: ErrCurrencyMismatch,
		},
		{
			name: "duplicate adjustment ID",
			mutate: func(in *AdjustmentInput) {
				in.Adjustments = []Adjustment{
					{ID: "adj-1", Kind: AdjustmentCreditMemo, InvoiceID: "inv-1", ReasonCode: "r1", Amount: moneyOf(10, "USD")},
					{ID: "adj-1", Kind: AdjustmentDebitMemo, InvoiceID: "inv-1", ReasonCode: "r2", Amount: moneyOf(5, "USD")},
				}
			},
			want: ErrDuplicateAdjustmentID,
		},
		{
			name: "adjustment missing invoice_id",
			mutate: func(in *AdjustmentInput) {
				in.Adjustments = []Adjustment{
					{ID: "adj-1", Kind: AdjustmentCreditMemo, InvoiceID: " ", ReasonCode: "r1", Amount: moneyOf(10, "USD")},
				}
			},
			want: ErrInvalidInput,
		},
		{
			name: "adjustment currency mismatch",
			mutate: func(in *AdjustmentInput) {
				in.Adjustments = []Adjustment{
					{ID: "adj-1", Kind: AdjustmentCreditMemo, InvoiceID: "inv-1", ReasonCode: "r1", Amount: moneyOf(10, "EUR")},
				}
			},
			want: ErrCurrencyMismatch,
		},
		{
			name: "negative tax tolerance",
			mutate: func(in *AdjustmentInput) {
				in.TaxRule = &TaxRule{Rate: ExactRate{10, 100}, RoundingMode: RoundingHalfEven, ToleranceMinorUnits: -1}
			},
			want: ErrNegativeValue,
		},
		{
			name: "net payable overflow with huge tax",
			mutate: func(in *AdjustmentInput) {
				in.Subtotal = moneyOf(math.MaxInt64, "USD")
				in.Tax = moneyOf(1, "USD")
				in.NetPayable = moneyOf(math.MaxInt64, "USD")
			},
			want: ErrOverflow,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			tc.mutate(&in)
			if _, err := ReconcileAdjustments(in); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestReconcileAdjustmentsToleranceAndDiscountMismatch(t *testing.T) {
	rate5, _ := BasisPoints(500)
	// Explicit 1-minor-unit tax tolerance allows 51 vs expected 52.
	run, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:      "inv-tol",
		EvaluatedAt:    evaluatedAt,
		Subtotal:       moneyOf(1030, "USD"),
		DiscountAmount: moneyOf(0, "USD"),
		Tax:            moneyOf(51, "USD"),
		NetPayable:     moneyOf(1082, "USD"),
		TaxRule:        &TaxRule{Rate: rate5, RoundingMode: RoundingHalfEven, ToleranceMinorUnits: 1},
	})
	if err != nil {
		t.Fatalf("tolerance run error = %v", err)
	}
	if run.Status != StatusMatched {
		t.Fatalf("status = %q, want matched (discrepancies: %+v)", run.Status, run.Discrepancies)
	}

	// Discount mismatch surfaced explicitly when tolerance is default 0.
	rate10, _ := BasisPoints(1000)
	runDisc, err := ReconcileAdjustments(AdjustmentInput{
		InvoiceID:      "inv-disc",
		EvaluatedAt:    evaluatedAt,
		Subtotal:       moneyOf(1000, "USD"),
		DiscountAmount: moneyOf(120, "USD"),
		Tax:            moneyOf(0, "USD"),
		NetPayable:     moneyOf(900, "USD"),
		Discount:       &Discount{Kind: DiscountRate, Order: DiscountBeforeTax, Rate: rate10, RoundingMode: RoundingHalfEven},
	})
	if err != nil {
		t.Fatalf("discount mismatch error = %v", err)
	}
	if len(runDisc.Discrepancies) != 1 || runDisc.Discrepancies[0].Category != CategoryDiscountAmountMismatch {
		t.Fatalf("expected discount_amount_mismatch, got %+v", runDisc.Discrepancies)
	}
}
