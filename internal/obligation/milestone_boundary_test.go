package obligation

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestMilestoneBoundaryValidInputs(t *testing.T) {
	dueAt := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		expected   int64
		milestones []MilestoneInput
		wantCount  int
	}{
		{
			name:       "empty milestones",
			expected:   100,
			milestones: nil,
			wantCount:  0,
		},
		{
			name:     "single milestone with zero quantity",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 0, DueAt: dueAt},
			},
			wantCount: 1,
		},
		{
			name:     "single milestone with positive quantity",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 50, DueAt: dueAt},
			},
			wantCount: 1,
		},
		{
			name:     "multiple ascending milestones",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 40, DueAt: dueAt},
				{ID: "m2", Name: "Delivery", Sequence: 2, TargetQuantity: 60, DueAt: dueAt},
			},
			wantCount: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ob, err := NewObligation(ObligationInput{
				ID:                     "obl-valid-boundary",
				TransactionID:          "tx-1",
				AgreementID:            "agr-1",
				AgreementVersionNumber: 1,
				LineItemRef:            "line-001",
				ResponsibleOrgID:       "org-supplier",
				CounterpartyOrgID:      "org-buyer",
				ExpectedQuantity:       tc.expected,
				Unit:                   "box",
				DueAt:                  dueAt,
				Milestones:             tc.milestones,
			})
			if err != nil {
				t.Fatalf("NewObligation() error = %v", err)
			}

			if got := len(ob.Milestones()); got != tc.wantCount {
				t.Errorf("milestone count = %d, want %d", got, tc.wantCount)
			}
		})
	}
}

func TestMilestoneBoundaryInvalidInputs(t *testing.T) {
	dueAt := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		expected   int64
		milestones []MilestoneInput
		want       error
	}{
		{
			name:     "duplicate sequence numbers",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 20, DueAt: dueAt},
				{ID: "m2", Name: "Delivery", Sequence: 1, TargetQuantity: 30, DueAt: dueAt},
			},
			want: ErrMilestoneOrder,
		},
		{
			name:     "out of order sequences",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 2, TargetQuantity: 20, DueAt: dueAt},
				{ID: "m2", Name: "Delivery", Sequence: 1, TargetQuantity: 30, DueAt: dueAt},
			},
			want: ErrMilestoneOrder,
		},
		{
			name:     "negative target quantity",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: -1, DueAt: dueAt},
			},
			want: ErrInvalidQuantity,
		},
		{
			name:     "total quantity exceeds expected quantity",
			expected: 100,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 60, DueAt: dueAt},
				{ID: "m2", Name: "Delivery", Sequence: 2, TargetQuantity: 41, DueAt: dueAt},
			},
			want: ErrMilestoneQuantityExceeded,
		},
		{
			name:     "target quantity integer overflow",
			expected: math.MaxInt64,
			milestones: []MilestoneInput{
				{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: math.MaxInt64, DueAt: dueAt},
				{ID: "m2", Name: "Delivery", Sequence: 2, TargetQuantity: 1, DueAt: dueAt},
			},
			want: ErrOverflow,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewObligation(ObligationInput{
				ID:                     "obl-invalid-boundary",
				TransactionID:          "tx-1",
				AgreementID:            "agr-1",
				AgreementVersionNumber: 1,
				LineItemRef:            "line-001",
				ResponsibleOrgID:       "org-supplier",
				CounterpartyOrgID:      "org-buyer",
				ExpectedQuantity:       tc.expected,
				Unit:                   "box",
				DueAt:                  dueAt,
				Milestones:             tc.milestones,
			})

			if !errors.Is(err, tc.want) {
				t.Errorf("NewObligation() error = %v, want %v", err, tc.want)
			}
		})
	}
}

func testRehydrateBoundaryInput(dueAt time.Time, milestones []MilestoneInput) RehydrateInput {
	return RehydrateInput{
		ID:                     "obl-rehydrate-boundary",
		TransactionID:          "tx-1",
		AgreementID:            "agr-1",
		AgreementVersionNumber: 1,
		LineItemRef:            "line-001",
		ResponsibleOrgID:       "org-supplier",
		CounterpartyOrgID:      "org-buyer",
		ExpectedQuantity:       100,
		Unit:                   "box",
		DueAt:                  dueAt,
		Status:                 StatusPending,
		Milestones:             milestones,
	}
}

func TestRehydratePreservesCompletedMilestone(t *testing.T) {
	dueAt := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)
	completedAt := dueAt.Add(-time.Hour)

	input := testRehydrateBoundaryInput(dueAt, []MilestoneInput{
		{
			ID:             "m1",
			Name:           "Dispatch",
			Sequence:       1,
			TargetQuantity: 50,
			DueAt:          dueAt,
			CompletedAt:    completedAt,
			Status:         MilestoneCompleted,
			EvidenceRef:    "proof-1",
		},
	})

	ob, err := Rehydrate(input)
	if err != nil {
		t.Fatalf("Rehydrate() error = %v", err)
	}

	milestones := ob.Milestones()
	if len(milestones) != 1 {
		t.Fatalf("milestone count = %d, want 1", len(milestones))
	}

	got := milestones[0]
	if got.Status() != MilestoneCompleted {
		t.Errorf("status = %q, want %q", got.Status(), MilestoneCompleted)
	}
	if !got.CompletedAt().Equal(completedAt) {
		t.Errorf("completedAt = %v, want %v", got.CompletedAt(), completedAt)
	}
	if got.EvidenceRef() != "proof-1" {
		t.Errorf("evidenceRef = %q, want proof-1", got.EvidenceRef())
	}
}

func TestRehydratePreservesCancelledMilestone(t *testing.T) {
	dueAt := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)

	input := testRehydrateBoundaryInput(dueAt, []MilestoneInput{
		{
			ID:             "m1",
			Name:           "Dispatch",
			Sequence:       1,
			TargetQuantity: 50,
			DueAt:          dueAt,
			Status:         MilestoneCancelled,
		},
	})

	ob, err := Rehydrate(input)
	if err != nil {
		t.Fatalf("Rehydrate() error = %v", err)
	}

	milestones := ob.Milestones()
	if len(milestones) != 1 {
		t.Fatalf("milestone count = %d, want 1", len(milestones))
	}

	if milestones[0].Status() != MilestoneCancelled {
		t.Errorf("status = %q, want %q", milestones[0].Status(), MilestoneCancelled)
	}
}

func TestRehydratePreservesMilestoneOrdering(t *testing.T) {
	dueAt := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)

	input := testRehydrateBoundaryInput(dueAt, []MilestoneInput{
		{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 30, DueAt: dueAt},
		{ID: "m2", Name: "Transit", Sequence: 2, TargetQuantity: 30, DueAt: dueAt},
		{ID: "m3", Name: "Delivery", Sequence: 3, TargetQuantity: 40, DueAt: dueAt},
	})

	ob, err := Rehydrate(input)
	if err != nil {
		t.Fatalf("Rehydrate() error = %v", err)
	}

	milestones := ob.Milestones()
	if len(milestones) != 3 {
		t.Fatalf("milestone count = %d, want 3", len(milestones))
	}

	for i, want := range []int{1, 2, 3} {
		if milestones[i].Sequence() != want {
			t.Errorf("milestones[%d].Sequence() = %d, want %d", i, milestones[i].Sequence(), want)
		}
	}
}

func TestRehydrateRejectsInvalidMilestones(t *testing.T) {
	dueAt := time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC)

	input := testRehydrateBoundaryInput(dueAt, []MilestoneInput{
		{ID: "m1", Name: "Dispatch", Sequence: 1, TargetQuantity: 30, DueAt: dueAt},
		{ID: "m1", Name: "Delivery", Sequence: 2, TargetQuantity: 30, DueAt: dueAt},
	})

	_, err := Rehydrate(input)
	if !errors.Is(err, ErrDuplicateMilestoneID) {
		t.Errorf("Rehydrate() error = %v, want %v", err, ErrDuplicateMilestoneID)
	}
}

func TestRehydrateNormalizesMilestoneTimestampsToUTC(t *testing.T) {
	ist := time.FixedZone("IST", 5*3600+30*60)

	dueAt := time.Date(2027, 2, 10, 17, 30, 0, 0, ist)
	completedAt := time.Date(2027, 2, 10, 16, 30, 0, 0, ist)

	input := testRehydrateBoundaryInput(dueAt, []MilestoneInput{
		{
			ID:             "m1",
			Name:           "Dispatch",
			Sequence:       1,
			TargetQuantity: 50,
			DueAt:          dueAt,
			CompletedAt:    completedAt,
			Status:         MilestoneCompleted,
		},
	})

	ob, err := Rehydrate(input)
	if err != nil {
		t.Fatalf("Rehydrate() error = %v", err)
	}

	milestones := ob.Milestones()
	if len(milestones) != 1 {
		t.Fatalf("milestone count = %d, want 1", len(milestones))
	}

	got := milestones[0]

	if got.DueAt().Location() != time.UTC {
		t.Errorf("DueAt location = %v, want UTC", got.DueAt().Location())
	}
	if got.CompletedAt().Location() != time.UTC {
		t.Errorf("CompletedAt location = %v, want UTC", got.CompletedAt().Location())
	}
	if !got.DueAt().Equal(dueAt) {
		t.Errorf("DueAt = %v, want instant %v", got.DueAt(), dueAt)
	}
	if !got.CompletedAt().Equal(completedAt) {
		t.Errorf("CompletedAt = %v, want instant %v", got.CompletedAt(), completedAt)
	}
}
