package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
	"github.com/Raizeo/AccordRail/internal/reconciliation"
)

func testAmount(minor int64, code string) money.Money {
	currency, err := money.ParseCurrency(code)
	if err != nil {
		panic(err)
	}
	value, err := money.New(minor, currency)
	if err != nil {
		panic(err)
	}
	return value
}

func baseInput() reconciliation.ReconciliationInput {
	usd := func(m int64) money.Money { return testAmount(m, "USD") }
	return reconciliation.ReconciliationInput{
		TransactionID:      "txn-1",
		AgreementVersionID: "agr-1-v2",
		InvoiceID:          "inv-1",
		RuleSetVersion:     reconciliation.RuleSetV1,
		EvaluatedAt:        time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC),
		Unit:               "components",
		ContractedQuantity: 10_000,
		ContractUnitPrice:  usd(250),
		DeliveredQuantity:  10_000,
		AcceptedQuantity:   10_000,
		InvoicedQuantity:   10_000,
		InvoicedUnitPrice:  usd(250),
		InvoicedSubtotal:   usd(2_500_000),
		InvoicedTax:        usd(250_000),
		InvoicedTotal:      usd(2_750_000),
	}
}

func baseSubmission() Submission {
	org := "11111111-1111-1111-1111-111111111111"
	return Submission{
		OrganizationID: &org,
		IdempotencyKey: "idem-001",
		InitiatedBy:    "user-1",
		Input:          baseInput(),
	}
}

func TestFingerprintIsDeterministicAcrossNormalization(t *testing.T) {
	org := "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	s1 := baseSubmission()
	s1.OrganizationID = &org
	fp1, err := FingerprintSubmission(s1)
	if err != nil {
		t.Fatalf("FingerprintSubmission(s1) error = %v", err)
	}
	if len(fp1) != 64 {
		t.Fatalf("fingerprint len = %d, want 64 hex chars", len(fp1))
	}

	s2 := baseSubmission()
	upperOrg := "  AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE  "
	s2.OrganizationID = &upperOrg
	s2.Operation = "  " + DefaultOperation + "  "
	s2.IdempotencyKey = "  idem-001  "
	s2.InitiatedBy = "different-actor-same-org"
	s2.Input.TransactionID = " txn-1 "
	s2.Input.AgreementVersionID = " agr-1-v2 "
	s2.Input.InvoiceID = " inv-1 "
	s2.Input.RuleSetVersion = " v1 "
	s2.Input.Unit = " components "
	// Different zone name (GMT vs UTC) + monotonic reading must yield identical digest.
	s2.Input.EvaluatedAt = s1.Input.EvaluatedAt.In(time.FixedZone("GMT", 0))

	fp2, err := FingerprintSubmission(s2)
	if err != nil {
		t.Fatalf("FingerprintSubmission(s2) error = %v", err)
	}
	if fp1 != fp2 {
		t.Fatalf("equivalent normalized submissions produced different fingerprints: %s vs %s", fp1, fp2)
	}

	norm2, err := NormalizeSubmission(s2)
	if err != nil {
		t.Fatalf("NormalizeSubmission(s2) error = %v", err)
	}
	if *norm2.OrganizationID != org || norm2.Operation != DefaultOperation || norm2.IdempotencyKey != "idem-001" {
		t.Fatalf("unexpected normalized metadata: org=%q op=%q key=%q", *norm2.OrganizationID, norm2.Operation, norm2.IdempotencyKey)
	}
	if norm2.Input.TransactionID != "txn-1" || norm2.Input.AgreementVersionID != "agr-1-v2" || norm2.Input.InvoiceID != "inv-1" || norm2.Input.RuleSetVersion != "v1" || norm2.Input.Unit != "components" {
		t.Fatalf("unexpected normalized input: %+v", norm2.Input)
	}
}

func TestFingerprintChangesOnAnySemanticDifference(t *testing.T) {
	base := baseSubmission()
	baseFP, err := FingerprintSubmission(base)
	if err != nil {
		t.Fatalf("FingerprintSubmission(base) error = %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Submission)
	}{
		{"nil org", func(s *Submission) { s.OrganizationID = nil }},
		{"different org", func(s *Submission) { o := "22222222-2222-2222-2222-222222222222"; s.OrganizationID = &o }},
		{"different operation", func(s *Submission) { s.Operation = "reconciliation.run.rerun" }},
		{"different rule_set_version", func(s *Submission) { s.Input.RuleSetVersion = "v2" }},
		{"different quantity", func(s *Submission) { s.Input.DeliveredQuantity = 9_999 }},
		{"different minor unit price", func(s *Submission) { s.Input.InvoicedUnitPrice = testAmount(251, "USD") }},
		{"different currency", func(s *Submission) { s.Input.InvoicedSubtotal = testAmount(s.Input.InvoicedSubtotal.Amount(), "EUR") }},
		{"different timestamp", func(s *Submission) { s.Input.EvaluatedAt = s.Input.EvaluatedAt.Add(time.Second) }},
		{"different invoice id", func(s *Submission) { s.Input.InvoiceID = "inv-2" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := baseSubmission()
			tc.mutate(&s)
			fp, err := FingerprintSubmission(s)
			if err != nil {
				t.Fatalf("FingerprintSubmission() error = %v", err)
			}
			if fp == baseFP {
				t.Fatalf("expected distinct fingerprint for %s", tc.name)
			}
		})
	}
}

func TestNormalizeSubmissionRejectsInvalidInputs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Submission)
	}{
		{"empty idempotency key", func(s *Submission) { s.IdempotencyKey = "  " }},
		{"empty initiator", func(s *Submission) { s.InitiatedBy = "  " }},
		{"empty org pointer", func(s *Submission) { empty := "  "; s.OrganizationID = &empty }},
		{"invalid org uuid", func(s *Submission) { bad := "not-a-uuid"; s.OrganizationID = &bad }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := baseSubmission()
			tc.mutate(&s)
			if _, err := NormalizeSubmission(s); !errors.Is(err, ErrInvalidSubmission) {
				t.Fatalf("NormalizeSubmission() error = %v, want ErrInvalidSubmission", err)
			}
		})
	}

	fpTests := []struct {
		name   string
		mutate func(*Submission)
	}{
		{"missing rule_set_version", func(s *Submission) { s.Input.RuleSetVersion = "  " }},
		{"zero evaluated_at", func(s *Submission) { s.Input.EvaluatedAt = time.Time{} }},
		{"non-UTC evaluated_at", func(s *Submission) { s.Input.EvaluatedAt = s.Input.EvaluatedAt.In(time.FixedZone("IST", 19_800)) }},
	}
	for _, tc := range fpTests {
		t.Run(tc.name, func(t *testing.T) {
			s := baseSubmission()
			tc.mutate(&s)
			if _, err := FingerprintSubmission(s); !errors.Is(err, ErrInvalidSubmission) {
				t.Fatalf("FingerprintSubmission() error = %v, want ErrInvalidSubmission", err)
			}
		})
	}
}
