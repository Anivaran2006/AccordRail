package obligation

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/agreement"
	"github.com/Raizeo/AccordRail/internal/platform/money"
)

func testAgreement(t *testing.T, deadline time.Time, qty int64) *agreement.Agreement {
	t.Helper()
	currency, err := money.ParseCurrency("USD")
	if err != nil {
		t.Fatalf("money.ParseCurrency() error = %v", err)
	}
	price, err := money.New(1500, currency)
	if err != nil {
		t.Fatalf("money.New() error = %v", err)
	}
	item, err := agreement.NewLineItem(" line-001 ", "Steel bolts", qty, " box ", price, deadline)
	if err != nil {
		t.Fatalf("NewLineItem() error = %v", err)
	}
	terms, err := agreement.NewTerms("USD", []agreement.LineItem{item}, "Inspect on delivery", 30)
	if err != nil {
		t.Fatalf("NewTerms() error = %v", err)
	}
	effective := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	ag, err := agreement.NewAgreement("agr-1", "org-buyer", "org-supplier", agreement.VersionInput{
		EffectiveAt: effective,
		Terms:       terms,
	})
	if err != nil {
		t.Fatalf("NewAgreement() error = %v", err)
	}
	return ag
}

func TestDeriveFromAgreementVersion(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+30*60)
	deadline := time.Date(2027, 2, 1, 17, 30, 0, 0, ist) // 12:00 UTC
	ag := testAgreement(t, deadline, 100)

	ob, err := DeriveFromAgreementVersion(ag, DeriveInput{
		ID:                     "obl-1",
		TransactionID:          "tx-1",
		AgreementVersionNumber: 1,
		LineItemRef:            " line-001 ",
		ResponsibleOrgID:       "org-supplier",
	})
	if err != nil {
		t.Fatalf("DeriveFromAgreementVersion() error = %v", err)
	}

	if ob.ID() != "obl-1" || ob.TransactionID() != "tx-1" {
		t.Fatalf("unexpected IDs: id=%q tx=%q", ob.ID(), ob.TransactionID())
	}
	if ob.AgreementID() != "agr-1" || ob.AgreementVersionNumber() != 1 {
		t.Fatalf("unexpected agreement provenance: id=%q ver=%d", ob.AgreementID(), ob.AgreementVersionNumber())
	}
	if ob.LineItemRef() != "line-001" || ob.Unit() != "box" || ob.ExpectedQuantity() != 100 {
		t.Fatalf("unexpected line provenance: ref=%q unit=%q qty=%d", ob.LineItemRef(), ob.Unit(), ob.ExpectedQuantity())
	}
	if ob.ResponsibleOrgID() != "org-supplier" || ob.CounterpartyOrgID() != "org-buyer" {
		t.Fatalf("unexpected parties: responsible=%q counterparty=%q", ob.ResponsibleOrgID(), ob.CounterpartyOrgID())
	}
	if ob.DueAt().Location() != time.UTC || !ob.DueAt().Equal(deadline) {
		t.Fatalf("DueAt() = %v (%v), want UTC %v", ob.DueAt(), ob.DueAt().Location(), deadline.UTC())
	}
	if ob.Status() != StatusPending || ob.FulfilledQuantity() != 0 {
		t.Fatalf("initial state = (%s, %d), want (pending, 0)", ob.Status(), ob.FulfilledQuantity())
	}

	// Buyer-responsible obligation swaps counterparty cleanly.
	buyerOb, err := DeriveFromAgreementVersion(ag, DeriveInput{
		ID:                     "obl-buyer",
		TransactionID:          "tx-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-buyer",
	})
	if err != nil {
		t.Fatalf("DeriveFromAgreementVersion(buyer) error = %v", err)
	}
	if buyerOb.ResponsibleOrgID() != "org-buyer" || buyerOb.CounterpartyOrgID() != "org-supplier" {
		t.Fatalf("unexpected buyer parties: %q / %q", buyerOb.ResponsibleOrgID(), buyerOb.CounterpartyOrgID())
	}
}

func TestDeriveFromAgreementVersionErrors(t *testing.T) {
	deadline := time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)
	ag := testAgreement(t, deadline, 50)
	agNoDeadline := testAgreement(t, time.Time{}, 50)

	cases := []struct {
		name string
		ag   *agreement.Agreement
		in   DeriveInput
		want error
	}{
		{
			name: "nil agreement",
			ag:   nil,
			in:   DeriveInput{ID: "o1", TransactionID: "t1", AgreementVersionNumber: 1, LineItemRef: "line-001", ResponsibleOrgID: "org-supplier"},
			want: ErrInvalidObligation,
		},
		{
			name: "unknown version",
			ag:   ag,
			in:   DeriveInput{ID: "o1", TransactionID: "t1", AgreementVersionNumber: 2, LineItemRef: "line-001", ResponsibleOrgID: "org-supplier"},
			want: agreement.ErrVersionNotFound,
		},
		{
			name: "unknown line item",
			ag:   ag,
			in:   DeriveInput{ID: "o1", TransactionID: "t1", AgreementVersionNumber: 1, LineItemRef: "line-999", ResponsibleOrgID: "org-supplier"},
			want: ErrInvalidObligation,
		},
		{
			name: "non-participant org",
			ag:   ag,
			in:   DeriveInput{ID: "o1", TransactionID: "t1", AgreementVersionNumber: 1, LineItemRef: "line-001", ResponsibleOrgID: "org-stranger"},
			want: ErrInvalidParties,
		},
		{
			name: "missing deadline on both line item and input",
			ag:   agNoDeadline,
			in:   DeriveInput{ID: "o1", TransactionID: "t1", AgreementVersionNumber: 1, LineItemRef: "line-001", ResponsibleOrgID: "org-supplier"},
			want: ErrInvalidTimestamp,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := DeriveFromAgreementVersion(tc.ag, tc.in); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	// Explicit DueAt fills in when LineItem.DeliveryDeadline() is zero.
	ob, err := DeriveFromAgreementVersion(agNoDeadline, DeriveInput{
		ID:                     "obl-fallback-due",
		TransactionID:          "tx-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		DueAt:                  deadline,
	})
	if err != nil {
		t.Fatalf("expected fallback DueAt to succeed, got %v", err)
	}
	if !ob.DueAt().Equal(deadline) || ob.DueAt().Location() != time.UTC {
		t.Fatalf("DueAt() = %v, want UTC %v", ob.DueAt(), deadline)
	}
}

func TestRecordFulfillmentLifecycleAndGuards(t *testing.T) {
	due := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	ist := time.FixedZone("IST", 5*3600+30*60)
	t1 := time.Date(2027, 2, 1, 15, 30, 0, 0, ist) // 10:00 UTC

	ob, err := NewObligation(ObligationInput{
		ID:                     "obl-1",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       100,
		Unit:                   "box",
		DueAt:                  due,
	})
	if err != nil {
		t.Fatalf("NewObligation() error = %v", err)
	}

	// Negative quantity rejected without mutation.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: -1, OccurredAt: t1}); !errors.Is(err, ErrInvalidQuantity) {
		t.Fatalf("negative qty error = %v, want ErrInvalidQuantity", err)
	}
	// Zero timestamp rejected without mutation.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 10}); !errors.Is(err, ErrInvalidTimestamp) {
		t.Fatalf("zero timestamp error = %v, want ErrInvalidTimestamp", err)
	}
	// Zero quantity is a valid no-op.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 0, OccurredAt: t1}); err != nil {
		t.Fatalf("zero qty error = %v", err)
	}
	if ob.Status() != StatusPending || ob.FulfilledQuantity() != 0 || !ob.LastFulfilledAt().IsZero() {
		t.Fatalf("zero qty mutated state: status=%s qty=%d last=%v", ob.Status(), ob.FulfilledQuantity(), ob.LastFulfilledAt())
	}

	// Partial fulfillment transitions pending -> partially_completed and normalizes timestamp to UTC.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 40, OccurredAt: t1}); err != nil {
		t.Fatalf("partial fulfillment error = %v", err)
	}
	if ob.Status() != StatusPartiallyCompleted || ob.FulfilledQuantity() != 40 {
		t.Fatalf("after partial = (%s, %d), want (partially_completed, 40)", ob.Status(), ob.FulfilledQuantity())
	}
	if ob.LastFulfilledAt().Location() != time.UTC || !ob.LastFulfilledAt().Equal(t1) {
		t.Fatalf("LastFulfilledAt() = %v (%v), want UTC %v", ob.LastFulfilledAt(), ob.LastFulfilledAt().Location(), t1.UTC())
	}

	// Over-fulfillment rejected by default without mutating state.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 61, OccurredAt: t1}); !errors.Is(err, ErrOverFulfillment) {
		t.Fatalf("over-fulfillment error = %v, want ErrOverFulfillment", err)
	}
	if ob.FulfilledQuantity() != 40 || ob.Status() != StatusPartiallyCompleted {
		t.Fatalf("rejected over-fulfillment mutated state: (%s, %d)", ob.Status(), ob.FulfilledQuantity())
	}

	// Exact completion transitions to completed.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 60, OccurredAt: t1}); err != nil {
		t.Fatalf("completion error = %v", err)
	}
	if ob.Status() != StatusCompleted || ob.FulfilledQuantity() != 100 {
		t.Fatalf("after completion = (%s, %d), want (completed, 100)", ob.Status(), ob.FulfilledQuantity())
	}

	// Default fulfillment after completed is rejected.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 5, OccurredAt: t1}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("fulfillment after completed error = %v, want ErrInvalidTransition", err)
	}
	// Explicit AllowOverFulfillment records excess delivery cleanly.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 5, OccurredAt: t1, AllowOverFulfillment: true}); err != nil {
		t.Fatalf("explicit over-fulfillment error = %v", err)
	}
	if ob.FulfilledQuantity() != 105 || ob.Status() != StatusCompleted {
		t.Fatalf("after explicit over-fulfillment = (%s, %d), want (completed, 105)", ob.Status(), ob.FulfilledQuantity())
	}
}

func TestRecordFulfillmentOverflowProtection(t *testing.T) {
	now := time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)
	ob, err := NewObligation(ObligationInput{
		ID:                     "obl-overflow",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       math.MaxInt64,
		Unit:                   "unit",
		DueAt:                  now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("NewObligation() error = %v", err)
	}
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: math.MaxInt64 - 5, OccurredAt: now}); err != nil {
		t.Fatalf("initial fulfillment error = %v", err)
	}
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: now, AllowOverFulfillment: true}); !errors.Is(err, ErrOverflow) {
		t.Fatalf("overflow error = %v, want ErrOverflow", err)
	}
	if ob.FulfilledQuantity() != math.MaxInt64-5 {
		t.Fatalf("overflow mutated fulfilledQuantity to %d", ob.FulfilledQuantity())
	}
}

func TestDisputeResolveAndCancelTransitions(t *testing.T) {
	due := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	ob, err := NewObligation(ObligationInput{
		ID:                     "obl-disp",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       100,
		Unit:                   "box",
		DueAt:                  due,
	})
	if err != nil {
		t.Fatalf("NewObligation() error = %v", err)
	}

	// Cannot resolve before disputing.
	if err := ob.ResolveDispute(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("ResolveDispute() error = %v, want ErrInvalidTransition", err)
	}
	// Dispute -> Resolve from pending restores pending.
	if err := ob.MarkDisputed(); err != nil {
		t.Fatalf("MarkDisputed() error = %v", err)
	}
	if ob.Status() != StatusDisputed {
		t.Fatalf("status = %s, want disputed", ob.Status())
	}
	// Cannot double-dispute or record fulfillment while disputed.
	if err := ob.MarkDisputed(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("double MarkDisputed() error = %v, want ErrInvalidTransition", err)
	}
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("fulfill while disputed error = %v, want ErrInvalidTransition", err)
	}
	if err := ob.ResolveDispute(); err != nil {
		t.Fatalf("ResolveDispute() error = %v", err)
	}
	if ob.Status() != StatusPending {
		t.Fatalf("restored status = %s, want pending", ob.Status())
	}

	// Partial -> Dispute -> Resolve restores partially_completed.
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 25, OccurredAt: due}); err != nil {
		t.Fatalf("partial fulfillment error = %v", err)
	}
	if err := ob.MarkDisputed(); err != nil {
		t.Fatalf("MarkDisputed(partial) error = %v", err)
	}
	if err := ob.ResolveDispute(); err != nil {
		t.Fatalf("ResolveDispute(partial) error = %v", err)
	}
	if ob.Status() != StatusPartiallyCompleted {
		t.Fatalf("restored status = %s, want partially_completed", ob.Status())
	}

	// Cancel is terminal.
	if err := ob.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if ob.Status() != StatusCancelled {
		t.Fatalf("status = %s, want cancelled", ob.Status())
	}
	if err := ob.Cancel(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("double Cancel() error = %v, want ErrInvalidTransition", err)
	}
	if err := ob.MarkDisputed(); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("MarkDisputed(cancelled) error = %v, want ErrInvalidTransition", err)
	}
	if err := ob.RecordFulfillment(FulfillmentInput{Quantity: 1, OccurredAt: due, AllowOverFulfillment: true}); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("RecordFulfillment(cancelled) error = %v, want ErrInvalidTransition", err)
	}
}

func TestMilestonesOrderingOverflowAndDefensiveCopy(t *testing.T) {
	d1 := time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)
	d2 := time.Date(2027, 2, 5, 12, 0, 0, 0, time.UTC)
	due := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)

	inputMilestones := []MilestoneInput{
		{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 40, DueAt: d1},
		{ID: "m2", Name: "Receive", Sequence: 2, TargetQuantity: 60, DueAt: d2},
	}

	ob, err := NewObligation(ObligationInput{
		ID:                     "obl-ms",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       100,
		Unit:                   "box",
		DueAt:                  due,
		Milestones:             inputMilestones,
	})
	if err != nil {
		t.Fatalf("NewObligation() error = %v", err)
	}

	// Mutating caller input slice must not mutate obligation state.
	inputMilestones[0].Name = "MUTATED"
	got := ob.Milestones()
	if len(got) != 2 || got[0].Name() != "Dispatch" || got[1].TargetQuantity() != 60 {
		t.Fatalf("input mutation leaked into obligation: %+v", got)
	}
	// Mutating getter slice must not mutate internal state.
	got[0] = Milestone{}
	got2 := ob.Milestones()
	if got2[0].ID() != "m1" {
		t.Fatalf("getter mutation leaked into obligation: %+v", got2)
	}

	// Valid milestone sum strictly less than expected_quantity.
	if _, err := NewObligation(ObligationInput{
		ID:                     "obl-ms-under",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       100,
		Unit:                   "box",
		DueAt:                  due,
		Milestones: []MilestoneInput{
			{ID: "m1", Name: "Partial", Sequence: 1, TargetQuantity: 35, DueAt: d1},
		},
	}); err != nil {
		t.Fatalf("expected sum < expected to pass, got %v", err)
	}

	// Validation error cases.
	badCases := []struct {
		name     string
		expected int64
		ms       []MilestoneInput
		want     error
	}{
		{
			name:     "empty milestone ID",
			expected: 100,
			ms:       []MilestoneInput{{ID: " ", Name: "A", Sequence: 1, TargetQuantity: 10, DueAt: d1}},
			want:     ErrInvalidMilestone,
		},
		{
			name:     "empty milestone name",
			expected: 100,
			ms:       []MilestoneInput{{ID: "m1", Name: " ", Sequence: 1, TargetQuantity: 10, DueAt: d1}},
			want:     ErrInvalidMilestone,
		},
		{
			name:     "negative milestone target quantity",
			expected: 100,
			ms:       []MilestoneInput{{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: -1, DueAt: d1}},
			want:     ErrInvalidQuantity,
		},
		{
			name:     "zero milestone due_at",
			expected: 100,
			ms:       []MilestoneInput{{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 10}},
			want:     ErrInvalidTimestamp,
		},
		{
			name:     "invalid milestone status",
			expected: 100,
			ms:       []MilestoneInput{{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 10, DueAt: d1, Status: MilestoneStatus("bogus")}},
			want:     ErrInvalidMilestone,
		},
		{
			name:     "completed_at set while pending",
			expected: 100,
			ms:       []MilestoneInput{{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 10, DueAt: d1, CompletedAt: d1, Status: MilestonePending}},
			want:     ErrInvalidMilestone,
		},
		{
			name:     "duplicate ID",
			expected: 100,
			ms: []MilestoneInput{
				{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 10, DueAt: d1},
				{ID: "m1", Name: "B", Sequence: 2, TargetQuantity: 10, DueAt: d2},
			},
			want: ErrDuplicateMilestoneID,
		},
		{
			name:     "non-ascending sequence",
			expected: 100,
			ms: []MilestoneInput{
				{ID: "m1", Name: "A", Sequence: 2, TargetQuantity: 10, DueAt: d1},
				{ID: "m2", Name: "B", Sequence: 2, TargetQuantity: 10, DueAt: d2},
			},
			want: ErrMilestoneOrder,
		},
		{
			name:     "decreasing due_at",
			expected: 100,
			ms: []MilestoneInput{
				{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 10, DueAt: d2},
				{ID: "m2", Name: "B", Sequence: 2, TargetQuantity: 10, DueAt: d1},
			},
			want: ErrMilestoneOrder,
		},
		{
			name:     "due_at exceeds obligation due_at",
			expected: 100,
			ms: []MilestoneInput{
				{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 10, DueAt: due.Add(time.Minute)},
			},
			want: ErrMilestoneOrder,
		},
		{
			name:     "sum exceeds expected quantity",
			expected: 100,
			ms: []MilestoneInput{
				{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: 60, DueAt: d1},
				{ID: "m2", Name: "B", Sequence: 2, TargetQuantity: 41, DueAt: d2},
			},
			want: ErrMilestoneQuantityExceeded,
		},
		{
			name:     "sum int64 overflow MaxInt64 + 1",
			expected: math.MaxInt64,
			ms: []MilestoneInput{
				{ID: "m1", Name: "A", Sequence: 1, TargetQuantity: math.MaxInt64, DueAt: d1},
				{ID: "m2", Name: "B", Sequence: 2, TargetQuantity: 1, DueAt: d2},
			},
			want: ErrOverflow,
		},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewObligation(ObligationInput{
				ID:                     "obl-bad",
				TransactionID:          "tx-1",
				AgreementID:            "agr-1",
				AgreementVersionNumber: 1,
				LineItemRef:            "line-001",
				ResponsibleOrgID:       "org-supplier",
				CounterpartyOrgID:      "org-buyer",
				ExpectedQuantity:       tc.expected,
				Unit:                   "box",
				DueAt:                  due,
				Milestones:             tc.ms,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestIsOverdueUTCAndTerminalStates(t *testing.T) {
	dueUTC := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	ist := time.FixedZone("IST", 5*3600+30*60)
	sameInstantIST := dueUTC.In(ist)

	ob, err := NewObligation(ObligationInput{
		ID:                     "obl-due",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       10,
		Unit:                   "box",
		DueAt:                  dueUTC,
	})
	if err != nil {
		t.Fatalf("NewObligation() error = %v", err)
	}

	if ob.IsOverdue(time.Time{}) {
		t.Fatal("zero asOf must return false")
	}
	if ob.IsOverdue(dueUTC.Add(-time.Nanosecond)) {
		t.Fatal("asOf < dueAt must return false")
	}
	if ob.IsOverdue(sameInstantIST) {
		t.Fatal("asOf == dueAt (different TZ) must return false")
	}
	if !ob.IsOverdue(sameInstantIST.Add(time.Nanosecond)) {
		t.Fatal("asOf > dueAt (different TZ) must return true")
	}

	// Disputed past due is still overdue.
	if err := ob.MarkDisputed(); err != nil {
		t.Fatalf("MarkDisputed() error = %v", err)
	}
	if !ob.IsOverdue(dueUTC.Add(time.Hour)) {
		t.Fatal("disputed obligation past due must return true")
	}
	if err := ob.ResolveDispute(); err != nil {
		t.Fatalf("ResolveDispute() error = %v", err)
	}

	// Cancelled is never overdue.
	if err := ob.Cancel(); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if ob.IsOverdue(dueUTC.Add(24 * time.Hour)) {
		t.Fatal("cancelled obligation must never be overdue")
	}

	// Completed is never overdue.
	doneOb, err := NewObligation(ObligationInput{
		ID:                     "obl-done",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       10,
		Unit:                   "box",
		DueAt:                  dueUTC,
	})
	if err != nil {
		t.Fatalf("NewObligation(done) error = %v", err)
	}
	if err := doneOb.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: dueUTC}); err != nil {
		t.Fatalf("RecordFulfillment() error = %v", err)
	}
	if doneOb.IsOverdue(dueUTC.Add(24 * time.Hour)) {
		t.Fatal("completed obligation must never be overdue")
	}
}

func TestNewObligationValidation(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+30*60)
	dueIST := time.Date(2027, 2, 10, 17, 30, 0, 0, ist)
	base := func() ObligationInput {
		return ObligationInput{
			ID:                     " obl-1 ",
			TransactionID:          " tx-1 ",
			AgreementID:            " agr-1 ",
			AgreementVersionNumber: 2,
			LineItemRef:            " line-001 ",
			ResponsibleOrgID:       " org-supplier ",
			CounterpartyOrgID:      " org-buyer ",
			ExpectedQuantity:       100,
			Unit:                   " box ",
			DueAt:                  dueIST,
		}
	}

	// Valid creation without milestones preserves trimmed provenance and UTC due_at.
	ob, err := NewObligation(base())
	if err != nil {
		t.Fatalf("NewObligation(valid) error = %v", err)
	}
	if ob.ID() != "obl-1" || ob.TransactionID() != "tx-1" || ob.AgreementID() != "agr-1" ||
		ob.AgreementVersionNumber() != 2 || ob.LineItemRef() != "line-001" ||
		ob.ResponsibleOrgID() != "org-supplier" || ob.CounterpartyOrgID() != "org-buyer" ||
		ob.ExpectedQuantity() != 100 || ob.Unit() != "box" || ob.Status() != StatusPending {
		t.Fatalf("unexpected provenance: %+v", ob)
	}
	if ob.DueAt().Location() != time.UTC || !ob.DueAt().Equal(dueIST) {
		t.Fatalf("DueAt() = %v (%v), want UTC %v", ob.DueAt(), ob.DueAt().Location(), dueIST.UTC())
	}
	if len(ob.Milestones()) != 0 {
		t.Fatalf("expected no milestones, got %d", len(ob.Milestones()))
	}

	cases := []struct {
		name   string
		mutate func(*ObligationInput)
		want   error
	}{
		{name: "empty id", mutate: func(in *ObligationInput) { in.ID = " " }, want: ErrInvalidObligation},
		{name: "empty transaction_id", mutate: func(in *ObligationInput) { in.TransactionID = "" }, want: ErrInvalidObligation},
		{name: "empty agreement_id", mutate: func(in *ObligationInput) { in.AgreementID = " " }, want: ErrInvalidObligation},
		{name: "zero agreement_version_number", mutate: func(in *ObligationInput) { in.AgreementVersionNumber = 0 }, want: ErrInvalidObligation},
		{name: "negative agreement_version_number", mutate: func(in *ObligationInput) { in.AgreementVersionNumber = -1 }, want: ErrInvalidObligation},
		{name: "empty line_item_ref", mutate: func(in *ObligationInput) { in.LineItemRef = " " }, want: ErrInvalidObligation},
		{name: "empty unit", mutate: func(in *ObligationInput) { in.Unit = "" }, want: ErrInvalidObligation},
		{name: "empty responsible_org_id", mutate: func(in *ObligationInput) { in.ResponsibleOrgID = " " }, want: ErrInvalidParties},
		{name: "empty counterparty_org_id", mutate: func(in *ObligationInput) { in.CounterpartyOrgID = "" }, want: ErrInvalidParties},
		{name: "identical parties", mutate: func(in *ObligationInput) { in.CounterpartyOrgID = in.ResponsibleOrgID }, want: ErrInvalidParties},
		{name: "zero expected_quantity", mutate: func(in *ObligationInput) { in.ExpectedQuantity = 0 }, want: ErrInvalidQuantity},
		{name: "negative expected_quantity", mutate: func(in *ObligationInput) { in.ExpectedQuantity = -5 }, want: ErrInvalidQuantity},
		{name: "zero due_at", mutate: func(in *ObligationInput) { in.DueAt = time.Time{} }, want: ErrInvalidTimestamp},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := base()
			tc.mutate(&in)
			if _, err := NewObligation(in); !errors.Is(err, tc.want) {
				t.Fatalf("NewObligation(%s) error = %v, want %v", tc.name, err, tc.want)
			}
		})
	}
}

func TestFullStateTransitionMatrix(t *testing.T) {
	due := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	makeObl := func(t *testing.T, status Status, fulfilled int64) *Obligation {
		t.Helper()
		var pre Status
		if status == StatusDisputed {
			pre = StatusPartiallyCompleted
		}
		ob, err := Rehydrate(RehydrateInput{
			ID:                     "obl-matrix",
			TransactionID:          "tx-1",
			AgreementID:            "agr-1",
			AgreementVersionNumber: 1,
			LineItemRef:            "line-001",
			ResponsibleOrgID:       "org-supplier",
			CounterpartyOrgID:      "org-buyer",
			ExpectedQuantity:       100,
			FulfilledQuantity:      fulfilled,
			Unit:                   "box",
			DueAt:                  due,
			Status:                 status,
			PreDisputeStatus:       pre,
		})
		if err != nil {
			t.Fatalf("Rehydrate(%s) error = %v", status, err)
		}
		return ob
	}

	tests := []struct {
		name      string
		start     Status
		fulfilled int64
		op        string
		run       func(*Obligation) error
		wantErr   error
		wantState Status
	}{
		// RecordFulfillment (default, +10)
		{name: "pending fulfill partial", start: StatusPending, fulfilled: 0, run: func(o *Obligation) error { return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}) }, wantState: StatusPartiallyCompleted},
		{name: "in_progress fulfill partial", start: StatusInProgress, fulfilled: 0, run: func(o *Obligation) error { return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}) }, wantState: StatusPartiallyCompleted},
		{name: "partially_completed fulfill to complete", start: StatusPartiallyCompleted, fulfilled: 90, run: func(o *Obligation) error { return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}) }, wantState: StatusCompleted},
		{name: "completed fulfill default rejected", start: StatusCompleted, fulfilled: 100, run: func(o *Obligation) error { return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}) }, wantErr: ErrInvalidTransition, wantState: StatusCompleted},
		{name: "completed fulfill allow over-fulfillment", start: StatusCompleted, fulfilled: 100, run: func(o *Obligation) error {
			return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due, AllowOverFulfillment: true})
		}, wantState: StatusCompleted},
		{name: "disputed fulfill rejected", start: StatusDisputed, fulfilled: 20, run: func(o *Obligation) error { return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}) }, wantErr: ErrInvalidTransition, wantState: StatusDisputed},
		{name: "cancelled fulfill rejected", start: StatusCancelled, fulfilled: 20, run: func(o *Obligation) error { return o.RecordFulfillment(FulfillmentInput{Quantity: 10, OccurredAt: due}) }, wantErr: ErrInvalidTransition, wantState: StatusCancelled},

		// MarkDisputed
		{name: "pending dispute", start: StatusPending, fulfilled: 0, run: func(o *Obligation) error { return o.MarkDisputed() }, wantState: StatusDisputed},
		{name: "in_progress dispute", start: StatusInProgress, fulfilled: 0, run: func(o *Obligation) error { return o.MarkDisputed() }, wantState: StatusDisputed},
		{name: "partially_completed dispute", start: StatusPartiallyCompleted, fulfilled: 20, run: func(o *Obligation) error { return o.MarkDisputed() }, wantState: StatusDisputed},
		{name: "completed dispute", start: StatusCompleted, fulfilled: 100, run: func(o *Obligation) error { return o.MarkDisputed() }, wantState: StatusDisputed},
		{name: "disputed dispute rejected", start: StatusDisputed, fulfilled: 20, run: func(o *Obligation) error { return o.MarkDisputed() }, wantErr: ErrInvalidTransition, wantState: StatusDisputed},
		{name: "cancelled dispute rejected", start: StatusCancelled, fulfilled: 20, run: func(o *Obligation) error { return o.MarkDisputed() }, wantErr: ErrInvalidTransition, wantState: StatusCancelled},

		// ResolveDispute
		{name: "pending resolve rejected", start: StatusPending, fulfilled: 0, run: func(o *Obligation) error { return o.ResolveDispute() }, wantErr: ErrInvalidTransition, wantState: StatusPending},
		{name: "in_progress resolve rejected", start: StatusInProgress, fulfilled: 0, run: func(o *Obligation) error { return o.ResolveDispute() }, wantErr: ErrInvalidTransition, wantState: StatusInProgress},
		{name: "partially_completed resolve rejected", start: StatusPartiallyCompleted, fulfilled: 20, run: func(o *Obligation) error { return o.ResolveDispute() }, wantErr: ErrInvalidTransition, wantState: StatusPartiallyCompleted},
		{name: "completed resolve rejected", start: StatusCompleted, fulfilled: 100, run: func(o *Obligation) error { return o.ResolveDispute() }, wantErr: ErrInvalidTransition, wantState: StatusCompleted},
		{name: "disputed resolve restores pre-dispute", start: StatusDisputed, fulfilled: 20, run: func(o *Obligation) error { return o.ResolveDispute() }, wantState: StatusPartiallyCompleted},
		{name: "cancelled resolve rejected", start: StatusCancelled, fulfilled: 20, run: func(o *Obligation) error { return o.ResolveDispute() }, wantErr: ErrInvalidTransition, wantState: StatusCancelled},

		// Cancel
		{name: "pending cancel", start: StatusPending, fulfilled: 0, run: func(o *Obligation) error { return o.Cancel() }, wantState: StatusCancelled},
		{name: "in_progress cancel", start: StatusInProgress, fulfilled: 0, run: func(o *Obligation) error { return o.Cancel() }, wantState: StatusCancelled},
		{name: "partially_completed cancel", start: StatusPartiallyCompleted, fulfilled: 20, run: func(o *Obligation) error { return o.Cancel() }, wantState: StatusCancelled},
		{name: "disputed cancel", start: StatusDisputed, fulfilled: 20, run: func(o *Obligation) error { return o.Cancel() }, wantState: StatusCancelled},
		{name: "completed cancel rejected", start: StatusCompleted, fulfilled: 100, run: func(o *Obligation) error { return o.Cancel() }, wantErr: ErrInvalidTransition, wantState: StatusCompleted},
		{name: "cancelled cancel rejected", start: StatusCancelled, fulfilled: 20, run: func(o *Obligation) error { return o.Cancel() }, wantErr: ErrInvalidTransition, wantState: StatusCancelled},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ob := makeObl(t, tc.start, tc.fulfilled)
			err := tc.run(ob)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("error = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("unexpected error = %v", err)
			}
			if ob.Status() != tc.wantState {
				t.Fatalf("status = %s, want %s", ob.Status(), tc.wantState)
			}
		})
	}
}

func TestIsOverdueBoundaryTable(t *testing.T) {
	dueUTC := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	ist := time.FixedZone("IST", 5*3600+30*60)
	est := time.FixedZone("EST", -5*3600)

	cases := []struct {
		name   string
		status Status
		asOf   time.Time
		want   bool
	}{
		{name: "pending before due", status: StatusPending, asOf: dueUTC.Add(-time.Second), want: false},
		{name: "pending equal due UTC", status: StatusPending, asOf: dueUTC, want: false},
		{name: "pending equal due IST", status: StatusPending, asOf: dueUTC.In(ist), want: false},
		{name: "pending equal due EST", status: StatusPending, asOf: dueUTC.In(est), want: false},
		{name: "pending after due EST", status: StatusPending, asOf: dueUTC.In(est).Add(time.Nanosecond), want: true},
		{name: "in_progress after due", status: StatusInProgress, asOf: dueUTC.Add(time.Minute), want: true},
		{name: "partially_completed after due", status: StatusPartiallyCompleted, asOf: dueUTC.Add(time.Minute), want: true},
		{name: "disputed after due", status: StatusDisputed, asOf: dueUTC.Add(time.Minute), want: true},
		{name: "completed after due", status: StatusCompleted, asOf: dueUTC.Add(24 * time.Hour), want: false},
		{name: "cancelled after due", status: StatusCancelled, asOf: dueUTC.Add(24 * time.Hour), want: false},
		{name: "zero asOf", status: StatusPending, asOf: time.Time{}, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fulfilled := int64(0)
			if tc.status == StatusPartiallyCompleted {
				fulfilled = 5
			} else if tc.status == StatusCompleted {
				fulfilled = 10
			}
			ob, err := Rehydrate(RehydrateInput{
				ID:                     "obl-ovd",
				TransactionID:          "tx-1",
				AgreementID:            "agr-1",
				AgreementVersionNumber: 1,
				LineItemRef:            "line-001",
				ResponsibleOrgID:       "org-supplier",
				CounterpartyOrgID:      "org-buyer",
				ExpectedQuantity:       10,
				FulfilledQuantity:      fulfilled,
				Unit:                   "box",
				DueAt:                  dueUTC,
				Status:                 tc.status,
			})
			if err != nil {
				t.Fatalf("Rehydrate() error = %v", err)
			}
			if got := ob.IsOverdue(tc.asOf); got != tc.want {
				t.Fatalf("IsOverdue(%v) = %v, want %v", tc.asOf, got, tc.want)
			}
		})
	}
}

func TestRehydrateAndNilReceivers(t *testing.T) {
	due := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	var nilOb *Obligation
	if nilOb.ID() != "" || nilOb.Status() != "" || nilOb.Milestones() != nil || nilOb.IsOverdue(due) {
		t.Fatal("nil Obligation getters should return zero values")
	}

	ob, err := Rehydrate(RehydrateInput{
		ID:                     "obl-reh",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 2,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       100,
		FulfilledQuantity:      30,
		Unit:                   "box",
		DueAt:                  due,
		Status:                 StatusDisputed,
	})
	if err != nil {
		t.Fatalf("Rehydrate() error = %v", err)
	}
	// ResolveDispute without explicit PreDisputeStatus derives from fulfillment progress.
	if err := ob.ResolveDispute(); err != nil {
		t.Fatalf("ResolveDispute() error = %v", err)
	}
	if ob.Status() != StatusPartiallyCompleted {
		t.Fatalf("status = %s, want partially_completed", ob.Status())
	}
}
