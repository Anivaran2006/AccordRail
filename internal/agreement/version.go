package agreement

import (
	"fmt"
	"math"
	"time"
)

// VersionInput contains the terms and effective period for a new version.
type VersionInput struct {
	EffectiveAt time.Time
	ExpiresAt   time.Time
	Terms       Terms
}

// AgreementVersion is an immutable, numbered snapshot of commercial terms.
type AgreementVersion struct {
	number      int64
	effectiveAt time.Time
	expiresAt   time.Time
	terms       Terms
	digest      VersionDigest
}

func newAgreementVersion(number int64, input VersionInput) (AgreementVersion, error) {
	if number < 1 || input.EffectiveAt.IsZero() {
		return AgreementVersion{}, ErrInvalidVersion
	}
	if !input.Terms.valid() {
		return AgreementVersion{}, ErrInvalidTerms
	}
	effectiveAt := input.EffectiveAt.UTC()
	expiresAt := input.ExpiresAt
	if !expiresAt.IsZero() {
		expiresAt = expiresAt.UTC()
		if expiresAt.Before(effectiveAt) {
			return AgreementVersion{}, fmt.Errorf("%w: expiration precedes effective time", ErrInvalidVersion)
		}
	}
	version := AgreementVersion{
		number:      number,
		effectiveAt: effectiveAt,
		expiresAt:   expiresAt,
		terms:       input.Terms.clone(),
	}
	digest, err := computeVersionDigest(version)
	if err != nil {
		return AgreementVersion{}, err
	}
	version.digest = digest
	return version, nil
}

// VersionNumber returns the version's unique, one-based sequence number.
func (v AgreementVersion) VersionNumber() int64 {
	return v.number
}

// EffectiveAt returns the version's effective timestamp in UTC.
func (v AgreementVersion) EffectiveAt() time.Time {
	return v.effectiveAt
}

// ExpiresAt returns the optional expiration timestamp in UTC.
func (v AgreementVersion) ExpiresAt() time.Time {
	return v.expiresAt
}

// Terms returns an immutable copy of the version's commercial terms.
func (v AgreementVersion) Terms() Terms {
	return v.terms.clone()
}

func (v AgreementVersion) valid() bool {
	if v.number < 1 || v.effectiveAt.IsZero() || v.effectiveAt.Location() != time.UTC || !v.terms.valid() {
		return false
	}
	return v.expiresAt.IsZero() ||
		v.expiresAt.Location() == time.UTC && !v.expiresAt.Before(v.effectiveAt)
}

func (v AgreementVersion) clone() AgreementVersion {
	v.terms = v.terms.clone()
	return v
}

// Amend appends a new version without changing any prior version.
// Amendments are disallowed once an agreement is expired or terminated, and
// must not carry an effective timestamp earlier than the latest version.
func (a *Agreement) Amend(input VersionInput) (AgreementVersion, error) {
	if !a.valid() {
		return AgreementVersion{}, ErrInvalidAgreement
	}
	if a.status == StatusExpired || a.status == StatusTerminated {
		return AgreementVersion{}, fmt.Errorf("%w: agreement is %s", ErrAmendmentNotAllowed, a.status)
	}
	if int64(len(a.versions)) == math.MaxInt64 {
		return AgreementVersion{}, ErrInvalidVersion
	}
	version, err := newAgreementVersion(int64(len(a.versions))+1, input)
	if err != nil {
		return AgreementVersion{}, err
	}
	latest := a.versions[len(a.versions)-1]
	if version.effectiveAt.Before(latest.effectiveAt) {
		return AgreementVersion{}, fmt.Errorf("%w: amendment effective time precedes previous version", ErrInvalidVersion)
	}
	a.versions = append(a.versions, version.clone())
	return version.clone(), nil
}

// Version returns a defensive copy of the requested version.
func (a *Agreement) Version(number int64) (AgreementVersion, error) {
	if !a.valid() {
		return AgreementVersion{}, ErrInvalidAgreement
	}
	if number < 1 || number > int64(len(a.versions)) {
		return AgreementVersion{}, fmt.Errorf("%w: %d", ErrVersionNotFound, number)
	}
	return a.versions[number-1].clone(), nil
}

// CurrentVersion returns a defensive copy of the latest version.
func (a *Agreement) CurrentVersion() (AgreementVersion, error) {
	if !a.valid() {
		return AgreementVersion{}, ErrInvalidAgreement
	}
	return a.versions[len(a.versions)-1].clone(), nil
}

// Versions returns defensive copies of all versions in sequence.
func (a *Agreement) Versions() []AgreementVersion {
	if a == nil {
		return nil
	}
	versions := make([]AgreementVersion, len(a.versions))
	for i, version := range a.versions {
		versions[i] = version.clone()
	}
	return versions
}
