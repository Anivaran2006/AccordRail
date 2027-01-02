package settlement

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

// TransitionRecord is an immutable audit entry appended on every valid state
// transition.
type TransitionRecord struct {
	From          Status    `json:"from"`
	To            Status    `json:"to"`
	ActorID       string    `json:"actor_id"`
	At            time.Time `json:"at"`
	ResolutionRef string    `json:"resolution_ref,omitempty"`
	ExternalRef   string    `json:"external_ref,omitempty"`
	Reason        string    `json:"reason,omitempty"`
}

// InstructionInput contains the validated attributes needed to construct a new
// SettlementInstruction in StatusDraft.
type InstructionInput struct {
	ID                  string
	TransactionID       string
	AgreementVersionID  string
	ReconciliationRunID string
	InvoiceIDs          []string
	PayerOrgID          string
	BeneficiaryOrgID    string
	IdempotencyKey      string
	Basis               SettlementBasis
	CreatedBy           string
	CreatedAt           time.Time
	// AllowSelfApproval disables separation-of-duties checks when explicitly set
	// to true. The zero value (false) enforces separation of duties.
	AllowSelfApproval bool
}

// TransitionInput supplies the target state, actor attribution, timestamp, and
// optional references for a guarded lifecycle transition.
type TransitionInput struct {
	Target        Status
	ActorID       string
	At            time.Time
	ResolutionRef string
	ExternalRef   string
	Reason        string
}

// SettlementInstruction models an immutable commercial settlement basis paired
// with a guarded approval and handoff lifecycle. All fields are unexported and
// slice-returning getters return defensive copies.
type SettlementInstruction struct {
	id                    string
	transactionID         string
	agreementVersionID    string
	reconciliationRunID   string
	invoiceIDs            []string
	payerOrgID            string
	beneficiaryOrgID      string
	idempotencyKey        string
	basis                 SettlementBasis
	netAmount             money.Money
	zeroNetSettled        bool
	unresolvedBlockingIDs []string
	priorInstructionID    string
	allowSelfApproval     bool

	status              Status
	createdBy           string
	submittedBy         string
	approvedBy          string
	approvalOverrideRef string
	externalRef         string
	failureReason       string
	createdAt           time.Time
	updatedAt           time.Time
	approvedAt          time.Time
	handedOffAt         time.Time
	confirmedAt         time.Time
	history             []TransitionRecord
}

// NewInstruction validates all creation invariants and returns a new
// SettlementInstruction in StatusDraft.
func NewInstruction(in InstructionInput) (*SettlementInstruction, error) {
	return newInstruction(in, "")
}

// NewReplacementInstruction constructs a new draft instruction linked to a
// finalized prior instruction (handed off, confirmed, failed, or cancelled).
// The prior instruction is never mutated.
func NewReplacementInstruction(prior *SettlementInstruction, in InstructionInput) (*SettlementInstruction, error) {
	if prior == nil {
		return nil, fmt.Errorf("%w: prior instruction is required", ErrInvalidReplacement)
	}
	if !prior.IsFinalized() {
		return nil, fmt.Errorf("%w: prior instruction must be finalized, got %s", ErrInvalidReplacement, prior.status)
	}
	newID := strings.TrimSpace(in.ID)
	if newID == prior.id {
		return nil, fmt.Errorf("%w: replacement instruction id must differ from prior id", ErrInvalidReplacement)
	}
	newKey := strings.TrimSpace(in.IdempotencyKey)
	if newKey == prior.idempotencyKey {
		return nil, fmt.Errorf("%w: replacement idempotency key must differ from prior key", ErrInvalidReplacement)
	}
	return newInstruction(in, prior.id)
}

func newInstruction(in InstructionInput, priorID string) (*SettlementInstruction, error) {
	id := strings.TrimSpace(in.ID)
	txID := strings.TrimSpace(in.TransactionID)
	agreementVersionID := strings.TrimSpace(in.AgreementVersionID)
	reconRunID := strings.TrimSpace(in.ReconciliationRunID)
	createdBy := strings.TrimSpace(in.CreatedBy)
	if id == "" || txID == "" || agreementVersionID == "" || reconRunID == "" {
		return nil, fmt.Errorf("%w: id, transaction_id, agreement_version_id, and reconciliation_run_id are required", ErrInvalidInstruction)
	}
	if createdBy == "" {
		return nil, fmt.Errorf("%w: created_by is required", ErrMissingActor)
	}

	payerOrgID := strings.TrimSpace(in.PayerOrgID)
	beneficiaryOrgID := strings.TrimSpace(in.BeneficiaryOrgID)
	if payerOrgID == "" || beneficiaryOrgID == "" || payerOrgID == beneficiaryOrgID {
		return nil, ErrInvalidParties
	}

	idempotencyKey, err := validateIdempotencyKey(in.IdempotencyKey)
	if err != nil {
		return nil, err
	}
	if err := validateUTCTimestamp("created_at", in.CreatedAt); err != nil {
		return nil, err
	}

	invoiceIDs, err := normalizeInvoiceIDs(in.InvoiceIDs)
	if err != nil {
		return nil, err
	}

	basis := cloneBasis(in.Basis)
	result, err := CalculateBasis(basis)
	if err != nil {
		return nil, err
	}
	if in.CreatedAt.Before(basis.CalculatedAt) {
		return nil, fmt.Errorf("%w: created_at precedes basis calculated_at", ErrInvalidTimestamp)
	}

	createdAt := in.CreatedAt.UTC().Round(0)
	return &SettlementInstruction{
		id:                    id,
		transactionID:         txID,
		agreementVersionID:    agreementVersionID,
		reconciliationRunID:   reconRunID,
		invoiceIDs:            invoiceIDs,
		payerOrgID:            payerOrgID,
		beneficiaryOrgID:      beneficiaryOrgID,
		idempotencyKey:        idempotencyKey,
		basis:                 basis,
		netAmount:             result.NetAmount,
		zeroNetSettled:        result.ZeroNetSettled,
		unresolvedBlockingIDs: slices.Clone(result.UnresolvedBlockingIDs),
		priorInstructionID:    priorID,
		allowSelfApproval:     in.AllowSelfApproval,
		status:                StatusDraft,
		createdBy:             createdBy,
		createdAt:             createdAt,
		updatedAt:             createdAt,
		history:               []TransitionRecord{},
	}, nil
}

// Transition validates and applies a single lifecycle transition.
func (s *SettlementInstruction) Transition(in TransitionInput) error {
	if s == nil {
		return fmt.Errorf("%w: nil instruction", ErrInvalidInstruction)
	}
	if s.status.IsTerminal() {
		return fmt.Errorf("%w: instruction is in terminal state %s", ErrImmutableInstruction, s.status)
	}
	if !in.Target.Valid() {
		return fmt.Errorf("%w: unknown target status %q", ErrInvalidTransition, in.Target)
	}
	if !isAllowedTransition(s.status, in.Target) {
		return fmt.Errorf("%w: %s to %s", ErrInvalidTransition, s.status, in.Target)
	}

	actorID := strings.TrimSpace(in.ActorID)
	if actorID == "" {
		return ErrMissingActor
	}
	if err := validateUTCTimestamp("transition.at", in.At); err != nil {
		return err
	}
	at := in.At.UTC().Round(0)
	if at.Before(s.updatedAt) {
		return fmt.Errorf("%w: transition timestamp precedes last update", ErrInvalidTimestamp)
	}

	resolutionRef := strings.TrimSpace(in.ResolutionRef)
	externalRef := strings.TrimSpace(in.ExternalRef)
	reason := strings.TrimSpace(in.Reason)

	switch in.Target {
	case StatusPendingApproval:
		s.submittedBy = actorID
	case StatusApproved:
		if !s.allowSelfApproval && (actorID == s.createdBy || (s.submittedBy != "" && actorID == s.submittedBy)) {
			return fmt.Errorf("%w: actor %q cannot approve own instruction", ErrSelfApproval, actorID)
		}
		if len(s.unresolvedBlockingIDs) > 0 && resolutionRef == "" {
			return fmt.Errorf(
				"%w: blocking discrepancies [%s] require resolution_ref",
				ErrUnresolvedDiscrepancy,
				strings.Join(s.unresolvedBlockingIDs, ", "),
			)
		}
		s.approvedBy = actorID
		s.approvalOverrideRef = resolutionRef
		s.approvedAt = at
	case StatusHandedOff:
		if externalRef != "" {
			s.externalRef = externalRef
		}
		s.handedOffAt = at
	case StatusConfirmed:
		if externalRef == "" && s.externalRef == "" {
			return fmt.Errorf("%w: confirmed transition requires external_ref", ErrInvalidInstruction)
		}
		if externalRef != "" {
			s.externalRef = externalRef
		}
		s.confirmedAt = at
	case StatusFailed:
		if reason == "" {
			return fmt.Errorf("%w: failed transition requires reason", ErrInvalidInstruction)
		}
		s.failureReason = reason
	}

	rec := TransitionRecord{
		From:          s.status,
		To:            in.Target,
		ActorID:       actorID,
		At:            at,
		ResolutionRef: resolutionRef,
		ExternalRef:   externalRef,
		Reason:        reason,
	}
	s.status = in.Target
	s.updatedAt = at
	s.history = append(s.history, rec)
	return nil
}

func isAllowedTransition(from, to Status) bool {
	switch from {
	case StatusDraft:
		return to == StatusPendingApproval || to == StatusCancelled
	case StatusPendingApproval:
		return to == StatusApproved || to == StatusCancelled
	case StatusApproved:
		return to == StatusReadyForHandoff || to == StatusCancelled
	case StatusReadyForHandoff:
		return to == StatusHandedOff || to == StatusCancelled
	case StatusHandedOff:
		return to == StatusConfirmed || to == StatusFailed
	default:
		return false
	}
}

func normalizeInvoiceIDs(ids []string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for i, raw := range ids {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("%w: invoice_ids[%d] must not be blank", ErrInvalidInstruction, i)
		}
		if _, dup := seen[trimmed]; dup {
			return nil, fmt.Errorf("%w: duplicate invoice id %q", ErrInvalidInstruction, trimmed)
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out, nil
}

// IsFinalized reports whether the instruction has been handed off or reached a
// terminal state, meaning corrections require a linked replacement instruction.
func (s *SettlementInstruction) IsFinalized() bool {
	if s == nil {
		return false
	}
	return s.status == StatusHandedOff || s.status.IsTerminal()
}

// ID returns the instruction identifier.
func (s *SettlementInstruction) ID() string { return s.id }

// TransactionID returns the linked commercial transaction ID.
func (s *SettlementInstruction) TransactionID() string { return s.transactionID }

// AgreementVersionID returns the agreement version ID governing this basis.
func (s *SettlementInstruction) AgreementVersionID() string { return s.agreementVersionID }

// ReconciliationRunID returns the reconciliation run ID backing this instruction.
func (s *SettlementInstruction) ReconciliationRunID() string { return s.reconciliationRunID }

// InvoiceIDs returns a defensive copy of linked invoice identifiers.
func (s *SettlementInstruction) InvoiceIDs() []string { return slices.Clone(s.invoiceIDs) }

// PayerOrgID returns the paying organization identifier.
func (s *SettlementInstruction) PayerOrgID() string { return s.payerOrgID }

// BeneficiaryOrgID returns the beneficiary organization identifier.
func (s *SettlementInstruction) BeneficiaryOrgID() string { return s.beneficiaryOrgID }

// IdempotencyKey returns the caller-supplied idempotency key.
func (s *SettlementInstruction) IdempotencyKey() string { return s.idempotencyKey }

// Basis returns a defensive copy of the underlying settlement basis.
func (s *SettlementInstruction) Basis() SettlementBasis { return cloneBasis(s.basis) }

// NetAmount returns the exact net settlement amount in minor units.
func (s *SettlementInstruction) NetAmount() money.Money { return s.netAmount }

// ZeroNetSettled reports whether the instruction settled cleanly to zero.
func (s *SettlementInstruction) ZeroNetSettled() bool { return s.zeroNetSettled }

// UnresolvedBlockingIDs returns a defensive copy of unresolved blocking
// discrepancy IDs present on the basis.
func (s *SettlementInstruction) UnresolvedBlockingIDs() []string {
	return slices.Clone(s.unresolvedBlockingIDs)
}

// PriorInstructionID returns the prior instruction ID when this instruction is
// a linked replacement or adjustment.
func (s *SettlementInstruction) PriorInstructionID() string { return s.priorInstructionID }

// Status returns the current lifecycle status.
func (s *SettlementInstruction) Status() Status { return s.status }

// CreatedBy returns the actor who created the instruction.
func (s *SettlementInstruction) CreatedBy() string { return s.createdBy }

// SubmittedBy returns the actor who submitted the instruction for approval.
func (s *SettlementInstruction) SubmittedBy() string { return s.submittedBy }

// ApprovedBy returns the actor who approved the instruction.
func (s *SettlementInstruction) ApprovedBy() string { return s.approvedBy }

// ApprovalOverrideRef returns the resolution reference supplied when approving
// over unresolved blocking discrepancies, if any.
func (s *SettlementInstruction) ApprovalOverrideRef() string { return s.approvalOverrideRef }

// ExternalRef returns the external handoff or settlement confirmation reference.
func (s *SettlementInstruction) ExternalRef() string { return s.externalRef }

// FailureReason returns the recorded failure reason, if any.
func (s *SettlementInstruction) FailureReason() string { return s.failureReason }

// CreatedAt returns the UTC creation timestamp.
func (s *SettlementInstruction) CreatedAt() time.Time { return s.createdAt }

// UpdatedAt returns the UTC timestamp of the last transition (or creation).
func (s *SettlementInstruction) UpdatedAt() time.Time { return s.updatedAt }

// ApprovedAt returns the UTC approval timestamp, or zero if not approved.
func (s *SettlementInstruction) ApprovedAt() time.Time { return s.approvedAt }

// HandedOffAt returns the UTC handoff timestamp, or zero if not handed off.
func (s *SettlementInstruction) HandedOffAt() time.Time { return s.handedOffAt }

// ConfirmedAt returns the UTC confirmation timestamp, or zero if not confirmed.
func (s *SettlementInstruction) ConfirmedAt() time.Time { return s.confirmedAt }

// History returns a defensive copy of the append-only transition history.
func (s *SettlementInstruction) History() []TransitionRecord { return slices.Clone(s.history) }
