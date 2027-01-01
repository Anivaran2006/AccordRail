package agreement

import (
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

const (
	goldenCanonicalJSON = `{"format":"accordrail-agreement-version-v1","version_number":"1","effective_at":"2027-01-01T12:00:00Z","expires_at":"2027-12-31T23:59:59.123456789Z","currency_code":"USD","acceptance_criteria":"Meet ISO-9001 tolerances & pass QA <7d>","payment_term_days":"30","line_items":[{"line_id":"line-1","description":"Widget — café grade","quantity":"100","unit":"unit","amount_minor":"9223372036854775807","currency_code":"USD","delivery_deadline":"2027-02-01T09:30:00Z"},{"line_id":"line-2","description":"Packaging & palletizing","quantity":"2","unit":"pallet","amount_minor":"1500","currency_code":"USD","delivery_deadline":null}]}`
	goldenDigestHex     = "423eb1536923576898bf8f54d7f44f08e225e6a8b4436142712ed8a74ccccdbd"
)

func goldenAgreementVersion(t *testing.T) AgreementVersion {
	t.Helper()
	item1 := mustLineItemWithID(
		t,
		"line-1",
		"Widget — café grade",
		100,
		"unit",
		math.MaxInt64,
		"USD",
		time.Date(2027, time.February, 1, 9, 30, 0, 0, time.UTC),
	)
	item2 := mustLineItemWithID(t, "line-2", "Packaging & palletizing", 2, "pallet", 1500, "USD", time.Time{})
	terms := mustTerms(t, "USD", []LineItem{item1, item2}, "Meet ISO-9001 tolerances & pass QA <7d>", 30)
	agreement := mustAgreement(t, VersionInput{
		EffectiveAt: time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC),
		ExpiresAt:   time.Date(2027, time.December, 31, 23, 59, 59, 123456789, time.UTC),
		Terms:       terms,
	})
	version, err := agreement.CurrentVersion()
	if err != nil {
		t.Fatalf("CurrentVersion() error = %v", err)
	}
	return version
}

func TestCanonicalBytesAndGoldenDigest(t *testing.T) {
	version := goldenAgreementVersion(t)

	canonical, err := version.CanonicalBytes()
	if err != nil {
		t.Fatalf("CanonicalBytes() error = %v", err)
	}
	if string(canonical) != goldenCanonicalJSON {
		t.Fatalf("CanonicalBytes() mismatch\ngot:  %s\nwant: %s", string(canonical), goldenCanonicalJSON)
	}

	digest := version.Digest()
	if digest.Format() != DigestFormatV1 {
		t.Fatalf("Digest().Format() = %q, want %q", digest.Format(), DigestFormatV1)
	}
	if digest.Algorithm() != DigestAlgorithmSHA256 {
		t.Fatalf("Digest().Algorithm() = %q, want %q", digest.Algorithm(), DigestAlgorithmSHA256)
	}
	if digest.Hex() != goldenDigestHex {
		t.Fatalf("Digest().Hex() = %q, want %q", digest.Hex(), goldenDigestHex)
	}
	wantFormatted := DigestFormatV1 + ":" + DigestAlgorithmSHA256 + ":" + goldenDigestHex
	if digest.String() != wantFormatted {
		t.Fatalf("Digest().String() = %q, want %q", digest.String(), wantFormatted)
	}
	if err := version.VerifyIntegrity(); err != nil {
		t.Fatalf("VerifyIntegrity() error = %v, want nil", err)
	}
}

func TestDigestEquivalentAcrossTimezonesAndJSONFieldOrder(t *testing.T) {
	utcEffective := time.Date(2027, time.January, 1, 12, 0, 0, 0, time.UTC)
	utcExpires := time.Date(2027, time.January, 31, 18, 0, 0, 0, time.UTC)
	utcDeadline := time.Date(2027, time.January, 15, 9, 0, 0, 0, time.UTC)

	ist := time.FixedZone("IST", 5*60*60+30*60)
	est := time.FixedZone("EST", -5*60*60)

	v1 := mustAgreement(t, VersionInput{
		EffectiveAt: utcEffective,
		ExpiresAt:   utcExpires,
		Terms: mustTerms(t, "USD", []LineItem{
			mustLineItem(t, "components", 5, 250, "USD", utcDeadline),
		}, "Pass inspection", 30),
	}).Versions()[0]

	v2 := mustAgreement(t, VersionInput{
		EffectiveAt: utcEffective.In(ist),
		ExpiresAt:   utcExpires.In(est),
		Terms: mustTerms(t, "USD", []LineItem{
			mustLineItem(t, "components", 5, 250, "USD", utcDeadline.In(ist)),
		}, "Pass inspection", 30),
	}).Versions()[0]

	if !v1.Digest().Equal(v2.Digest()) {
		t.Fatalf("equivalent instants in different timezones produced different digests: %s vs %s", v1.Digest(), v2.Digest())
	}

	// Decoding JSON inputs with different key orders into structured terms yields the same digest.
	type rawPayload struct {
		CurrencyCode       string `json:"currency_code"`
		AcceptanceCriteria string `json:"acceptance_criteria"`
		PaymentTermDays    int64  `json:"payment_term_days"`
		Description        string `json:"description"`
		Quantity           int64  `json:"quantity"`
		AmountMinor        int64  `json:"amount_minor"`
	}
	var a, b rawPayload
	if err := json.Unmarshal([]byte(`{"currency_code":"USD","acceptance_criteria":"Pass inspection","payment_term_days":30,"description":"components","quantity":5,"amount_minor":250}`), &a); err != nil {
		t.Fatalf("unmarshal a: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"amount_minor":250,"quantity":5,"description":"components","payment_term_days":30,"acceptance_criteria":"Pass inspection","currency_code":"USD"}`), &b); err != nil {
		t.Fatalf("unmarshal b: %v", err)
	}
	build := func(r rawPayload) AgreementVersion {
		return mustAgreement(t, VersionInput{
			EffectiveAt: utcEffective,
			ExpiresAt:   utcExpires,
			Terms: mustTerms(t, r.CurrencyCode, []LineItem{
				mustLineItem(t, r.Description, r.Quantity, r.AmountMinor, r.CurrencyCode, utcDeadline),
			}, r.AcceptanceCriteria, r.PaymentTermDays),
		}).Versions()[0]
	}
	if !build(a).Digest().Equal(build(b).Digest()) {
		t.Fatalf("differently ordered JSON inputs produced different digests")
	}
}

func TestDigestChangesOnEveryMaterialTermMutation(t *testing.T) {
	base := goldenAgreementVersion(t)
	baseDigest := base.Digest()

	makeVersion := func(effective, expires time.Time, currency string, items []LineItem, criteria string, days int64) AgreementVersion {
		return mustAgreement(t, VersionInput{
			EffectiveAt: effective,
			ExpiresAt:   expires,
			Terms:       mustTerms(t, currency, items, criteria, days),
		}).Versions()[0]
	}

	eff := base.EffectiveAt()
	exp := base.ExpiresAt()
	baseItems := base.Terms().LineItems()
	item1 := baseItems[0]
	item2 := baseItems[1]

	// Version number change via Amend.
	amendedAgreement := mustAgreement(t, VersionInput{
		EffectiveAt: eff,
		ExpiresAt:   exp,
		Terms:       base.Terms(),
	})
	v2, err := amendedAgreement.Amend(VersionInput{
		EffectiveAt: eff,
		ExpiresAt:   exp,
		Terms:       base.Terms(),
	})
	if err != nil {
		t.Fatalf("Amend() error = %v", err)
	}
	if baseDigest.Equal(v2.Digest()) {
		t.Fatalf("changing version number did not alter digest")
	}
	v1, err := amendedAgreement.Version(1)
	if err != nil {
		t.Fatalf("Version(1) error = %v", err)
	}
	if !v1.Digest().Equal(baseDigest) {
		t.Fatalf("amendment altered prior version digest")
	}

	mutations := []struct {
		name string
		v    AgreementVersion
	}{
		{
			name: "effective timestamp",
			v:    makeVersion(eff.Add(time.Nanosecond), exp, "USD", baseItems, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "expiration cleared",
			v:    makeVersion(eff, time.Time{}, "USD", baseItems, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "expiration changed",
			v:    makeVersion(eff, exp.Add(time.Second), "USD", baseItems, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "currency changed",
			v: makeVersion(eff, exp, "EUR", []LineItem{
				mustLineItemWithID(t, item1.LineID(), item1.Description(), item1.Quantity(), item1.Unit(), item1.UnitPrice().Amount(), "EUR", item1.DeliveryDeadline()),
				mustLineItemWithID(t, item2.LineID(), item2.Description(), item2.Quantity(), item2.Unit(), item2.UnitPrice().Amount(), "EUR", item2.DeliveryDeadline()),
			}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "acceptance criteria changed",
			v:    makeVersion(eff, exp, "USD", baseItems, "Meet ISO-9001 tolerances & pass QA <14d>", 30),
		},
		{
			name: "payment term days changed",
			v:    makeVersion(eff, exp, "USD", baseItems, base.Terms().AcceptanceCriteria(), 31),
		},
		{
			name: "line item order swapped",
			v:    makeVersion(eff, exp, "USD", []LineItem{item2, item1}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "line item ID changed",
			v: makeVersion(eff, exp, "USD", []LineItem{
				mustLineItemWithID(t, "line-1b", item1.Description(), item1.Quantity(), item1.Unit(), item1.UnitPrice().Amount(), "USD", item1.DeliveryDeadline()),
				item2,
			}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "line item unit changed",
			v: makeVersion(eff, exp, "USD", []LineItem{
				mustLineItemWithID(t, item1.LineID(), item1.Description(), item1.Quantity(), "box", item1.UnitPrice().Amount(), "USD", item1.DeliveryDeadline()),
				item2,
			}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "line item description changed",
			v: makeVersion(eff, exp, "USD", []LineItem{
				mustLineItemWithID(t, item1.LineID(), "Widget — cafe grade", item1.Quantity(), item1.Unit(), item1.UnitPrice().Amount(), "USD", item1.DeliveryDeadline()),
				item2,
			}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "line item quantity changed",
			v: makeVersion(eff, exp, "USD", []LineItem{
				mustLineItemWithID(t, item1.LineID(), item1.Description(), item1.Quantity()+1, item1.Unit(), item1.UnitPrice().Amount(), "USD", item1.DeliveryDeadline()),
				item2,
			}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "line item amount minor changed",
			v: makeVersion(eff, exp, "USD", []LineItem{
				mustLineItemWithID(t, item1.LineID(), item1.Description(), item1.Quantity(), item1.Unit(), math.MaxInt64-1, "USD", item1.DeliveryDeadline()),
				item2,
			}, base.Terms().AcceptanceCriteria(), 30),
		},
		{
			name: "line item delivery deadline set",
			v: makeVersion(eff, exp, "USD", []LineItem{
				item1,
				mustLineItemWithID(t, item2.LineID(), item2.Description(), item2.Quantity(), item2.Unit(), item2.UnitPrice().Amount(), "USD", eff),
			}, base.Terms().AcceptanceCriteria(), 30),
		},
	}

	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			if baseDigest.Equal(tc.v.Digest()) {
				t.Fatalf("mutation %q produced identical digest %s", tc.name, baseDigest)
			}
		})
	}
}

func TestDigestMonetaryEdgeCases(t *testing.T) {
	// Unit prices are non-negative under unified money.Money rules (#103).
	amounts := []int64{0, 1, 1500, math.MaxInt64 - 1, math.MaxInt64}
	seen := make(map[string]int64, len(amounts))
	for _, amount := range amounts {
		v := mustAgreement(t, VersionInput{
			EffectiveAt: testInstant(),
			Terms: mustTerms(t, "USD", []LineItem{
				mustLineItem(t, "adjustment", 1, amount, "USD", time.Time{}),
			}, "Verified adjustment", 0),
		}).Versions()[0]

		key := v.Digest().String()
		if prev, exists := seen[key]; exists {
			t.Fatalf("amount %d collided with %d on digest %s", amount, prev, key)
		}
		seen[key] = amount
	}
}

func TestParseAndVerifyDigestRejectsTamperingWithoutLeakingTerms(t *testing.T) {
	version := goldenAgreementVersion(t)

	parsed, err := ParseVersionDigest(version.Digest().String())
	if err != nil {
		t.Fatalf("ParseVersionDigest() error = %v", err)
	}
	if err := version.VerifyDigest(parsed); err != nil {
		t.Fatalf("VerifyDigest(parsed) error = %v", err)
	}

	invalidDigests := []string{
		"",
		"not-a-digest",
		"accordrail-agreement-version-v2:sha256:" + goldenDigestHex,
		DigestFormatV1 + ":sha512:" + goldenDigestHex,
		DigestFormatV1 + ":sha256:" + strings.ToUpper(goldenDigestHex),
		DigestFormatV1 + ":sha256:abcd",
		DigestFormatV1 + ":sha256:" + strings.Repeat("z", 64),
	}
	for _, raw := range invalidDigests {
		if _, err := ParseVersionDigest(raw); !errors.Is(err, ErrInvalidDigest) {
			t.Fatalf("ParseVersionDigest(%q) error = %v, want ErrInvalidDigest", raw, err)
		}
	}

	// Simulate tampered persisted terms without updating the stored digest.
	tampered := version
	tampered.terms = mustTerms(t, "USD", version.Terms().LineItems(), "SECRET-TAMPERED-CLAUSE", 99)
	err = tampered.VerifyIntegrity()
	if !errors.Is(err, ErrDigestMismatch) {
		t.Fatalf("VerifyIntegrity() on tampered version error = %v, want ErrDigestMismatch", err)
	}
	if strings.Contains(err.Error(), "SECRET-TAMPERED-CLAUSE") || strings.Contains(err.Error(), "ISO-9001") {
		t.Fatalf("VerifyIntegrity() leaked commercial terms in error: %v", err)
	}

	var emptyDigest VersionDigest
	if err := version.VerifyDigest(emptyDigest); !errors.Is(err, ErrInvalidDigest) {
		t.Fatalf("VerifyDigest(empty) error = %v, want ErrInvalidDigest", err)
	}
}
