package agreement

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

func TestNewAgreementValidatesParties(t *testing.T) {
	tests := []struct {
		name     string
		id       string
		buyer    string
		supplier string
		wantErr  error
	}{
		{name: "empty ID", id: " ", buyer: "buyer", supplier: "supplier", wantErr: ErrInvalidAgreement},
		{name: "empty buyer", id: "agreement", buyer: " ", supplier: "supplier", wantErr: ErrInvalidParties},
		{name: "empty supplier", id: "agreement", buyer: "buyer", supplier: " ", wantErr: ErrInvalidParties},
		{name: "same organizations", id: "agreement", buyer: " buyer ", supplier: "buyer", wantErr: ErrInvalidParties},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewAgreement(tc.id, tc.buyer, tc.supplier, validVersionInput(t))
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewAgreement() error = %v, want %v", err, tc.wantErr)
			}
		})
	}

	agreement := mustAgreement(t, validVersionInput(t))
	if agreement.ID() != "agreement-1" ||
		agreement.BuyerOrganizationID() != "buyer-1" ||
		agreement.SupplierOrganizationID() != "supplier-1" ||
		agreement.Status() != StatusDraft {
		t.Fatalf("NewAgreement() returned incorrect initial values: %#v", agreement)
	}
}

func TestAgreementTransitionMatrix(t *testing.T) {
	statuses := []AgreementStatus{StatusDraft, StatusProposed, StatusActive, StatusExpired, StatusTerminated}
	validPairs := map[[2]AgreementStatus]bool{
		{StatusDraft, StatusProposed}:    true,
		{StatusProposed, StatusActive}:   true,
		{StatusActive, StatusExpired}:    true,
		{StatusActive, StatusTerminated}: true,
	}

	for _, from := range statuses {
		for _, to := range statuses {
			t.Run(string(from)+"_to_"+string(to), func(t *testing.T) {
				agreement := agreementAtStatus(t, from)
				beforeVersions := agreement.Versions()
				wantAllowed := validPairs[[2]AgreementStatus{from, to}]

				if got := agreement.CanTransitionTo(to); got != wantAllowed {
					t.Fatalf("CanTransitionTo(%q) = %v, want %v", to, got, wantAllowed)
				}

				err := agreement.TransitionTo(to)
				if wantAllowed {
					if err != nil {
						t.Fatalf("TransitionTo(%q) error = %v, want nil", to, err)
					}
					if agreement.Status() != to {
						t.Fatalf("Status() = %q, want %q", agreement.Status(), to)
					}
					assertVersionsUnchanged(t, beforeVersions, agreement.Versions())
					return
				}
				if !errors.Is(err, ErrInvalidTransition) {
					t.Fatalf("TransitionTo(%q) error = %v, want ErrInvalidTransition", to, err)
				}
				if from.IsTerminal() && !errors.Is(err, ErrTerminalStatus) {
					t.Fatalf("TransitionTo(%q) from terminal %q error = %v, want ErrTerminalStatus", to, from, err)
				}
				if !from.IsTerminal() && from == to && !errors.Is(err, ErrSameStatus) {
					t.Fatalf("TransitionTo(%q) repeated status error = %v, want ErrSameStatus", to, err)
				}
				if agreement.Status() != from {
					t.Fatalf("invalid transition changed status to %q, want %q", agreement.Status(), from)
				}
				assertVersionsUnchanged(t, beforeVersions, agreement.Versions())
			})
		}
	}
}

func TestAgreementTransitionGuardsAndHelpers(t *testing.T) {
	// Status helpers.
	for _, s := range []AgreementStatus{StatusDraft, StatusProposed, StatusActive, StatusExpired, StatusTerminated} {
		if !s.IsValid() {
			t.Fatalf("expected %q.IsValid() = true", s)
		}
		wantTerminal := s == StatusExpired || s == StatusTerminated
		if s.IsTerminal() != wantTerminal {
			t.Fatalf("%q.IsTerminal() = %v, want %v", s, s.IsTerminal(), wantTerminal)
		}
	}
	for _, bad := range []AgreementStatus{"", "cancelled", "DRAFT", "unknown"} {
		if bad.IsValid() {
			t.Fatalf("expected %q.IsValid() = false", bad)
		}
		if bad.IsTerminal() {
			t.Fatalf("expected %q.IsTerminal() = false", bad)
		}
	}

	// AllowedTransitions returns exact reachable targets and copies defensively.
	wantAllowed := map[AgreementStatus][]AgreementStatus{
		StatusDraft:      {StatusProposed},
		StatusProposed:   {StatusActive},
		StatusActive:     {StatusExpired, StatusTerminated},
		StatusExpired:    nil,
		StatusTerminated: nil,
	}
	for from, want := range wantAllowed {
		a := agreementAtStatus(t, from)
		got := a.AllowedTransitions()
		if len(got) != len(want) {
			t.Fatalf("%s AllowedTransitions() = %v, want %v", from, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s AllowedTransitions()[%d] = %q, want %q", from, i, got[i], want[i])
			}
		}
		if len(got) > 0 {
			got[0] = StatusTerminated
			if again := a.AllowedTransitions(); again[0] != want[0] {
				t.Fatalf("mutating AllowedTransitions() slice affected subsequent calls: %v", again)
			}
		}
	}

	// Invalid/unknown target status fails with both ErrInvalidTransition and ErrInvalidStatus.
	a := agreementAtStatus(t, StatusDraft)
	beforeVersions := a.Versions()
	for _, bad := range []AgreementStatus{"", "cancelled", "DRAFT"} {
		if a.CanTransitionTo(bad) {
			t.Fatalf("CanTransitionTo(%q) = true, want false", bad)
		}
		err := a.TransitionTo(bad)
		if !errors.Is(err, ErrInvalidTransition) || !errors.Is(err, ErrInvalidStatus) {
			t.Fatalf("TransitionTo(%q) error = %v, want ErrInvalidTransition + ErrInvalidStatus", bad, err)
		}
		if a.Status() != StatusDraft {
			t.Fatalf("invalid target changed status to %q, want draft", a.Status())
		}
		assertVersionsUnchanged(t, beforeVersions, a.Versions())
	}

	// Nil receiver fails closed without panic.
	var nilAgreement *Agreement
	if nilAgreement.CanTransitionTo(StatusProposed) {
		t.Fatal("nil Agreement CanTransitionTo() = true, want false")
	}
	if nilAgreement.AllowedTransitions() != nil {
		t.Fatal("nil Agreement AllowedTransitions() != nil")
	}
	if err := nilAgreement.TransitionTo(StatusProposed); !errors.Is(err, ErrInvalidAgreement) {
		t.Fatalf("nil Agreement TransitionTo() error = %v, want ErrInvalidAgreement", err)
	}

	// Corrupt/invalid aggregate receiver fails with ErrInvalidAgreement and stays unchanged.
	corrupt := &Agreement{id: "a-corrupt", buyerOrganizationID: "b", supplierOrganizationID: "s", status: StatusDraft}
	if corrupt.CanTransitionTo(StatusProposed) {
		t.Fatal("corrupt Agreement CanTransitionTo() = true, want false")
	}
	if corrupt.AllowedTransitions() != nil {
		t.Fatal("corrupt Agreement AllowedTransitions() != nil")
	}
	if err := corrupt.TransitionTo(StatusProposed); !errors.Is(err, ErrInvalidAgreement) {
		t.Fatalf("corrupt Agreement TransitionTo() error = %v, want ErrInvalidAgreement", err)
	}
	if corrupt.status != StatusDraft {
		t.Fatalf("corrupt Agreement status mutated to %q, want draft", corrupt.status)
	}

	// Rehydrate rejects non-monotonic effectiveAt across versions.
	v1 := VersionInput{EffectiveAt: testInstant(), Terms: validTerms(t)}
	v2Backdated := VersionInput{EffectiveAt: testInstant().Add(-time.Second), Terms: validTerms(t)}
	if _, err := Rehydrate("ag-1", "buyer-1", "supplier-1", StatusActive, []VersionInput{v1, v2Backdated}); !errors.Is(err, ErrInvalidVersion) {
		t.Fatalf("Rehydrate() with non-monotonic effectiveAt error = %v, want ErrInvalidVersion", err)
	}
	v2Valid := VersionInput{EffectiveAt: testInstant(), Terms: validTerms(t)}
	if _, err := Rehydrate("ag-1", "buyer-1", "supplier-1", StatusActive, []VersionInput{v1, v2Valid}); err != nil {
		t.Fatalf("Rehydrate() with equal effectiveAt error = %v, want nil", err)
	}

	// Aggregate with out-of-order versions fails valid() precondition on TransitionTo.
	outOfOrder := &Agreement{
		id:                     "ag-order",
		buyerOrganizationID:    "buyer-1",
		supplierOrganizationID: "supplier-1",
		status:                 StatusDraft,
		versions:               []AgreementVersion{mustNewVersion(t, 1, v1), mustNewVersion(t, 2, v2Backdated)},
	}
	if err := outOfOrder.TransitionTo(StatusProposed); !errors.Is(err, ErrInvalidAgreement) {
		t.Fatalf("out-of-order TransitionTo() error = %v, want ErrInvalidAgreement", err)
	}
	if outOfOrder.status != StatusDraft {
		t.Fatalf("out-of-order TransitionTo() mutated status to %q, want draft", outOfOrder.status)
	}
}

func mustNewVersion(t *testing.T, number int64, input VersionInput) AgreementVersion {
	t.Helper()
	v, err := newAgreementVersion(number, input)
	if err != nil {
		t.Fatalf("newAgreementVersion(%d) error = %v", number, err)
	}
	return v
}

func assertVersionsUnchanged(t *testing.T, before, after []AgreementVersion) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatalf("version count changed: before=%d after=%d", len(before), len(after))
	}
	for i := range before {
		bv, av := before[i], after[i]
		if bv.VersionNumber() != av.VersionNumber() ||
			!bv.EffectiveAt().Equal(av.EffectiveAt()) ||
			!bv.ExpiresAt().Equal(av.ExpiresAt()) {
			t.Fatalf("version %d metadata changed: before=%+v after=%+v", i+1, bv, av)
		}
		bt, at := bv.Terms(), av.Terms()
		if bt.Currency() != at.Currency() ||
			bt.AcceptanceCriteria() != at.AcceptanceCriteria() ||
			bt.PaymentTermDays() != at.PaymentTermDays() {
			t.Fatalf("version %d terms changed: before=%+v after=%+v", i+1, bt, at)
		}
		bi, ai := bt.LineItems(), at.LineItems()
		if len(bi) != len(ai) {
			t.Fatalf("version %d line item count changed: before=%d after=%d", i+1, len(bi), len(ai))
		}
		for j := range bi {
			if bi[j] != ai[j] {
				t.Fatalf("version %d line item %d changed: before=%+v after=%+v", i+1, j, bi[j], ai[j])
			}
		}
	}
}

func TestAgreementAmendmentPreservesVersionsAndCopies(t *testing.T) {
	firstItem := mustLineItem(t, "components", 10, 125, "USD", time.Time{})
	firstItems := []LineItem{firstItem}
	firstTerms, err := NewTerms("USD", firstItems, "Meet specified tolerances", 30)
	if err != nil {
		t.Fatalf("NewTerms() error = %v", err)
	}

	secondItem := mustLineItem(t, "components", 12, 150, "USD", time.Time{})
	secondTerms := mustTerms(t, "USD", []LineItem{secondItem}, "Meet updated tolerances", 45)
	agreement := mustAgreement(t, VersionInput{EffectiveAt: testInstant(), Terms: firstTerms})

	firstItems[0] = secondItem
	returnedTermsItems := firstTerms.LineItems()
	returnedTermsItems[0] = secondItem
	if got := firstTerms.LineItems()[0].UnitPrice().Amount(); got != 125 {
		t.Fatalf("NewTerms retained caller-owned slice; original amount = %d, want 125", got)
	}

	newVersion, err := agreement.Amend(VersionInput{
		EffectiveAt: testInstant().Add(24 * time.Hour),
		Terms:       secondTerms,
	})
	if err != nil {
		t.Fatalf("Amend() error = %v", err)
	}
	if newVersion.VersionNumber() != 2 {
		t.Fatalf("Amend() version number = %d, want 2", newVersion.VersionNumber())
	}

	firstVersion, err := agreement.Version(1)
	if err != nil {
		t.Fatalf("Version(1) error = %v", err)
	}
	if got := firstVersion.Terms().LineItems()[0].UnitPrice().Amount(); got != 125 {
		t.Fatalf("first version changed after amendment; amount = %d, want 125", got)
	}
	if got := newVersion.Terms().LineItems()[0].UnitPrice().Amount(); got != 150 {
		t.Fatalf("new version amount = %d, want 150", got)
	}

	returnedVersionItems := newVersion.Terms().LineItems()
	returnedVersionItems[0] = firstItem
	versions := agreement.Versions()
	versions[0] = versions[1]
	current, err := agreement.CurrentVersion()
	if err != nil {
		t.Fatalf("CurrentVersion() error = %v", err)
	}
	if current.VersionNumber() != 2 || current.Terms().LineItems()[0].UnitPrice().Amount() != 150 {
		t.Fatalf("caller mutation changed stored current version: %#v", current)
	}
	if got := agreement.Versions()[0].VersionNumber(); got != 1 {
		t.Fatalf("caller mutation changed stored version sequence; first version = %d", got)
	}

	if _, err := agreement.Amend(VersionInput{EffectiveAt: time.Time{}, Terms: firstTerms}); !errors.Is(err, ErrInvalidVersion) {
		t.Fatalf("Amend() with invalid input error = %v, want ErrInvalidVersion", err)
	}
	if got := len(agreement.Versions()); got != 2 {
		t.Fatalf("failed amendment changed version count to %d, want 2", got)
	}
	if _, err := agreement.Version(3); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("Version(3) error = %v, want ErrVersionNotFound", err)
	}
}

func TestVersionNumbersIncreaseFromOne(t *testing.T) {
	agreement := mustAgreement(t, validVersionInput(t))
	if got := agreement.Versions()[0].VersionNumber(); got != 1 {
		t.Fatalf("initial version = %d, want 1", got)
	}
	for expected := int64(2); expected <= 4; expected++ {
		version, err := agreement.Amend(validVersionInput(t))
		if err != nil {
			t.Fatalf("Amend() error = %v", err)
		}
		if version.VersionNumber() != expected {
			t.Fatalf("Amend() version = %d, want %d", version.VersionNumber(), expected)
		}
	}
	for i, version := range agreement.Versions() {
		if got, want := version.VersionNumber(), int64(i+1); got != want {
			t.Errorf("version at index %d = %d, want %d", i, got, want)
		}
	}
}

func TestTermsAndLineItemValidation(t *testing.T) {
	usdCur, err := money.ParseCurrency("USD")
	if err != nil {
		t.Fatalf("ParseCurrency(USD) error = %v", err)
	}
	usdPrice, err := money.New(math.MaxInt64, usdCur)
	if err != nil {
		t.Fatalf("money.New() error = %v", err)
	}
	if usdPrice.Amount() != math.MaxInt64 || usdPrice.Currency().Code() != "USD" {
		t.Fatalf("money.New() = %#v, want exact int64 amount and USD", usdPrice)
	}

	negPrice, err := money.New(-100, usdCur)
	if err != nil {
		t.Fatalf("money.New(-100) error = %v", err)
	}
	if _, err := NewLineItem("line-1", "item", 1, "unit", negPrice, time.Time{}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewLineItem() with negative unit price error = %v, want ErrInvalidTerms", err)
	}
	if _, err := NewLineItem("line-1", "item", 1, "unit", money.Money{}, time.Time{}); !errors.Is(err, money.ErrInvalidCurrency) {
		t.Fatalf("NewLineItem() with invalid unit-price currency error = %v, want money.ErrInvalidCurrency", err)
	}
	if _, err := NewLineItem(" ", "item", 1, "unit", usdPrice, time.Time{}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewLineItem() with empty lineID error = %v, want ErrInvalidTerms", err)
	}
	if _, err := NewLineItem("line-1", "  ", 1, "unit", usdPrice, time.Time{}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewLineItem() with empty description error = %v, want ErrInvalidTerms", err)
	}
	if _, err := NewLineItem("line-1", "item", 1, "  ", usdPrice, time.Time{}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewLineItem() with empty unit error = %v, want ErrInvalidTerms", err)
	}
	if _, err := NewLineItem("line-1", "item", 0, "unit", usdPrice, time.Time{}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewLineItem() with zero quantity error = %v, want ErrInvalidTerms", err)
	}
	if _, err := NewLineItem("line-1", "item", -1, "unit", usdPrice, time.Time{}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewLineItem() with negative quantity error = %v, want ErrInvalidTerms", err)
	}

	validItem := mustLineItem(t, "item", 1, 100, "USD", time.Time{})
	dupItem := mustLineItemWithID(t, "  LINE-1 ", "item", 2, "kg", 200, "USD", time.Time{})
	sameIDItem := mustLineItemWithID(t, "LINE-1", "other", 1, "kg", 150, "USD", time.Time{})
	tests := []struct {
		name               string
		currencyCode       string
		items              []LineItem
		acceptanceCriteria string
		paymentTermDays    int64
		wantErr            error
	}{
		{name: "invalid currency", currencyCode: "usd", items: []LineItem{validItem}, acceptanceCriteria: "accepted", wantErr: money.ErrInvalidCurrency},
		{name: "unsupported currency ZZZ", currencyCode: "ZZZ", items: []LineItem{validItem}, acceptanceCriteria: "accepted", wantErr: money.ErrInvalidCurrency},
		{name: "no items", currencyCode: "USD", acceptanceCriteria: "accepted", wantErr: ErrInvalidTerms},
		{name: "blank acceptance criteria", currencyCode: "USD", items: []LineItem{validItem}, acceptanceCriteria: " ", wantErr: ErrInvalidTerms},
		{name: "negative payment days", currencyCode: "USD", items: []LineItem{validItem}, acceptanceCriteria: "accepted", paymentTermDays: -1, wantErr: ErrInvalidTerms},
		{name: "currency mismatch", currencyCode: "EUR", items: []LineItem{validItem}, acceptanceCriteria: "accepted", wantErr: ErrInvalidTerms},
		{name: "zero-value item", currencyCode: "USD", items: []LineItem{{}}, acceptanceCriteria: "accepted", wantErr: ErrInvalidTerms},
		{name: "duplicate lineID after trim", currencyCode: "USD", items: []LineItem{dupItem, sameIDItem}, acceptanceCriteria: "accepted", wantErr: ErrDuplicateLineItemID},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewTerms(tc.currencyCode, tc.items, tc.acceptanceCriteria, tc.paymentTermDays)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("NewTerms() error = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestAgreementCrossExponentCurrenciesAndJSONRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		code   string
		amount int64
		want   string
	}{
		{code: "JPY", amount: 1500, want: "1500"},
		{code: "USD", amount: 1500, want: "15.00"},
		{code: "KWD", amount: 1500, want: "1.500"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			item := mustLineItem(t, "widget", 2, tc.amount, tc.code, time.Time{})
			terms := mustTerms(t, tc.code, []LineItem{item}, "ok", 15)
			if terms.CurrencyCode() != tc.code || terms.Currency().Code() != tc.code {
				t.Fatalf("Currency = %s, want %s", terms.CurrencyCode(), tc.code)
			}
			encoded, err := json.Marshal(item.UnitPrice())
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			var decoded money.Money
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatalf("Unmarshal() error = %v", err)
			}
			if decoded != item.UnitPrice() || decoded.String() != tc.want {
				t.Fatalf("round-trip = %v (%s), want %v (%s)", decoded, decoded.String(), item.UnitPrice(), tc.want)
			}
		})
	}
}

func TestVersionValidatesDateRangeAndNormalizesUTC(t *testing.T) {
	offset := time.FixedZone("UTC+0530", 5*60*60+30*60)
	effective := time.Date(2027, time.January, 1, 10, 0, 0, 0, offset)
	expires := time.Date(2027, time.January, 2, 10, 0, 0, 0, offset)
	input := VersionInput{
		EffectiveAt: effective,
		ExpiresAt:   expires,
		Terms:       validTerms(t),
	}
	agreement := mustAgreement(t, input)
	version, err := agreement.CurrentVersion()
	if err != nil {
		t.Fatalf("CurrentVersion() error = %v", err)
	}
	if version.EffectiveAt().Location() != time.UTC || !version.EffectiveAt().Equal(effective) {
		t.Fatalf("effective time = %v (%v), want normalized UTC equivalent of %v", version.EffectiveAt(), version.EffectiveAt().Location(), effective)
	}
	if version.ExpiresAt().Location() != time.UTC || !version.ExpiresAt().Equal(expires) {
		t.Fatalf("expiration time = %v (%v), want normalized UTC equivalent of %v", version.ExpiresAt(), version.ExpiresAt().Location(), expires)
	}

	if _, err := NewAgreement("agreement", "buyer", "supplier", VersionInput{
		EffectiveAt: effective,
		ExpiresAt:   effective.Add(-time.Nanosecond),
		Terms:       validTerms(t),
	}); !errors.Is(err, ErrInvalidVersion) {
		t.Fatalf("NewAgreement() with reversed range error = %v, want ErrInvalidVersion", err)
	}
	if _, err := NewAgreement("agreement", "buyer", "supplier", VersionInput{
		ExpiresAt: expires,
		Terms:     validTerms(t),
	}); !errors.Is(err, ErrInvalidVersion) {
		t.Fatalf("NewAgreement() with zero effective time error = %v, want ErrInvalidVersion", err)
	}
	if _, err := NewAgreement("agreement", "buyer", "supplier", VersionInput{
		EffectiveAt: effective,
	}); !errors.Is(err, ErrInvalidTerms) {
		t.Fatalf("NewAgreement() with missing terms error = %v, want ErrInvalidTerms", err)
	}
	if _, err := NewAgreement("agreement", "buyer", "supplier", VersionInput{
		EffectiveAt: effective,
		ExpiresAt:   effective,
		Terms:       validTerms(t),
	}); err != nil {
		t.Fatalf("NewAgreement() with equal effective and expiration times error = %v, want nil", err)
	}
}

func TestLineItemDeliveryDeadlineNormalizesUTC(t *testing.T) {
	offset := time.FixedZone("UTC-0400", -4*60*60)
	deadline := time.Date(2027, time.March, 4, 12, 0, 0, 0, offset)
	item := mustLineItem(t, "item", 1, 100, "USD", deadline)
	if item.DeliveryDeadline().Location() != time.UTC || !item.DeliveryDeadline().Equal(deadline) {
		t.Fatalf("delivery deadline = %v (%v), want normalized UTC equivalent of %v", item.DeliveryDeadline(), item.DeliveryDeadline().Location(), deadline)
	}
}

func agreementAtStatus(t *testing.T, status AgreementStatus) *Agreement {
	t.Helper()
	agreement := mustAgreement(t, validVersionInput(t))
	transitions := map[AgreementStatus][]AgreementStatus{
		StatusDraft:      {},
		StatusProposed:   {StatusProposed},
		StatusActive:     {StatusProposed, StatusActive},
		StatusExpired:    {StatusProposed, StatusActive, StatusExpired},
		StatusTerminated: {StatusProposed, StatusActive, StatusTerminated},
	}
	for _, next := range transitions[status] {
		if err := agreement.TransitionTo(next); err != nil {
			t.Fatalf("TransitionTo(%q) error = %v", next, err)
		}
	}
	return agreement
}

func mustAgreement(t *testing.T, input VersionInput) *Agreement {
	t.Helper()
	agreement, err := NewAgreement(" agreement-1 ", " buyer-1 ", " supplier-1 ", input)
	if err != nil {
		t.Fatalf("NewAgreement() error = %v", err)
	}
	return agreement
}

func validVersionInput(t *testing.T) VersionInput {
	t.Helper()
	return VersionInput{EffectiveAt: testInstant(), Terms: validTerms(t)}
}

func validTerms(t *testing.T) Terms {
	t.Helper()
	return mustTerms(t, "USD", []LineItem{mustLineItem(t, "components", 10, 125, "USD", time.Time{})}, "Meet specifications", 30)
}

func mustTerms(t *testing.T, currencyCode string, items []LineItem, acceptanceCriteria string, paymentTermDays int64) Terms {
	t.Helper()
	terms, err := NewTerms(currencyCode, items, acceptanceCriteria, paymentTermDays)
	if err != nil {
		t.Fatalf("NewTerms() error = %v", err)
	}
	return terms
}

func TestLineItemByIDAndTrimming(t *testing.T) {
	item := mustLineItemWithID(t, "  SKU-42  ", "Steel bolts", 25, "  box  ", 500, "USD", time.Time{})
	if item.LineID() != "SKU-42" || item.Unit() != "box" {
		t.Fatalf("expected trimmed lineID/unit, got %q/%q", item.LineID(), item.Unit())
	}

	terms := mustTerms(t, "USD", []LineItem{item}, "Pass QC", 30)
	got, ok := terms.LineItemByID(" SKU-42 ")
	if !ok || got.LineID() != "SKU-42" || got.Unit() != "box" {
		t.Fatalf("LineItemByID() = (%+v, %v), want SKU-42", got, ok)
	}
	got.description = "mutated copy"
	again, ok := terms.LineItemByID("SKU-42")
	if !ok || again.Description() != "Steel bolts" {
		t.Fatalf("mutating lookup copy altered Terms: %+v", again)
	}
	if _, ok := terms.LineItemByID("missing"); ok {
		t.Fatalf("expected missing lineID lookup to return false")
	}
	if _, ok := terms.LineItemByID("   "); ok {
		t.Fatalf("expected blank lineID lookup to return false")
	}
}

func TestAmendLifecycleGuardsAndEffectiveOrder(t *testing.T) {
	for _, status := range []AgreementStatus{StatusDraft, StatusProposed, StatusActive} {
		t.Run("allowed_in_"+string(status), func(t *testing.T) {
			a := agreementAtStatus(t, status)
			v, err := a.Amend(VersionInput{
				EffectiveAt: testInstant(), // equal instant is allowed
				Terms:       validTerms(t),
			})
			if err != nil {
				t.Fatalf("Amend() in %s error = %v, want nil", status, err)
			}
			if v.VersionNumber() != 2 {
				t.Fatalf("version = %d, want 2", v.VersionNumber())
			}
		})
	}

	for _, status := range []AgreementStatus{StatusExpired, StatusTerminated} {
		t.Run("rejected_in_"+string(status), func(t *testing.T) {
			a := agreementAtStatus(t, status)
			if _, err := a.Amend(validVersionInput(t)); !errors.Is(err, ErrAmendmentNotAllowed) {
				t.Fatalf("Amend() in %s error = %v, want ErrAmendmentNotAllowed", status, err)
			}
			if len(a.Versions()) != 1 {
				t.Fatalf("failed Amend() changed Versions() length to %d, want 1", len(a.Versions()))
			}
		})
	}

	t.Run("backdated_effective_time_rejected", func(t *testing.T) {
		a := agreementAtStatus(t, StatusActive)
		_, err := a.Amend(VersionInput{
			EffectiveAt: testInstant().Add(-time.Nanosecond),
			Terms:       validTerms(t),
		})
		if !errors.Is(err, ErrInvalidVersion) {
			t.Fatalf("backdated Amend() error = %v, want ErrInvalidVersion", err)
		}
		if len(a.Versions()) != 1 {
			t.Fatalf("backdated Amend() changed Versions() length to %d, want 1", len(a.Versions()))
		}
	})
}

func mustLineItem(t *testing.T, description string, quantity, amountMinor int64, currencyCode string, deadline time.Time) LineItem {
	t.Helper()
	return mustLineItemWithID(t, "line-1", description, quantity, "unit", amountMinor, currencyCode, deadline)
}

func mustLineItemWithID(t *testing.T, lineID, description string, quantity int64, unit string, amountMinor int64, currencyCode string, deadline time.Time) LineItem {
	t.Helper()
	currency, err := money.ParseCurrency(currencyCode)
	if err != nil {
		t.Fatalf("ParseCurrency(%q) error = %v", currencyCode, err)
	}
	price, err := money.New(amountMinor, currency)
	if err != nil {
		t.Fatalf("money.New() error = %v", err)
	}
	item, err := NewLineItem(lineID, description, quantity, unit, price, deadline)
	if err != nil {
		t.Fatalf("NewLineItem() error = %v", err)
	}
	return item
}

func testInstant() time.Time {
	return time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
}
