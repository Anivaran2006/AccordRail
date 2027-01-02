package agreement

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// DigestFormatV1 identifies the v1 canonical JSON encoding for AgreementVersion.
	//
	// Canonicalization contract (v1):
	//   - Fixed ordered struct fields (no maps), UTF-8 preserved, HTML escaping disabled,
	//     no trailing newline, and explicit nulls for unset optional timestamps.
	//   - Timestamps are normalized to UTC and formatted with time.RFC3339Nano.
	//   - Integer fields (version_number, quantity, amount_minor, payment_term_days)
	//     are encoded as exact base-10 decimal strings to avoid float64 rounding in
	//     external JSON parsers.
	//   - Line items preserve their declared slice order as part of version identity.
	//   - String values retain their stored UTF-8 code points (no silent Unicode
	//     normalization beyond the constructor's TrimSpace rules).
	//   - The digest covers the self-contained AgreementVersion snapshot itself
	//     (not agreementID).
	//
	// Security note: A SHA-256 content digest detects accidental or unauthorized
	// modification of terms (integrity verification). It is NOT a digital signature,
	// proof of authorship, or non-repudiation mechanism.
	DigestFormatV1 = "accordrail-agreement-version-v1"

	// DigestAlgorithmSHA256 identifies SHA-256 digest computation.
	DigestAlgorithmSHA256 = "sha256"
)

var (
	// ErrInvalidDigest indicates a missing, malformed, or unsupported version digest.
	ErrInvalidDigest = errors.New("invalid agreement version digest")
	// ErrDigestMismatch indicates that a version's canonical content no longer matches its digest.
	ErrDigestMismatch = errors.New("agreement version digest mismatch")
)

// VersionDigest binds a canonical format identifier, hash algorithm, and lowercase
// hex SHA-256 digest for an AgreementVersion snapshot.
type VersionDigest struct {
	format    string
	algorithm string
	hex       string
}

// Format returns the canonical encoding format identifier (for example, DigestFormatV1).
func (d VersionDigest) Format() string {
	return d.format
}

// Algorithm returns the digest algorithm identifier (for example, DigestAlgorithmSHA256).
func (d VersionDigest) Algorithm() string {
	return d.algorithm
}

// Hex returns the lowercase hexadecimal digest value.
func (d VersionDigest) Hex() string {
	return d.hex
}

// IsZero reports whether the digest is empty.
func (d VersionDigest) IsZero() bool {
	return d.format == "" && d.algorithm == "" && d.hex == ""
}

// String formats the digest unambiguously as "<format>:<algorithm>:<hex>".
func (d VersionDigest) String() string {
	if d.IsZero() {
		return ""
	}
	return d.format + ":" + d.algorithm + ":" + d.hex
}

// Equal reports whether two valid digests have the same format, algorithm, and value
// using constant-time comparison for the hex digest bytes.
func (d VersionDigest) Equal(other VersionDigest) bool {
	if !d.valid() || !other.valid() {
		return false
	}
	return d.format == other.format &&
		d.algorithm == other.algorithm &&
		subtle.ConstantTimeCompare([]byte(d.hex), []byte(other.hex)) == 1
}

func (d VersionDigest) valid() bool {
	return d.format == DigestFormatV1 &&
		d.algorithm == DigestAlgorithmSHA256 &&
		isLowerHexSHA256(d.hex)
}

func isLowerHexSHA256(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ParseVersionDigest parses "<format>:<algorithm>:<hex>" without echoing raw
// commercial payloads in errors.
func ParseVersionDigest(raw string) (VersionDigest, error) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 3 {
		return VersionDigest{}, ErrInvalidDigest
	}
	d := VersionDigest{
		format:    parts[0],
		algorithm: parts[1],
		hex:       parts[2],
	}
	if !d.valid() {
		return VersionDigest{}, ErrInvalidDigest
	}
	return d, nil
}

type canonicalVersionV1 struct {
	Format             string              `json:"format"`
	VersionNumber      string              `json:"version_number"`
	EffectiveAt        string              `json:"effective_at"`
	ExpiresAt          *string             `json:"expires_at"`
	CurrencyCode       string              `json:"currency_code"`
	AcceptanceCriteria string              `json:"acceptance_criteria"`
	PaymentTermDays    string              `json:"payment_term_days"`
	LineItems          []canonicalLineItem `json:"line_items"`
}

type canonicalLineItem struct {
	LineID           string  `json:"line_id"`
	Description      string  `json:"description"`
	Quantity         string  `json:"quantity"`
	Unit             string  `json:"unit"`
	AmountMinor      string  `json:"amount_minor"`
	CurrencyCode     string  `json:"currency_code"`
	DeliveryDeadline *string `json:"delivery_deadline"`
}

func formatOptionalUTC(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	formatted := t.UTC().Format(time.RFC3339Nano)
	return &formatted
}

// CanonicalBytes returns the deterministic v1 canonical JSON encoding for the version.
func (v AgreementVersion) CanonicalBytes() ([]byte, error) {
	if !v.valid() {
		return nil, ErrInvalidVersion
	}

	items := make([]canonicalLineItem, len(v.terms.lineItems))
	for i, item := range v.terms.lineItems {
		items[i] = canonicalLineItem{
			LineID:           item.lineID,
			Description:      item.description,
			Quantity:         strconv.FormatInt(item.quantity, 10),
			Unit:             item.unit,
			AmountMinor:      strconv.FormatInt(item.unitPrice.Amount(), 10),
			CurrencyCode:     item.unitPrice.Currency().Code(),
			DeliveryDeadline: formatOptionalUTC(item.deliveryDeadline),
		}
	}

	payload := canonicalVersionV1{
		Format:             DigestFormatV1,
		VersionNumber:      strconv.FormatInt(v.number, 10),
		EffectiveAt:        v.effectiveAt.UTC().Format(time.RFC3339Nano),
		ExpiresAt:          formatOptionalUTC(v.expiresAt),
		CurrencyCode:       v.terms.currency.Code(),
		AcceptanceCriteria: v.terms.acceptanceCriteria,
		PaymentTermDays:    strconv.FormatInt(v.terms.paymentTermDays, 10),
		LineItems:          items,
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return nil, fmt.Errorf("%w: failed to encode canonical representation", ErrInvalidVersion)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func computeVersionDigest(v AgreementVersion) (VersionDigest, error) {
	canonical, err := v.CanonicalBytes()
	if err != nil {
		return VersionDigest{}, err
	}
	sum := sha256.Sum256(canonical)
	return VersionDigest{
		format:    DigestFormatV1,
		algorithm: DigestAlgorithmSHA256,
		hex:       hex.EncodeToString(sum[:]),
	}, nil
}

// Digest returns the canonical content digest computed when the version was created.
func (v AgreementVersion) Digest() VersionDigest {
	return v.digest
}

// VerifyDigest recomputes the version's canonical digest and compares it against expected.
// Errors never include commercial terms or raw canonical bytes.
func (v AgreementVersion) VerifyDigest(expected VersionDigest) error {
	if !expected.valid() {
		return ErrInvalidDigest
	}
	actual, err := computeVersionDigest(v)
	if err != nil {
		return err
	}
	if !actual.Equal(expected) {
		return fmt.Errorf("%w: version %d", ErrDigestMismatch, v.number)
	}
	return nil
}

// VerifyIntegrity verifies that the version's current fields still match its stored digest.
func (v AgreementVersion) VerifyIntegrity() error {
	return v.VerifyDigest(v.digest)
}
