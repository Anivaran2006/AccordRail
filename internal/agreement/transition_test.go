package agreement

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

func TestTransitionFullMatrixAndInvalidTargets(t *testing.T) {
	statuses := []AgreementStatus{
		StatusDraft,
		StatusProposed,
		StatusActive,
		StatusExpired,
		StatusTerminated,
	}
	allowedPairs := map[[2]AgreementStatus]bool{
		{StatusDraft, StatusProposed}:    true,
		{StatusProposed, StatusActive}:   true,
		{StatusActive, StatusExpired}:    true,
		{StatusActive, StatusTerminated}: true,
	}

	t.Run("allowed_transitions", func(t *testing.T) {
		cases := []struct {
			from AgreementStatus
			to   AgreementStatus
		}{
			{from: StatusDraft, to: StatusProposed},
			{from: StatusProposed, to: StatusActive},
			{from: StatusActive, to: StatusExpired},
			{from: StatusActive, to: StatusTerminated},
		}
		for _, tc := range cases {
			t.Run(string(tc.from)+"_to_"+string(tc.to), func(t *testing.T) {
				a := agreementAtStatus(t, tc.from)
				beforeVersions := a.Versions()

				if !a.CanTransitionTo(tc.to) {
					t.Fatalf("CanTransitionTo(%q) = false, want true", tc.to)
				}
				if err := a.TransitionTo(tc.to); err != nil {
					t.Fatalf("TransitionTo(%q) error = %v, want nil", tc.to, err)
				}
				if a.Status() != tc.to {
					t.Fatalf("Status() = %q, want %q", a.Status(), tc.to)
				}
				assertVersionsUnchanged(t, beforeVersions, a.Versions())
			})
		}
	})

	t.Run("denied_valid_target_transitions", func(t *testing.T) {
		for _, from := range statuses {
			for _, to := range statuses {
				if allowedPairs[[2]AgreementStatus{from, to}] {
					continue
				}
				t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
					a := agreementAtStatus(t, from)
					beforeVersions := a.Versions()

					if a.CanTransitionTo(to) {
						t.Fatalf("CanTransitionTo(%q) = true, want false", to)
					}
					err := a.TransitionTo(to)
					if !errors.Is(err, ErrInvalidTransition) {
						t.Fatalf("TransitionTo(%q) error = %v, want ErrInvalidTransition", to, err)
					}

					wantTerminal := from.IsTerminal()
					wantSame := !from.IsTerminal() && from == to
					if got := errors.Is(err, ErrTerminalStatus); got != wantTerminal {
						t.Fatalf("errors.Is(err, ErrTerminalStatus) = %v, want %v (err=%v)", got, wantTerminal, err)
					}
					if got := errors.Is(err, ErrSameStatus); got != wantSame {
						t.Fatalf("errors.Is(err, ErrSameStatus) = %v, want %v (err=%v)", got, wantSame, err)
					}
					if errors.Is(err, ErrInvalidStatus) {
						t.Fatalf("unexpected ErrInvalidStatus for valid target %q (err=%v)", to, err)
					}

					if a.Status() != from {
						t.Fatalf("failed TransitionTo(%q) mutated status to %q, want %q", to, a.Status(), from)
					}
					assertVersionsUnchanged(t, beforeVersions, a.Versions())
				})
			}
		}
	})

	t.Run("unknown_or_empty_targets_from_every_state", func(t *testing.T) {
		badTargets := []struct {
			name   string
			target AgreementStatus
		}{
			{name: "empty", target: ""},
			{name: "cancelled", target: "cancelled"},
			{name: "uppercase_DRAFT", target: "DRAFT"},
			{name: "unknown", target: "unknown"},
		}
		for _, from := range statuses {
			for _, bad := range badTargets {
				t.Run(string(from)+"_to_"+bad.name, func(t *testing.T) {
					a := agreementAtStatus(t, from)
					beforeVersions := a.Versions()

					if a.CanTransitionTo(bad.target) {
						t.Fatalf("CanTransitionTo(%q) = true, want false", bad.target)
					}
					err := a.TransitionTo(bad.target)
					if !errors.Is(err, ErrInvalidTransition) || !errors.Is(err, ErrInvalidStatus) {
						t.Fatalf("TransitionTo(%q) error = %v, want ErrInvalidTransition + ErrInvalidStatus", bad.target, err)
					}
					if errors.Is(err, ErrTerminalStatus) {
						t.Fatalf("unexpected ErrTerminalStatus for invalid target %q (err=%v)", bad.target, err)
					}
					if errors.Is(err, ErrSameStatus) {
						t.Fatalf("unexpected ErrSameStatus for invalid target %q (err=%v)", bad.target, err)
					}
					if a.Status() != from {
						t.Fatalf("invalid target mutated status to %q, want %q", a.Status(), from)
					}
					assertVersionsUnchanged(t, beforeVersions, a.Versions())
				})
			}
		}
	})
}

func TestAgreementRepeatedTransitions(t *testing.T) {
	cases := []struct {
		status           AgreementStatus
		wantSentinel     error
		wantNotSentinels []error
	}{
		{
			status:           StatusDraft,
			wantSentinel:     ErrSameStatus,
			wantNotSentinels: []error{ErrTerminalStatus, ErrInvalidStatus},
		},
		{
			status:           StatusProposed,
			wantSentinel:     ErrSameStatus,
			wantNotSentinels: []error{ErrTerminalStatus, ErrInvalidStatus},
		},
		{
			status:           StatusActive,
			wantSentinel:     ErrSameStatus,
			wantNotSentinels: []error{ErrTerminalStatus, ErrInvalidStatus},
		},
		{
			status:           StatusExpired,
			wantSentinel:     ErrTerminalStatus,
			wantNotSentinels: []error{ErrSameStatus, ErrInvalidStatus},
		},
		{
			status:           StatusTerminated,
			wantSentinel:     ErrTerminalStatus,
			wantNotSentinels: []error{ErrSameStatus, ErrInvalidStatus},
		},
	}

	for _, tc := range cases {
		t.Run(string(tc.status)+"_to_"+string(tc.status), func(t *testing.T) {
			a := agreementAtStatus(t, tc.status)
			beforeVersions := a.Versions()

			if a.CanTransitionTo(tc.status) {
				t.Fatalf("CanTransitionTo(%q) = true, want false", tc.status)
			}
			err := a.TransitionTo(tc.status)
			if !errors.Is(err, ErrInvalidTransition) || !errors.Is(err, tc.wantSentinel) {
				t.Fatalf("TransitionTo(%q) error = %v, want ErrInvalidTransition + %v", tc.status, err, tc.wantSentinel)
			}
			for _, unwanted := range tc.wantNotSentinels {
				if errors.Is(err, unwanted) {
					t.Fatalf("TransitionTo(%q) error = %v unexpectedly matched %v", tc.status, err, unwanted)
				}
			}
			if a.Status() != tc.status {
				t.Fatalf("repeated TransitionTo(%q) mutated status to %q", tc.status, a.Status())
			}
			assertVersionsUnchanged(t, beforeVersions, a.Versions())
		})
	}
}

func TestAgreementTransitionPreconditionFailuresAtomic(t *testing.T) {
	v1Input := validVersionInput(t)
	v1 := mustNewVersion(t, 1, v1Input)
	v2 := mustNewVersion(t, 2, VersionInput{EffectiveAt: testInstant().Add(24 * time.Hour), Terms: validTerms(t)})
	v3 := mustNewVersion(t, 3, VersionInput{EffectiveAt: testInstant().Add(48 * time.Hour), Terms: validTerms(t)})

	nonUTC := time.Date(2027, time.January, 1, 10, 0, 0, 0, time.FixedZone("IST", 5*3600+1800))
	usdCur, err := money.ParseCurrency("USD")
	if err != nil {
		t.Fatalf("ParseCurrency(USD) error = %v", err)
	}
	dupItemA := mustLineItemWithID(t, "DUP", "item a", 1, "unit", 100, "USD", time.Time{})
	dupItemB := mustLineItemWithID(t, "DUP", "item b", 2, "unit", 200, "USD", time.Time{})

	cases := []struct {
		name   string
		build  func() *Agreement
		target AgreementStatus
	}{
		{
			name:   "nil_receiver",
			build:  func() *Agreement { return nil },
			target: StatusProposed,
		},
		{
			name: "empty_id",
			build: func() *Agreement {
				return &Agreement{
					id:                     "",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v1.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "empty_buyer_org",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v1.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "empty_supplier_org",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v1.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "identical_parties",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "same-org",
					supplierOrganizationID: "same-org",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v1.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "empty_current_status",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 "",
					versions:               []AgreementVersion{v1.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "unknown_current_status",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 AgreementStatus("cancelled"),
					versions:               []AgreementVersion{v1.clone()},
				}
			},
			target: StatusActive,
		},
		{
			name: "empty_versions",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               nil,
				}
			},
			target: StatusProposed,
		},
		{
			name: "version_numbering_starts_at_2",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v2.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "version_numbering_gap_1_3",
			build: func() *Agreement {
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v1.clone(), v3.clone()},
				}
			},
			target: StatusProposed,
		},
		{
			name: "zero_effective_at",
			build: func() *Agreement {
				bad := AgreementVersion{number: 1, terms: validTerms(t)}
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{bad},
				}
			},
			target: StatusProposed,
		},
		{
			name: "non_utc_effective_at",
			build: func() *Agreement {
				bad := AgreementVersion{number: 1, effectiveAt: nonUTC, terms: validTerms(t)}
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{bad},
				}
			},
			target: StatusProposed,
		},
		{
			name: "expires_before_effective",
			build: func() *Agreement {
				bad := AgreementVersion{
					number:      1,
					effectiveAt: testInstant(),
					expiresAt:   testInstant().Add(-time.Second),
					terms:       validTerms(t),
				}
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{bad},
				}
			},
			target: StatusProposed,
		},
		{
			name: "non_utc_expires_at",
			build: func() *Agreement {
				bad := AgreementVersion{
					number:      1,
					effectiveAt: nonUTC.UTC(),
					expiresAt:   nonUTC.Add(time.Hour),
					terms:       validTerms(t),
				}
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{bad},
				}
			},
			target: StatusProposed,
		},
		{
			name: "invalid_terms_blank_acceptance_criteria",
			build: func() *Agreement {
				badTerms := Terms{
					currency:           usdCur,
					lineItems:          []LineItem{dupItemA},
					acceptanceCriteria: "   ",
					paymentTermDays:    30,
				}
				bad := AgreementVersion{number: 1, effectiveAt: testInstant(), terms: badTerms}
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{bad},
				}
			},
			target: StatusProposed,
		},
		{
			name: "invalid_terms_duplicate_line_id",
			build: func() *Agreement {
				badTerms := Terms{
					currency:           usdCur,
					lineItems:          []LineItem{dupItemA, dupItemB},
					acceptanceCriteria: "Pass inspection",
					paymentTermDays:    30,
				}
				bad := AgreementVersion{number: 1, effectiveAt: testInstant(), terms: badTerms}
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{bad},
				}
			},
			target: StatusProposed,
		},
		{
			name: "non_monotonic_effective_at",
			build: func() *Agreement {
				backdated := mustNewVersion(t, 2, VersionInput{
					EffectiveAt: testInstant().Add(-time.Nanosecond),
					Terms:       validTerms(t),
				})
				return &Agreement{
					id:                     "ag-1",
					buyerOrganizationID:    "buyer-1",
					supplierOrganizationID: "supplier-1",
					status:                 StatusDraft,
					versions:               []AgreementVersion{v1.clone(), backdated},
				}
			},
			target: StatusProposed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.build()
			var snapshot Agreement
			if a != nil {
				snapshot = *a
				if a.versions != nil {
					snapshot.versions = make([]AgreementVersion, len(a.versions))
					for i, v := range a.versions {
						snapshot.versions[i] = v.clone()
					}
				}
			}

			if a.CanTransitionTo(tc.target) {
				t.Fatalf("CanTransitionTo(%q) = true, want false", tc.target)
			}
			if allowed := a.AllowedTransitions(); allowed != nil {
				t.Fatalf("AllowedTransitions() = %v, want nil", allowed)
			}
			if err := a.TransitionTo(tc.target); !errors.Is(err, ErrInvalidAgreement) {
				t.Fatalf("TransitionTo(%q) error = %v, want ErrInvalidAgreement", tc.target, err)
			}
			if a != nil && !reflect.DeepEqual(*a, snapshot) {
				t.Fatalf("failed TransitionTo() mutated Agreement:\n got: %+v\nwant: %+v", *a, snapshot)
			}
		})
	}
}

func TestAgreementVersionImmutabilityAcrossLifecycle(t *testing.T) {
	paths := []struct {
		name     string
		terminal AgreementStatus
	}{
		{name: "expire_path", terminal: StatusExpired},
		{name: "terminate_path", terminal: StatusTerminated},
	}

	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			t0 := time.Date(2027, time.January, 1, 9, 0, 0, 0, time.UTC)
			t1 := t0.Add(24 * time.Hour)
			t2 := t0.Add(48 * time.Hour)
			dl1 := t0.Add(7 * 24 * time.Hour)
			dl2 := t1.Add(14 * 24 * time.Hour)

			v1Terms := mustTerms(t, "USD", []LineItem{
				mustLineItemWithID(t, "SKU-1", "Industrial bolts", 100, "box", 1250, "USD", dl1),
				mustLineItemWithID(t, "SKU-2", "Steel plates", 50, "kg", 3400, "USD", time.Time{}),
			}, "Pass incoming QC", 30)
			v2Terms := mustTerms(t, "EUR", []LineItem{
				mustLineItemWithID(t, "SKU-1", "Industrial bolts v2", 120, "box", 1190, "EUR", dl2),
				mustLineItemWithID(t, "SKU-3", "Washers", 500, "unit", 45, "EUR", dl2),
			}, "ISO-9001 certificate required", 45)
			v3Terms := mustTerms(t, "KWD", []LineItem{
				mustLineItemWithID(t, "SKU-9", "Precision bearings", 10, "pallet", 12500, "KWD", dl2.Add(24*time.Hour)),
			}, "Dual inspection sign-off", 60)

			a, err := NewAgreement("ag-life-1", "buyer-org", "supplier-org", VersionInput{
				EffectiveAt: t0,
				ExpiresAt:   t0.Add(365 * 24 * time.Hour),
				Terms:       v1Terms,
			})
			if err != nil {
				t.Fatalf("NewAgreement() error = %v", err)
			}
			if _, err := a.Amend(VersionInput{EffectiveAt: t1, ExpiresAt: t1.Add(365 * 24 * time.Hour), Terms: v2Terms}); err != nil {
				t.Fatalf("Amend(v2) error = %v", err)
			}
			if _, err := a.Amend(VersionInput{EffectiveAt: t2, Terms: v3Terms}); err != nil {
				t.Fatalf("Amend(v3) error = %v", err)
			}

			origID := a.ID()
			origBuyer := a.BuyerOrganizationID()
			origSupplier := a.SupplierOrganizationID()
			origVersions := a.Versions()
			if len(origVersions) != 3 {
				t.Fatalf("expected 3 initial versions, got %d", len(origVersions))
			}

			assertIntact := func() {
				t.Helper()
				if a.ID() != origID || a.BuyerOrganizationID() != origBuyer || a.SupplierOrganizationID() != origSupplier {
					t.Fatalf("agreement identity mutated: got (%q, %q, %q)", a.ID(), a.BuyerOrganizationID(), a.SupplierOrganizationID())
				}
				assertVersionsUnchangedExact(t, origVersions, a.Versions())
			}

			// draft: invalid attempts then draft -> proposed.
			if err := a.TransitionTo(StatusDraft); !errors.Is(err, ErrSameStatus) {
				t.Fatalf("draft->draft err = %v, want ErrSameStatus", err)
			}
			if err := a.TransitionTo(StatusActive); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("draft->active err = %v, want ErrInvalidTransition", err)
			}
			if err := a.TransitionTo(""); !errors.Is(err, ErrInvalidStatus) {
				t.Fatalf("draft->empty err = %v, want ErrInvalidStatus", err)
			}
			assertIntact()

			if err := a.TransitionTo(StatusProposed); err != nil {
				t.Fatalf("draft->proposed err = %v", err)
			}
			assertIntact()

			// proposed: invalid attempts then proposed -> active.
			if err := a.TransitionTo(StatusDraft); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("proposed->draft err = %v, want ErrInvalidTransition", err)
			}
			if err := a.TransitionTo(StatusProposed); !errors.Is(err, ErrSameStatus) {
				t.Fatalf("proposed->proposed err = %v, want ErrSameStatus", err)
			}
			assertIntact()

			if err := a.TransitionTo(StatusActive); err != nil {
				t.Fatalf("proposed->active err = %v", err)
			}
			assertIntact()

			// active: invalid attempts then active -> terminal.
			if err := a.TransitionTo(StatusProposed); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("active->proposed err = %v, want ErrInvalidTransition", err)
			}
			if err := a.TransitionTo(StatusActive); !errors.Is(err, ErrSameStatus) {
				t.Fatalf("active->active err = %v, want ErrSameStatus", err)
			}
			if err := a.TransitionTo("cancelled"); !errors.Is(err, ErrInvalidStatus) {
				t.Fatalf("active->cancelled err = %v, want ErrInvalidStatus", err)
			}
			assertIntact()

			if err := a.TransitionTo(path.terminal); err != nil {
				t.Fatalf("active->%s err = %v", path.terminal, err)
			}
			assertIntact()

			// Post-terminal: reject further transitions and amendments.
			for _, next := range []AgreementStatus{StatusDraft, StatusProposed, StatusActive, StatusExpired, StatusTerminated} {
				if err := a.TransitionTo(next); !errors.Is(err, ErrInvalidTransition) || !errors.Is(err, ErrTerminalStatus) {
					t.Fatalf("%s->%s err = %v, want ErrInvalidTransition + ErrTerminalStatus", path.terminal, next, err)
				}
			}
			if _, err := a.Amend(VersionInput{EffectiveAt: t2.Add(time.Hour), Terms: v1Terms}); !errors.Is(err, ErrAmendmentNotAllowed) {
				t.Fatalf("Amend() in %s err = %v, want ErrAmendmentNotAllowed", path.terminal, err)
			}
			assertIntact()
		})
	}
}

func assertVersionsUnchangedExact(t *testing.T, before, after []AgreementVersion) {
	t.Helper()
	assertVersionsUnchanged(t, before, after)
	for i := range before {
		bv, av := before[i], after[i]
		if bv.EffectiveAt().Location() != av.EffectiveAt().Location() {
			t.Fatalf("version %d EffectiveAt location changed: %v -> %v", i+1, bv.EffectiveAt().Location(), av.EffectiveAt().Location())
		}
		if bv.ExpiresAt().Location() != av.ExpiresAt().Location() {
			t.Fatalf("version %d ExpiresAt location changed: %v -> %v", i+1, bv.ExpiresAt().Location(), av.ExpiresAt().Location())
		}
		bi, ai := bv.Terms().LineItems(), av.Terms().LineItems()
		for j := range bi {
			if bi[j].LineID() != ai[j].LineID() ||
				bi[j].Description() != ai[j].Description() ||
				bi[j].Unit() != ai[j].Unit() ||
				bi[j].Quantity() != ai[j].Quantity() ||
				bi[j].UnitPrice() != ai[j].UnitPrice() ||
				!bi[j].DeliveryDeadline().Equal(ai[j].DeliveryDeadline()) ||
				bi[j].DeliveryDeadline().Location() != ai[j].DeliveryDeadline().Location() {
				t.Fatalf("version %d line item %d mutated:\n before: %+v\n  after: %+v", i+1, j, bi[j], ai[j])
			}
		}
	}
}
