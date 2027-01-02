package settlement_test

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
	"github.com/Raizeo/AccordRail/internal/settlement"
)

func mustCurrency(t *testing.T, code string) money.Currency {
	t.Helper()
	c, err := money.ParseCurrency(code)
	if err != nil {
		t.Fatalf("ParseCurrency(%q): %v", code, err)
	}
	return c
}

func mustMoney(t *testing.T, amount int64, code string) money.Money {
	t.Helper()
	m, err := money.New(amount, mustCurrency(t, code))
	if err != nil {
		t.Fatalf("money.New(%d, %q): %v", amount, code, err)
	}
	return m
}

func baseTime() time.Time {
	return time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
}

func baseInput(t *testing.T) settlement.InstructionInput {
	t.Helper()
	ts := baseTime()
	return settlement.InstructionInput{
		ID:                  "stl-001",
		TransactionID:       "tx-001",
		AgreementVersionID:  "agv-001",
		ReconciliationRunID: "rec-001",
		InvoiceIDs:          []string{"inv-001", "inv-002"},
		PayerOrgID:          "org-buyer",
		BeneficiaryOrgID:    "org-supplier",
		IdempotencyKey:      "idem-stl-001",
		CreatedBy:           "user-creator",
		CreatedAt:           ts,
		Basis: settlement.SettlementBasis{
			GrossAmount:  mustMoney(t, 125000, "USD"),
			CalculatedAt: ts,
		},
	}
}

func advanceTo(t *testing.T, ins *settlement.SettlementInstruction, target settlement.Status) {
	t.Helper()
	ts := ins.UpdatedAt()
	steps := []settlement.TransitionInput{
		{Target: settlement.StatusPendingApproval, ActorID: "user-submitter", At: ts.Add(1 * time.Minute)},
		{Target: settlement.StatusApproved, ActorID: "user-approver", At: ts.Add(2 * time.Minute)},
		{Target: settlement.StatusReadyForHandoff, ActorID: "user-ops", At: ts.Add(3 * time.Minute)},
		{Target: settlement.StatusHandedOff, ActorID: "user-ops", At: ts.Add(4 * time.Minute), ExternalRef: "ext-001"},
		{Target: settlement.StatusConfirmed, ActorID: "user-ops", At: ts.Add(5 * time.Minute), ExternalRef: "ext-001"},
	}
	if ins.Status() == target {
		return
	}
	if target == settlement.StatusCancelled {
		if err := ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusCancelled,
			ActorID: "user-ops",
			At:      ts.Add(time.Minute),
			Reason:  "cancelled in test",
		}); err != nil {
			t.Fatalf("transition to cancelled: %v", err)
		}
		return
	}
	if target == settlement.StatusFailed {
		advanceTo(t, ins, settlement.StatusHandedOff)
		if err := ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusFailed,
			ActorID: "user-ops",
			At:      ins.UpdatedAt().Add(time.Minute),
			Reason:  "bank rejected",
		}); err != nil {
			t.Fatalf("transition to failed: %v", err)
		}
		return
	}
	for _, step := range steps {
		if err := ins.Transition(step); err != nil {
			t.Fatalf("transition to %s: %v", step.Target, err)
		}
		if step.Target == target {
			return
		}
	}
	t.Fatalf("could not advance instruction to %s", target)
}

func TestCalculateBasis_CurrenciesAndNetZero(t *testing.T) {
	ts := baseTime()

	tests := []struct {
		name         string
		currency     string
		gross        int64
		adjustments  []int64
		wantNet      string
		wantAdjTotal string
		wantZeroNet  bool
		wantErr      error
	}{
		{
			name:         "USD two-decimal with credit and surcharge",
			currency:     "USD",
			gross:        10050,
			adjustments:  []int64{-550, 200},
			wantNet:      "97.00",
			wantAdjTotal: "-3.50",
		},
		{
			name:         "JPY zero-decimal exact",
			currency:     "JPY",
			gross:        50000,
			adjustments:  []int64{-12500},
			wantNet:      "37500",
			wantAdjTotal: "-12500",
		},
		{
			name:         "KWD three-decimal exact",
			currency:     "KWD",
			gross:        15000,
			adjustments:  []int64{-2345},
			wantNet:      "12.655",
			wantAdjTotal: "-2.345",
		},
		{
			name:         "zero-net settled basis allowed explicitly",
			currency:     "USD",
			gross:        5000,
			adjustments:  []int64{-5000},
			wantNet:      "0.00",
			wantAdjTotal: "-50.00",
			wantZeroNet:  true,
		},
		{
			name:        "negative net rejected",
			currency:    "USD",
			gross:       1000,
			adjustments: []int64{-1001},
			wantErr:     settlement.ErrNegativeNetAmount,
		},
		{
			name:     "negative gross rejected",
			currency: "USD",
			gross:    -1,
			wantErr:  settlement.ErrNegativeAmount,
		},
		{
			name:        "overflow rejected",
			currency:    "JPY",
			gross:       math.MaxInt64,
			adjustments: []int64{1},
			wantErr:     settlement.ErrOverflow,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			adjs := make([]settlement.Adjustment, 0, len(tc.adjustments))
			for i, amt := range tc.adjustments {
				adjs = append(adjs, settlement.Adjustment{
					ID:     string(rune('a' + i)),
					Reason: "test adjustment",
					Amount: mustMoney(t, amt, tc.currency),
				})
			}
			res, err := settlement.CalculateBasis(settlement.SettlementBasis{
				GrossAmount:  mustMoney(t, tc.gross, tc.currency),
				Adjustments:  adjs,
				CalculatedAt: ts,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.NetAmount.String() != tc.wantNet {
				t.Fatalf("net amount = %s, want %s", res.NetAmount.String(), tc.wantNet)
			}
			if res.AdjustmentTotal.String() != tc.wantAdjTotal {
				t.Fatalf("adjustment total = %s, want %s", res.AdjustmentTotal.String(), tc.wantAdjTotal)
			}
			if res.ZeroNetSettled != tc.wantZeroNet {
				t.Fatalf("zero_net_settled = %v, want %v", res.ZeroNetSettled, tc.wantZeroNet)
			}
		})
	}
}

func TestCalculateBasis_ValidationErrors(t *testing.T) {
	ts := baseTime()
	ist := time.FixedZone("IST", 5*3600+1800)

	t.Run("currency mismatch in adjustment", func(t *testing.T) {
		_, err := settlement.CalculateBasis(settlement.SettlementBasis{
			GrossAmount: mustMoney(t, 1000, "USD"),
			Adjustments: []settlement.Adjustment{
				{ID: "adj-1", Reason: "credit", Amount: mustMoney(t, -100, "EUR")},
			},
			CalculatedAt: ts,
		})
		if !errors.Is(err, settlement.ErrCurrencyMismatch) {
			t.Fatalf("expected ErrCurrencyMismatch, got %v", err)
		}
	})

	t.Run("invalid zero currency", func(t *testing.T) {
		_, err := settlement.CalculateBasis(settlement.SettlementBasis{
			CalculatedAt: ts,
		})
		if !errors.Is(err, settlement.ErrInvalidCurrency) {
			t.Fatalf("expected ErrInvalidCurrency, got %v", err)
		}
	})

	t.Run("non-UTC timestamp rejected", func(t *testing.T) {
		_, err := settlement.CalculateBasis(settlement.SettlementBasis{
			GrossAmount:  mustMoney(t, 1000, "USD"),
			CalculatedAt: ts.In(ist),
		})
		if !errors.Is(err, settlement.ErrInvalidTimestamp) {
			t.Fatalf("expected ErrInvalidTimestamp, got %v", err)
		}
	})

	t.Run("duplicate adjustment id rejected", func(t *testing.T) {
		_, err := settlement.CalculateBasis(settlement.SettlementBasis{
			GrossAmount: mustMoney(t, 1000, "USD"),
			Adjustments: []settlement.Adjustment{
				{ID: "adj-1", Reason: "one", Amount: mustMoney(t, -100, "USD")},
				{ID: "adj-1", Reason: "two", Amount: mustMoney(t, -100, "USD")},
			},
			CalculatedAt: ts,
		})
		if !errors.Is(err, settlement.ErrInvalidBasis) {
			t.Fatalf("expected ErrInvalidBasis, got %v", err)
		}
	})

	t.Run("duplicate discrepancy id rejected", func(t *testing.T) {
		_, err := settlement.CalculateBasis(settlement.SettlementBasis{
			GrossAmount: mustMoney(t, 1000, "USD"),
			Discrepancies: []settlement.DiscrepancyRef{
				{ID: "disc-1", Blocking: true},
				{ID: "disc-1", Blocking: false},
			},
			CalculatedAt: ts,
		})
		if !errors.Is(err, settlement.ErrInvalidBasis) {
			t.Fatalf("expected ErrInvalidBasis, got %v", err)
		}
	})
}

func TestNewInstruction_Invariants(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+1800)

	cases := []struct {
		name    string
		mutate  func(in *settlement.InstructionInput)
		wantErr error
	}{
		{
			name:    "missing instruction id",
			mutate:  func(in *settlement.InstructionInput) { in.ID = "  " },
			wantErr: settlement.ErrInvalidInstruction,
		},
		{
			name:    "missing created_by",
			mutate:  func(in *settlement.InstructionInput) { in.CreatedBy = "" },
			wantErr: settlement.ErrMissingActor,
		},
		{
			name:    "identical payer and beneficiary",
			mutate:  func(in *settlement.InstructionInput) { in.BeneficiaryOrgID = in.PayerOrgID },
			wantErr: settlement.ErrInvalidParties,
		},
		{
			name:    "missing payer org",
			mutate:  func(in *settlement.InstructionInput) { in.PayerOrgID = "" },
			wantErr: settlement.ErrInvalidParties,
		},
		{
			name:    "empty idempotency key",
			mutate:  func(in *settlement.InstructionInput) { in.IdempotencyKey = "   " },
			wantErr: settlement.ErrInvalidIdempotencyKey,
		},
		{
			name:    "whitespace inside idempotency key",
			mutate:  func(in *settlement.InstructionInput) { in.IdempotencyKey = "idem key" },
			wantErr: settlement.ErrInvalidIdempotencyKey,
		},
		{
			name:    "overlong idempotency key",
			mutate:  func(in *settlement.InstructionInput) { in.IdempotencyKey = strings.Repeat("a", 129) },
			wantErr: settlement.ErrInvalidIdempotencyKey,
		},
		{
			name:    "zero created_at",
			mutate:  func(in *settlement.InstructionInput) { in.CreatedAt = time.Time{} },
			wantErr: settlement.ErrInvalidTimestamp,
		},
		{
			name:    "non-UTC created_at",
			mutate:  func(in *settlement.InstructionInput) { in.CreatedAt = baseTime().In(ist) },
			wantErr: settlement.ErrInvalidTimestamp,
		},
		{
			name:    "created_at precedes calculated_at",
			mutate:  func(in *settlement.InstructionInput) { in.CreatedAt = baseTime().Add(-time.Second) },
			wantErr: settlement.ErrInvalidTimestamp,
		},
		{
			name:    "duplicate invoice id",
			mutate:  func(in *settlement.InstructionInput) { in.InvoiceIDs = []string{"inv-1", "inv-1"} },
			wantErr: settlement.ErrInvalidInstruction,
		},
		{
			name:    "blank invoice id",
			mutate:  func(in *settlement.InstructionInput) { in.InvoiceIDs = []string{"inv-1", " "} },
			wantErr: settlement.ErrInvalidInstruction,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseInput(t)
			tc.mutate(&in)
			_, err := settlement.NewInstruction(in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("expected error %v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestTransitionMatrix_Exhaustive(t *testing.T) {
	allStatuses := []settlement.Status{
		settlement.StatusDraft,
		settlement.StatusPendingApproval,
		settlement.StatusApproved,
		settlement.StatusReadyForHandoff,
		settlement.StatusHandedOff,
		settlement.StatusConfirmed,
		settlement.StatusFailed,
		settlement.StatusCancelled,
	}

	allowed := map[settlement.Status]map[settlement.Status]bool{
		settlement.StatusDraft: {
			settlement.StatusPendingApproval: true,
			settlement.StatusCancelled:       true,
		},
		settlement.StatusPendingApproval: {
			settlement.StatusApproved:  true,
			settlement.StatusCancelled: true,
		},
		settlement.StatusApproved: {
			settlement.StatusReadyForHandoff: true,
			settlement.StatusCancelled:       true,
		},
		settlement.StatusReadyForHandoff: {
			settlement.StatusHandedOff: true,
			settlement.StatusCancelled: true,
		},
		settlement.StatusHandedOff: {
			settlement.StatusConfirmed: true,
			settlement.StatusFailed:    true,
		},
	}

	for _, from := range allStatuses {
		for _, to := range allStatuses {
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				ins, err := settlement.NewInstruction(baseInput(t))
				if err != nil {
					t.Fatalf("NewInstruction: %v", err)
				}
				advanceTo(t, ins, from)

				err = ins.Transition(settlement.TransitionInput{
					Target:      to,
					ActorID:     "user-approver-2",
					At:          ins.UpdatedAt().Add(time.Minute),
					ExternalRef: "ext-ref",
					Reason:      "reason",
				})
				wantOK := allowed[from][to]
				if wantOK {
					if err != nil {
						t.Fatalf("expected %s -> %s to succeed, got %v", from, to, err)
					}
					if ins.Status() != to {
						t.Fatalf("status = %s, want %s", ins.Status(), to)
					}
					return
				}
				if from.IsTerminal() {
					if !errors.Is(err, settlement.ErrImmutableInstruction) {
						t.Fatalf("expected ErrImmutableInstruction for %s -> %s, got %v", from, to, err)
					}
					return
				}
				if !errors.Is(err, settlement.ErrInvalidTransition) {
					t.Fatalf("expected ErrInvalidTransition for %s -> %s, got %v", from, to, err)
				}
			})
		}
	}
}

func TestTransitionGuards_SoDAndDiscrepanciesAndAttribution(t *testing.T) {
	t.Run("missing actor rejected", func(t *testing.T) {
		ins, err := settlement.NewInstruction(baseInput(t))
		if err != nil {
			t.Fatalf("NewInstruction: %v", err)
		}
		err = ins.Transition(settlement.TransitionInput{
			Target: settlement.StatusPendingApproval,
			At:     baseTime().Add(time.Minute),
		})
		if !errors.Is(err, settlement.ErrMissingActor) {
			t.Fatalf("expected ErrMissingActor, got %v", err)
		}
	})

	t.Run("backward timestamp rejected", func(t *testing.T) {
		ins, err := settlement.NewInstruction(baseInput(t))
		if err != nil {
			t.Fatalf("NewInstruction: %v", err)
		}
		err = ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusPendingApproval,
			ActorID: "user-submitter",
			At:      baseTime().Add(-time.Second),
		})
		if !errors.Is(err, settlement.ErrInvalidTimestamp) {
			t.Fatalf("expected ErrInvalidTimestamp, got %v", err)
		}
	})

	t.Run("self-approval rejected against creator and submitter", func(t *testing.T) {
		ins, err := settlement.NewInstruction(baseInput(t))
		if err != nil {
			t.Fatalf("NewInstruction: %v", err)
		}
		if err := ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusPendingApproval,
			ActorID: "user-submitter",
			At:      baseTime().Add(time.Minute),
		}); err != nil {
			t.Fatalf("submit: %v", err)
		}

		for _, actor := range []string{"user-creator", "user-submitter"} {
			err = ins.Transition(settlement.TransitionInput{
				Target:  settlement.StatusApproved,
				ActorID: actor,
				At:      baseTime().Add(2 * time.Minute),
			})
			if !errors.Is(err, settlement.ErrSelfApproval) {
				t.Fatalf("actor %s: expected ErrSelfApproval, got %v", actor, err)
			}
		}

		if err := ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusApproved,
			ActorID: "user-independent",
			At:      baseTime().Add(2 * time.Minute),
		}); err != nil {
			t.Fatalf("independent approval failed: %v", err)
		}
		if ins.ApprovedBy() != "user-independent" {
			t.Fatalf("approved_by = %q, want user-independent", ins.ApprovedBy())
		}
	})

	t.Run("explicit AllowSelfApproval permits creator approval", func(t *testing.T) {
		in := baseInput(t)
		in.AllowSelfApproval = true
		ins, err := settlement.NewInstruction(in)
		if err != nil {
			t.Fatalf("NewInstruction: %v", err)
		}
		_ = ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusPendingApproval,
			ActorID: "user-creator",
			At:      baseTime().Add(time.Minute),
		})
		if err := ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusApproved,
			ActorID: "user-creator",
			At:      baseTime().Add(2 * time.Minute),
		}); err != nil {
			t.Fatalf("expected self-approval to succeed when allowed, got %v", err)
		}
	})

	t.Run("unresolved blocking discrepancy blocks approval without override ref", func(t *testing.T) {
		in := baseInput(t)
		in.Basis.Discrepancies = []settlement.DiscrepancyRef{
			{ID: "disc-blocking", Blocking: true},
			{ID: "disc-resolved", Blocking: true, ResolutionRef: "disp-42"},
			{ID: "disc-info", Blocking: false},
		}
		ins, err := settlement.NewInstruction(in)
		if err != nil {
			t.Fatalf("NewInstruction: %v", err)
		}
		if len(ins.UnresolvedBlockingIDs()) != 1 || ins.UnresolvedBlockingIDs()[0] != "disc-blocking" {
			t.Fatalf("unexpected unresolved blocking IDs: %v", ins.UnresolvedBlockingIDs())
		}
		_ = ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusPendingApproval,
			ActorID: "user-submitter",
			At:      baseTime().Add(time.Minute),
		})
		err = ins.Transition(settlement.TransitionInput{
			Target:  settlement.StatusApproved,
			ActorID: "user-approver",
			At:      baseTime().Add(2 * time.Minute),
		})
		if !errors.Is(err, settlement.ErrUnresolvedDiscrepancy) {
			t.Fatalf("expected ErrUnresolvedDiscrepancy, got %v", err)
		}
		if err := ins.Transition(settlement.TransitionInput{
			Target:        settlement.StatusApproved,
			ActorID:       "user-approver",
			At:            baseTime().Add(2 * time.Minute),
			ResolutionRef: "override-disp-99",
		}); err != nil {
			t.Fatalf("expected approval with override ref to succeed, got %v", err)
		}
		if ins.ApprovalOverrideRef() != "override-disp-99" {
			t.Fatalf("override ref = %q, want override-disp-99", ins.ApprovalOverrideRef())
		}
	})

	t.Run("confirmed requires external ref and failed requires reason", func(t *testing.T) {
		ins, _ := settlement.NewInstruction(baseInput(t))
		_ = ins.Transition(settlement.TransitionInput{Target: settlement.StatusPendingApproval, ActorID: "s", At: baseTime().Add(time.Minute)})
		_ = ins.Transition(settlement.TransitionInput{Target: settlement.StatusApproved, ActorID: "a", At: baseTime().Add(2 * time.Minute)})
		_ = ins.Transition(settlement.TransitionInput{Target: settlement.StatusReadyForHandoff, ActorID: "o", At: baseTime().Add(3 * time.Minute)})
		_ = ins.Transition(settlement.TransitionInput{Target: settlement.StatusHandedOff, ActorID: "o", At: baseTime().Add(4 * time.Minute)})

		err := ins.Transition(settlement.TransitionInput{Target: settlement.StatusConfirmed, ActorID: "o", At: baseTime().Add(5 * time.Minute)})
		if !errors.Is(err, settlement.ErrInvalidInstruction) {
			t.Fatalf("expected ErrInvalidInstruction for missing external_ref, got %v", err)
		}
		err = ins.Transition(settlement.TransitionInput{Target: settlement.StatusFailed, ActorID: "o", At: baseTime().Add(5 * time.Minute)})
		if !errors.Is(err, settlement.ErrInvalidInstruction) {
			t.Fatalf("expected ErrInvalidInstruction for missing failure reason, got %v", err)
		}
	})
}

func TestImmutabilityAndReplacement(t *testing.T) {
	in := baseInput(t)
	in.Basis.Adjustments = []settlement.Adjustment{
		{ID: "adj-1", Reason: "credit", Amount: mustMoney(t, -500, "USD")},
	}
	in.Basis.Discrepancies = []settlement.DiscrepancyRef{
		{ID: "disc-1", Blocking: true},
	}

	ins, err := settlement.NewInstruction(in)
	if err != nil {
		t.Fatalf("NewInstruction: %v", err)
	}

	// Mutate caller input slices and verify isolation.
	in.InvoiceIDs[0] = "tampered"
	in.Basis.Adjustments[0].Reason = "tampered"
	in.Basis.Discrepancies[0].ResolutionRef = "tampered"

	if ins.InvoiceIDs()[0] != "inv-001" {
		t.Fatalf("invoice_ids mutated from caller input: %v", ins.InvoiceIDs())
	}
	if ins.Basis().Adjustments[0].Reason != "credit" {
		t.Fatalf("adjustments mutated from caller input: %+v", ins.Basis().Adjustments)
	}
	if ins.Basis().Discrepancies[0].ResolutionRef != "" {
		t.Fatalf("discrepancies mutated from caller input: %+v", ins.Basis().Discrepancies)
	}

	// Mutate slices returned by getters and verify isolation.
	invCopy := ins.InvoiceIDs()
	invCopy[0] = "mutated"
	basisCopy := ins.Basis()
	basisCopy.Adjustments[0].Reason = "mutated"
	blockingCopy := ins.UnresolvedBlockingIDs()
	blockingCopy[0] = "mutated"

	if ins.InvoiceIDs()[0] != "inv-001" ||
		ins.Basis().Adjustments[0].Reason != "credit" ||
		ins.UnresolvedBlockingIDs()[0] != "disc-1" {
		t.Fatalf("internal instruction state mutated via getter slice")
	}

	// Cannot replace a non-finalized instruction.
	repIn := baseInput(t)
	repIn.ID = "stl-002"
	repIn.IdempotencyKey = "idem-stl-002"
	if _, err := settlement.NewReplacementInstruction(ins, repIn); !errors.Is(err, settlement.ErrInvalidReplacement) {
		t.Fatalf("expected ErrInvalidReplacement for draft prior, got %v", err)
	}

	advanceTo(t, ins, settlement.StatusPendingApproval)
	if err := ins.Transition(settlement.TransitionInput{
		Target:        settlement.StatusApproved,
		ActorID:       "user-approver",
		At:            ins.UpdatedAt().Add(time.Minute),
		ResolutionRef: "disp-override-1",
	}); err != nil {
		t.Fatalf("approve with override: %v", err)
	}
	if err := ins.Transition(settlement.TransitionInput{
		Target:  settlement.StatusReadyForHandoff,
		ActorID: "user-ops",
		At:      ins.UpdatedAt().Add(time.Minute),
	}); err != nil {
		t.Fatalf("ready for handoff: %v", err)
	}
	if err := ins.Transition(settlement.TransitionInput{
		Target:      settlement.StatusHandedOff,
		ActorID:     "user-ops",
		At:          ins.UpdatedAt().Add(time.Minute),
		ExternalRef: "ext-001",
	}); err != nil {
		t.Fatalf("hand off: %v", err)
	}
	if err := ins.Transition(settlement.TransitionInput{
		Target:  settlement.StatusFailed,
		ActorID: "user-ops",
		At:      ins.UpdatedAt().Add(time.Minute),
		Reason:  "bank rejected",
	}); err != nil {
		t.Fatalf("fail: %v", err)
	}
	histCopy := ins.History()
	histCopy[0].ActorID = "mutated"
	if ins.History()[0].ActorID == "mutated" {
		t.Fatalf("history mutated via getter slice")
	}

	// Same ID or same idempotency key rejected.
	sameID := repIn
	sameID.ID = ins.ID()
	if _, err := settlement.NewReplacementInstruction(ins, sameID); !errors.Is(err, settlement.ErrInvalidReplacement) {
		t.Fatalf("expected ErrInvalidReplacement for same id, got %v", err)
	}
	sameKey := repIn
	sameKey.IdempotencyKey = ins.IdempotencyKey()
	if _, err := settlement.NewReplacementInstruction(ins, sameKey); !errors.Is(err, settlement.ErrInvalidReplacement) {
		t.Fatalf("expected ErrInvalidReplacement for same idempotency key, got %v", err)
	}

	replacement, err := settlement.NewReplacementInstruction(ins, repIn)
	if err != nil {
		t.Fatalf("NewReplacementInstruction: %v", err)
	}
	if replacement.PriorInstructionID() != ins.ID() {
		t.Fatalf("prior_instruction_id = %q, want %q", replacement.PriorInstructionID(), ins.ID())
	}
	if replacement.Status() != settlement.StatusDraft || ins.Status() != settlement.StatusFailed {
		t.Fatalf("unexpected statuses: replacement=%s prior=%s", replacement.Status(), ins.Status())
	}
}
