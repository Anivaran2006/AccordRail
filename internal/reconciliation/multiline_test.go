package reconciliation

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func lineUSD(amount int64) Money { return Money{MinorUnits: amount, Currency: "USD"} }

func multiLineExactMatch() MultiLineInput {
	return MultiLineInput{
		TransactionID:      "txn-ml-1",
		AgreementVersionID: "agreement-1-v2",
		RuleSetVersion:     RuleSetV2,
		EvaluatedAt:        evaluatedAt,
		Lines: []LineTerm{
			{LineID: "L1", Unit: "unit", ContractedQuantity: 100, ContractUnitPrice: lineUSD(500)},
			{LineID: "L2", Unit: "kg", ContractedQuantity: 50, ContractUnitPrice: lineUSD(1000)},
		},
		Deliveries: []DeliveryRecord{
			{DocumentID: "del-1", LineID: "L1", Unit: "unit", Quantity: 40},
			{DocumentID: "del-2", LineID: "L1", Unit: "unit", Quantity: 60},
			{DocumentID: "del-3", LineID: "L2", Unit: "kg", Quantity: 50},
		},
		Acceptances: []AcceptanceRecord{
			{DocumentID: "acc-1", LineID: "L1", Unit: "unit", Quantity: 100},
			{DocumentID: "acc-2", LineID: "L2", Unit: "kg", Quantity: 50},
		},
		Invoices: []InvoiceDocument{
			{
				DocumentID: "inv-1",
				Lines: []InvoiceLine{
					{LineID: "L1", Unit: "unit", Quantity: 40, UnitPrice: lineUSD(500)},
					{LineID: "L2", Unit: "kg", Quantity: 50, UnitPrice: lineUSD(1000)},
				},
				Subtotal: lineUSD(70_000),
				Tax:      lineUSD(7_000),
				Total:    lineUSD(77_000),
			},
			{
				DocumentID: "inv-2",
				Lines: []InvoiceLine{
					{LineID: "L1", Unit: "unit", Quantity: 60, UnitPrice: lineUSD(500)},
				},
				Subtotal: lineUSD(30_000),
				Tax:      lineUSD(3_000),
				Total:    lineUSD(33_000),
			},
		},
	}
}

type mlFinding struct {
	category                     Category
	lineID, documentID           string
	expected, actual, difference string
}

func TestReconcileMultiLine(t *testing.T) {
	tests := []struct {
		name   string
		build  func() MultiLineInput
		status Status
		want   []mlFinding
	}{
		{
			name:   "split deliveries and split invoices match",
			build:  multiLineExactMatch,
			status: StatusMatched,
			want:   nil,
		},
		{
			name: "single-line parity with v1 exact match",
			build: func() MultiLineInput {
				return MultiLineInput{
					TransactionID:      "txn-1",
					AgreementVersionID: "agreement-1-v2",
					RuleSetVersion:     RuleSetV2,
					EvaluatedAt:        evaluatedAt,
					Lines: []LineTerm{
						{LineID: "L1", Unit: "components", ContractedQuantity: 10_000, ContractUnitPrice: lineUSD(250)},
					},
					Deliveries: []DeliveryRecord{
						{DocumentID: "del-1", LineID: "L1", Unit: "components", Quantity: 10_000},
					},
					Acceptances: []AcceptanceRecord{
						{DocumentID: "acc-1", LineID: "L1", Unit: "components", Quantity: 10_000},
					},
					Invoices: []InvoiceDocument{
						{
							DocumentID: "inv-1",
							Lines:      []InvoiceLine{{LineID: "L1", Unit: "components", Quantity: 10_000, UnitPrice: lineUSD(250)}},
							Subtotal:   lineUSD(2_500_000),
							Tax:        lineUSD(250_000),
							Total:      lineUSD(2_750_000),
						},
					},
				}
			},
			status: StatusMatched,
			want:   nil,
		},
		{
			name: "multi-line partial delivery and acceptance",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Deliveries[1].Quantity = 40 // L1 delivered = 80 of 100
				in.Acceptances[0].Quantity = 80
				in.Invoices[1].Lines[0].Quantity = 40
				in.Invoices[1].Subtotal = lineUSD(20_000)
				in.Invoices[1].Tax = lineUSD(2_000)
				in.Invoices[1].Total = lineUSD(22_000)
				return in
			},
			status: StatusPartiallyReconciled,
			want: []mlFinding{
				{CategoryDeliveryShortfall, "L1", "", "100", "80", "-20"},
			},
		},
		{
			name: "split invoices over-billing by +5",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Invoices[1].Lines[0].Quantity = 65 // 40 + 65 = 105 vs 100 accepted
				in.Invoices[1].Subtotal = lineUSD(32_500)
				in.Invoices[1].Tax = lineUSD(3_250)
				in.Invoices[1].Total = lineUSD(35_750)
				return in
			},
			status: StatusDiscrepancyDetected,
			want: []mlFinding{
				{CategoryInvoiceQuantityExceedsAccepted, "L1", "", "100", "105", "5"},
				{CategoryInvoiceAmountMismatch, "L1", "", "50000", "52500", "2500"},
			},
		},
		{
			name: "unit mismatch is surfaced and never summed",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Deliveries[1].Unit = "box" // L1 expects "unit", so del-2 (60 box) is not summed
				return in
			},
			status: StatusDiscrepancyDetected,
			want: []mlFinding{
				{CategoryDeliveryShortfall, "L1", "", "100", "40", "-60"},
				{CategoryAcceptanceExceedsDelivered, "L1", "", "40", "100", "60"},
				{CategoryUnitMismatch, "L1", "del-2", "unit", "box", ""},
			},
		},
		{
			name: "currency mismatch across agreement and invoice skips cross-currency arithmetic",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Invoices[1].Lines[0].UnitPrice = Money{MinorUnits: 999, Currency: "EUR"}
				in.Invoices[1].Subtotal = Money{MinorUnits: 59_940, Currency: "EUR"}
				in.Invoices[1].Tax = Money{MinorUnits: 0, Currency: "EUR"}
				in.Invoices[1].Total = Money{MinorUnits: 59_940, Currency: "EUR"}
				return in
			},
			status: StatusDiscrepancyDetected,
			want: []mlFinding{
				{CategoryCurrencyMismatch, "L1", "inv-2", "USD", "EUR", ""},
			},
		},
		{
			name: "unmatched invoice line",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Invoices[1].Lines = append(in.Invoices[1].Lines, InvoiceLine{
					LineID: "L99", Unit: "unit", Quantity: 5, UnitPrice: lineUSD(100),
				})
				in.Invoices[1].Subtotal = lineUSD(30_500)
				in.Invoices[1].Total = lineUSD(33_500)
				return in
			},
			status: StatusDiscrepancyDetected,
			want: []mlFinding{
				{CategoryUnmatchedLine, "L99", "inv-2", "contract_line", "L99", ""},
			},
		},
		{
			name: "document-level subtotal and total mismatch",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Invoices[0].Subtotal = lineUSD(70_001)
				in.Invoices[0].Total = lineUSD(77_002)
				return in
			},
			status: StatusDiscrepancyDetected,
			want: []mlFinding{
				{CategoryInvoiceSubtotalMismatch, "", "inv-1", "70000", "70001", "1"},
				{CategoryInvoiceTotalMismatch, "", "inv-1", "77001", "77002", "1"},
			},
		},
		{
			name: "unit price mismatch on one split invoice",
			build: func() MultiLineInput {
				in := multiLineExactMatch()
				in.Invoices[1].Lines[0].UnitPrice = lineUSD(520)
				in.Invoices[1].Subtotal = lineUSD(31_200)
				in.Invoices[1].Tax = lineUSD(3_120)
				in.Invoices[1].Total = lineUSD(34_320)
				return in
			},
			status: StatusDiscrepancyDetected,
			want: []mlFinding{
				{CategoryInvoiceAmountMismatch, "L1", "", "50000", "51200", "1200"},
				{CategoryUnitPriceMismatch, "L1", "inv-2", "500", "520", "20"},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := test.build()
			run, err := ReconcileMultiLine(in)
			if err != nil {
				t.Fatalf("ReconcileMultiLine: %v", err)
			}
			var got []mlFinding
			for _, d := range run.Discrepancies {
				got = append(got, mlFinding{d.Category, d.LineID, d.DocumentID, d.Expected, d.Actual, d.Difference})
				if d.Explanation == "" || d.UnitOrCurrency == "" {
					t.Errorf("%s lacks an explanation or unit", d.Category)
				}
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("discrepancies\n got: %v\nwant: %v", got, test.want)
			}
			if run.Status != test.status {
				t.Errorf("status = %q, want %q", run.Status, test.status)
			}
		})
	}
}

func TestReconcileMultiLineRejects(t *testing.T) {
	tests := []struct {
		name   string
		change func(*MultiLineInput)
		want   error
	}{
		{"unknown rule set", func(in *MultiLineInput) { in.RuleSetVersion = RuleSetV1 }, ErrUnknownRuleSet},
		{"missing transaction", func(in *MultiLineInput) { in.TransactionID = " " }, ErrInvalidInput},
		{"missing agreement version", func(in *MultiLineInput) { in.AgreementVersionID = "" }, ErrInvalidInput},
		{"missing timestamp", func(in *MultiLineInput) { in.EvaluatedAt = time.Time{} }, ErrInvalidInput},
		{"local timestamp", func(in *MultiLineInput) {
			in.EvaluatedAt = evaluatedAt.In(time.FixedZone("IST", 19_800))
		}, ErrInvalidInput},
		{"empty contract lines", func(in *MultiLineInput) { in.Lines = nil }, ErrInvalidInput},
		{"duplicate contract line ID", func(in *MultiLineInput) {
			in.Lines = append(in.Lines, in.Lines[0])
		}, ErrDuplicateLine},
		{"duplicate delivery document ID", func(in *MultiLineInput) {
			in.Deliveries = append(in.Deliveries, in.Deliveries[0])
		}, ErrDuplicateDocument},
		{"duplicate acceptance document ID", func(in *MultiLineInput) {
			in.Acceptances = append(in.Acceptances, in.Acceptances[0])
		}, ErrDuplicateDocument},
		{"duplicate invoice document ID", func(in *MultiLineInput) {
			in.Invoices = append(in.Invoices, in.Invoices[0])
		}, ErrDuplicateDocument},
		{"duplicate line ID inside invoice", func(in *MultiLineInput) {
			in.Invoices[0].Lines = append(in.Invoices[0].Lines, in.Invoices[0].Lines[0])
		}, ErrDuplicateLine},
		{"negative delivery quantity", func(in *MultiLineInput) {
			in.Deliveries[0].Quantity = -1
		}, ErrNegativeValue},
		{"mixed currencies inside single invoice", func(in *MultiLineInput) {
			in.Invoices[0].Tax.Currency = "EUR"
		}, ErrCurrencyMismatch},
		{"mixed line currency inside single invoice", func(in *MultiLineInput) {
			in.Invoices[0].Lines[0].UnitPrice.Currency = "EUR"
		}, ErrCurrencyMismatch},
		{"delivery sum overflows int64", func(in *MultiLineInput) {
			in.Deliveries[0].Quantity = math.MaxInt64
			in.Deliveries[1].Quantity = 1
		}, ErrOverflow},
		{"acceptance sum overflows int64", func(in *MultiLineInput) {
			in.Acceptances[0].Quantity = math.MaxInt64
			in.Acceptances = append(in.Acceptances, AcceptanceRecord{
				DocumentID: "acc-extra", LineID: "L1", Unit: "unit", Quantity: 1,
			})
		}, ErrOverflow},
		{"invoice line product overflows int64", func(in *MultiLineInput) {
			in.Invoices[0].Lines[0].Quantity = math.MaxInt64
			in.Invoices[0].Lines[0].UnitPrice = lineUSD(2)
		}, ErrOverflow},
		{"invoice subtotal plus tax overflows int64", func(in *MultiLineInput) {
			in.Invoices[0].Subtotal = lineUSD(math.MaxInt64)
			in.Invoices[0].Tax = lineUSD(1)
		}, ErrOverflow},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := multiLineExactMatch()
			test.change(&in)
			run, err := ReconcileMultiLine(in)
			if !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			if run.Status != "" || run.Discrepancies != nil {
				t.Errorf("rejected input returned a run: %+v", run)
			}
		})
	}
}

func TestReconcileMultiLinePermutationInvariance(t *testing.T) {
	base := multiLineExactMatch()
	base.Deliveries[1].Quantity = 50 // L1 delivery shortfall (-10)
	base.Deliveries[1].Unit = "box"  // plus unit mismatch on del-2
	base.Invoices[0].Lines[0].UnitPrice = lineUSD(510)
	base.Invoices[0].Subtotal = lineUSD(70_001)
	base.Invoices[1].Lines = append(base.Invoices[1].Lines, InvoiceLine{
		LineID: "L99", Unit: "unit", Quantity: 1, UnitPrice: lineUSD(100),
	})

	runBase, err := ReconcileMultiLine(base)
	if err != nil {
		t.Fatalf("base run: %v", err)
	}
	wantJSON, err := json.Marshal(struct {
		Status        Status        `json:"status"`
		Discrepancies []Discrepancy `json:"discrepancies"`
	}{runBase.Status, runBase.Discrepancies})
	if err != nil {
		t.Fatalf("marshal base: %v", err)
	}

	// Reverse every slice in the input and verify identical discrepancies and status.
	perm := multiLineExactMatch()
	perm.Deliveries[1].Quantity = 50
	perm.Deliveries[1].Unit = "box"
	perm.Invoices[0].Lines[0].UnitPrice = lineUSD(510)
	perm.Invoices[0].Subtotal = lineUSD(70_001)
	perm.Invoices[1].Lines = append(perm.Invoices[1].Lines, InvoiceLine{
		LineID: "L99", Unit: "unit", Quantity: 1, UnitPrice: lineUSD(100),
	})

	perm.Lines = []LineTerm{perm.Lines[1], perm.Lines[0]}
	perm.Deliveries = []DeliveryRecord{perm.Deliveries[2], perm.Deliveries[1], perm.Deliveries[0]}
	perm.Acceptances = []AcceptanceRecord{perm.Acceptances[1], perm.Acceptances[0]}
	perm.Invoices[0].Lines = []InvoiceLine{perm.Invoices[0].Lines[1], perm.Invoices[0].Lines[0]}
	perm.Invoices[1].Lines = []InvoiceLine{perm.Invoices[1].Lines[1], perm.Invoices[1].Lines[0]}
	perm.Invoices = []InvoiceDocument{perm.Invoices[1], perm.Invoices[0]}

	runPerm, err := ReconcileMultiLine(perm)
	if err != nil {
		t.Fatalf("permuted run: %v", err)
	}
	gotJSON, err := json.Marshal(struct {
		Status        Status        `json:"status"`
		Discrepancies []Discrepancy `json:"discrepancies"`
	}{runPerm.Status, runPerm.Discrepancies})
	if err != nil {
		t.Fatalf("marshal perm: %v", err)
	}

	if !bytes.Equal(wantJSON, gotJSON) {
		t.Fatalf("permutation changed output:\nwant: %s\ngot:  %s", wantJSON, gotJSON)
	}
}
