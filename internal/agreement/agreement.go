package agreement

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrInvalidAgreement indicates an incomplete or inconsistent agreement aggregate.
	ErrInvalidAgreement = errors.New("invalid agreement")
	// ErrInvalidParties indicates missing or identical buyer and supplier organizations.
	ErrInvalidParties = errors.New("invalid agreement parties")
	// ErrInvalidTransition indicates a status change that is not in the lifecycle.
	ErrInvalidTransition = errors.New("invalid agreement status transition")
	// ErrInvalidVersion indicates invalid version terms, dates, or numbering.
	ErrInvalidVersion = errors.New("invalid agreement version")
	// ErrAmendmentNotAllowed indicates an agreement lifecycle state that forbids amendments.
	ErrAmendmentNotAllowed = errors.New("agreement amendment not allowed")
	// ErrDuplicateLineItemID indicates repeated line-item identifiers within one Terms snapshot.
	ErrDuplicateLineItemID = errors.New("duplicate agreement line item ID")
	// ErrVersionNotFound indicates that the requested version number is absent.
	ErrVersionNotFound = errors.New("agreement version not found")
)

// AgreementStatus is a lifecycle state for an agreement.
type AgreementStatus string

const (
	// StatusDraft is the initial state for an agreement.
	StatusDraft AgreementStatus = "draft"
	// StatusProposed is an agreement awaiting activation.
	StatusProposed AgreementStatus = "proposed"
	// StatusActive is an agreement currently in force.
	StatusActive AgreementStatus = "active"
	// StatusExpired is an agreement that reached its expiration.
	StatusExpired AgreementStatus = "expired"
	// StatusTerminated is an agreement ended before or at its expiration.
	StatusTerminated AgreementStatus = "terminated"
)

// Agreement owns its lifecycle and append-only sequence of commercial versions.
type Agreement struct {
	id                     string
	buyerOrganizationID    string
	supplierOrganizationID string
	status                 AgreementStatus
	versions               []AgreementVersion
}

// NewAgreement creates a draft agreement with its first immutable version.
func NewAgreement(id, buyerOrganizationID, supplierOrganizationID string, initialVersion VersionInput) (*Agreement, error) {
	id = strings.TrimSpace(id)
	buyerOrganizationID = strings.TrimSpace(buyerOrganizationID)
	supplierOrganizationID = strings.TrimSpace(supplierOrganizationID)
	if id == "" {
		return nil, fmt.Errorf("%w: ID is required", ErrInvalidAgreement)
	}
	if buyerOrganizationID == "" || supplierOrganizationID == "" || buyerOrganizationID == supplierOrganizationID {
		return nil, ErrInvalidParties
	}

	version, err := newAgreementVersion(1, initialVersion)
	if err != nil {
		return nil, err
	}
	return &Agreement{
		id:                     id,
		buyerOrganizationID:    buyerOrganizationID,
		supplierOrganizationID: supplierOrganizationID,
		status:                 StatusDraft,
		versions:               []AgreementVersion{version},
	}, nil
}

// ID returns the agreement identifier.
func (a *Agreement) ID() string {
	if a == nil {
		return ""
	}
	return a.id
}

// BuyerOrganizationID returns the buyer's organization identifier.
func (a *Agreement) BuyerOrganizationID() string {
	if a == nil {
		return ""
	}
	return a.buyerOrganizationID
}

// SupplierOrganizationID returns the supplier's organization identifier.
func (a *Agreement) SupplierOrganizationID() string {
	if a == nil {
		return ""
	}
	return a.supplierOrganizationID
}

// Status returns the current agreement lifecycle state.
func (a *Agreement) Status() AgreementStatus {
	if a == nil {
		return ""
	}
	return a.status
}

// TransitionTo applies only the lifecycle transitions defined by the domain.
func (a *Agreement) TransitionTo(next AgreementStatus) error {
	if a == nil || !a.valid() {
		return ErrInvalidAgreement
	}
	if !validTransition(a.status, next) {
		return fmt.Errorf("%w: %s to %s", ErrInvalidTransition, a.status, next)
	}
	a.status = next
	return nil
}

func validTransition(current, next AgreementStatus) bool {
	switch current {
	case StatusDraft:
		return next == StatusProposed
	case StatusProposed:
		return next == StatusActive
	case StatusActive:
		return next == StatusExpired || next == StatusTerminated
	default:
		return false
	}
}

func (a *Agreement) valid() bool {
	if a == nil || a.id == "" || a.buyerOrganizationID == "" ||
		a.supplierOrganizationID == "" || a.buyerOrganizationID == a.supplierOrganizationID ||
		!validStatus(a.status) || len(a.versions) == 0 {
		return false
	}
	for i, version := range a.versions {
		if version.number != int64(i+1) || !version.valid() {
			return false
		}
	}
	return true
}

func validStatus(status AgreementStatus) bool {
	switch status {
	case StatusDraft, StatusProposed, StatusActive, StatusExpired, StatusTerminated:
		return true
	default:
		return false
	}
}
