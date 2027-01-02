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
	// ErrInvalidStatus indicates a status value outside the documented agreement lifecycle.
	ErrInvalidStatus = errors.New("invalid agreement status")
	// ErrTerminalStatus indicates an attempted transition out of a terminal status (expired or terminated).
	ErrTerminalStatus = errors.New("agreement is in a terminal status")
	// ErrSameStatus indicates a repeated transition to the agreement's current status.
	ErrSameStatus = errors.New("agreement is already in target status")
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

// Rehydrate reconstructs a validated Agreement aggregate from persisted storage
// without introducing persistence dependencies into this domain package.
func Rehydrate(
	id, buyerOrganizationID, supplierOrganizationID string,
	status AgreementStatus,
	versionInputs []VersionInput,
) (*Agreement, error) {
	id = strings.TrimSpace(id)
	buyerOrganizationID = strings.TrimSpace(buyerOrganizationID)
	supplierOrganizationID = strings.TrimSpace(supplierOrganizationID)
	if id == "" {
		return nil, fmt.Errorf("%w: ID is required", ErrInvalidAgreement)
	}
	if buyerOrganizationID == "" || supplierOrganizationID == "" || buyerOrganizationID == supplierOrganizationID {
		return nil, ErrInvalidParties
	}
	if !validStatus(status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidAgreement, status)
	}
	if len(versionInputs) == 0 {
		return nil, fmt.Errorf("%w: at least one version is required", ErrInvalidVersion)
	}

	versions := make([]AgreementVersion, len(versionInputs))
	for i, input := range versionInputs {
		version, err := newAgreementVersion(int64(i+1), input)
		if err != nil {
			return nil, err
		}
		if i > 0 && version.effectiveAt.Before(versions[i-1].effectiveAt) {
			return nil, fmt.Errorf("%w: version %d effective time precedes previous version", ErrInvalidVersion, version.number)
		}
		versions[i] = version
	}
	return &Agreement{
		id:                     id,
		buyerOrganizationID:    buyerOrganizationID,
		supplierOrganizationID: supplierOrganizationID,
		status:                 status,
		versions:               versions,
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

// IsValid reports whether s is one of the documented agreement lifecycle states.
func (s AgreementStatus) IsValid() bool {
	return validStatus(s)
}

// IsTerminal reports whether s is a terminal lifecycle state that forbids all
// further status transitions and amendments.
func (s AgreementStatus) IsTerminal() bool {
	return s == StatusExpired || s == StatusTerminated
}

// CanTransitionTo reports whether transitioning from the agreement's current
// state to next is permitted by the documented lifecycle matrix.
func (a *Agreement) CanTransitionTo(next AgreementStatus) bool {
	return a != nil && a.valid() && validTransition(a.status, next)
}

// AllowedTransitions returns a fresh slice of statuses reachable from the
// agreement's current state, or nil if the agreement is nil, invalid, or in a
// terminal state.
func (a *Agreement) AllowedTransitions() []AgreementStatus {
	if a == nil || !a.valid() {
		return nil
	}
	switch a.status {
	case StatusDraft:
		return []AgreementStatus{StatusProposed}
	case StatusProposed:
		return []AgreementStatus{StatusActive}
	case StatusActive:
		return []AgreementStatus{StatusExpired, StatusTerminated}
	default:
		return nil
	}
}

// TransitionTo applies only the lifecycle transitions documented in
// docs/architecture/domain-model.md.
//
// Guard precedence: invalid/nil aggregate -> unknown/empty target status ->
// terminal source status -> repeated same status -> unlisted pair.
//
// Documented state-transition table:
//
//	| From              | To                   | Allowed | Error when rejected                       |
//	|-------------------|----------------------|---------|-------------------------------------------|
//	| draft             | proposed             | yes     | -                                         |
//	| proposed          | active               | yes     | -                                         |
//	| active            | expired, terminated  | yes     | -                                         |
//	| any valid         | unknown/empty status | no      | ErrInvalidTransition + ErrInvalidStatus   |
//	| expired           | any valid            | no      | ErrInvalidTransition + ErrTerminalStatus  |
//	| terminated        | any valid            | no      | ErrInvalidTransition + ErrTerminalStatus  |
//	| draft/prop/active | same status          | no      | ErrInvalidTransition + ErrSameStatus      |
//	| any valid         | other unlisted pair  | no      | ErrInvalidTransition                      |
//
// Undocumented transitions (for example draft->terminated, proposed->draft,
// proposed->terminated, or clock-gated expiry) are intentionally rejected.
//
// Repeated transitions (status -> same status) are deterministically rejected:
// non-terminal states wrap ErrSameStatus, and terminal states (expired,
// terminated) take precedence and wrap ErrTerminalStatus (both wrap
// ErrInvalidTransition).
//
// All validations run before mutating the agreement status: a failed transition
// leaves Agreement completely unchanged, and neither failed nor successful
// transitions ever alter any AgreementVersion identity or commercial terms.
func (a *Agreement) TransitionTo(next AgreementStatus) error {
	if a == nil || !a.valid() {
		return ErrInvalidAgreement
	}
	if !validStatus(next) {
		return fmt.Errorf("%w: %w: %s to %q", ErrInvalidTransition, ErrInvalidStatus, a.status, next)
	}
	if a.status.IsTerminal() {
		return fmt.Errorf("%w: %w: %s to %s", ErrInvalidTransition, ErrTerminalStatus, a.status, next)
	}
	if a.status == next {
		return fmt.Errorf("%w: %w: %s", ErrInvalidTransition, ErrSameStatus, a.status)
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
		if i > 0 && version.effectiveAt.Before(a.versions[i-1].effectiveAt) {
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
