// Package obligation models commercial obligations and ordered milestones
// derived from immutable agreement versions.
//
// The package is pure: it performs no I/O, reads no clock, and uses no
// floating-point arithmetic. Overdue status is evaluated deterministically
// from caller-supplied UTC timestamps via IsOverdue.
package obligation

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/agreement"
)

var (
	// ErrInvalidObligation indicates an incomplete or inconsistent obligation.
	ErrInvalidObligation = errors.New("obligation: invalid obligation")
	// ErrInvalidMilestone indicates an incomplete or inconsistent milestone.
	ErrInvalidMilestone = errors.New("obligation: invalid milestone")
	// ErrInvalidParties indicates missing, identical, or non-participant organizations.
	ErrInvalidParties = errors.New("obligation: invalid parties")
	// ErrInvalidQuantity indicates a negative quantity or non-positive expected quantity.
	ErrInvalidQuantity = errors.New("obligation: invalid quantity")
	// ErrInvalidTimestamp indicates a missing/zero required timestamp.
	ErrInvalidTimestamp = errors.New("obligation: invalid timestamp")
	// ErrInvalidTransition indicates a status change forbidden by the lifecycle.
	ErrInvalidTransition = errors.New("obligation: invalid status transition")
	// ErrOverFulfillment indicates fulfilled quantity would exceed expected quantity.
	ErrOverFulfillment = errors.New("obligation: fulfilled quantity exceeds expected quantity")
	// ErrOverflow indicates an int64 addition overflow.
	ErrOverflow = errors.New("obligation: int64 arithmetic overflow")
	// ErrDuplicateMilestoneID indicates repeated milestone IDs inside an obligation.
	ErrDuplicateMilestoneID = errors.New("obligation: duplicate milestone ID")
	// ErrMilestoneOrder indicates non-ascending sequences or out-of-order/late due dates.
	ErrMilestoneOrder = errors.New("obligation: invalid milestone ordering")
	// ErrMilestoneQuantityExceeded indicates the sum of milestone target quantities exceeds expected_quantity.
	ErrMilestoneQuantityExceeded = errors.New("obligation: milestone quantities exceed expected quantity")
)

// Status represents the stored lifecycle state of an Obligation.
// Overdue is derived purely via IsOverdue rather than stored as a mutable state.
type Status string

const (
	// StatusPending is the initial state of a newly derived obligation.
	StatusPending Status = "pending"
	// StatusInProgress indicates active execution has begun without recorded quantity.
	StatusInProgress Status = "in_progress"
	// StatusPartiallyCompleted indicates some positive quantity (< expected) has been fulfilled.
	StatusPartiallyCompleted Status = "partially_completed"
	// StatusCompleted indicates fulfilled quantity has reached or exceeded expected quantity.
	StatusCompleted Status = "completed"
	// StatusDisputed indicates the obligation is currently under dispute.
	StatusDisputed Status = "disputed"
	// StatusCancelled indicates the obligation has been cancelled (terminal state).
	StatusCancelled Status = "cancelled"
)

// ObligationInput carries all required fields to construct a new Obligation.
type ObligationInput struct {
	ID                     string
	TransactionID          string
	AgreementID            string
	AgreementVersionNumber int64
	LineItemRef            string
	ResponsibleOrgID       string
	CounterpartyOrgID      string
	ExpectedQuantity       int64
	Unit                   string
	DueAt                  time.Time
	Milestones             []MilestoneInput
}

// DeriveInput specifies how to derive an Obligation from a specific agreement version line item.
type DeriveInput struct {
	ID                     string
	TransactionID          string
	AgreementVersionNumber int64
	LineItemRef            string
	ResponsibleOrgID       string
	DueAt                  time.Time // Optional override used when LineItem.DeliveryDeadline() is zero.
	Milestones             []MilestoneInput
}

// RehydrateInput carries persisted state used to reconstruct a validated Obligation
// without adding persistence dependencies to this domain package.
type RehydrateInput struct {
	ID                     string
	TransactionID          string
	AgreementID            string
	AgreementVersionNumber int64
	LineItemRef            string
	ResponsibleOrgID       string
	CounterpartyOrgID      string
	ExpectedQuantity       int64
	FulfilledQuantity      int64
	Unit                   string
	DueAt                  time.Time
	Status                 Status
	PreDisputeStatus       Status
	LastFulfilledAt        time.Time
	AllowOverFulfillment   bool
	Milestones             []MilestoneInput
}

// FulfillmentInput describes a non-negative progress increment on an Obligation.
type FulfillmentInput struct {
	Quantity             int64
	OccurredAt           time.Time
	AllowOverFulfillment bool
}

// Obligation models an expected responsibility derived from an immutable agreement
// version and line item, along with guarded lifecycle state and ordered milestones.
type Obligation struct {
	id                     string
	transactionID          string
	agreementID            string
	agreementVersionNumber int64
	lineItemRef            string
	responsibleOrgID       string
	counterpartyOrgID      string
	expectedQuantity       int64
	fulfilledQuantity      int64
	unit                   string
	dueAt                  time.Time
	status                 Status
	preDisputeStatus       Status
	lastFulfilledAt        time.Time
	milestones             []Milestone
}

// NewObligation validates and creates a new Obligation in StatusPending.
func NewObligation(in ObligationInput) (*Obligation, error) {
	id := strings.TrimSpace(in.ID)
	txID := strings.TrimSpace(in.TransactionID)
	agreementID := strings.TrimSpace(in.AgreementID)
	lineItemRef := strings.TrimSpace(in.LineItemRef)
	responsibleOrgID := strings.TrimSpace(in.ResponsibleOrgID)
	counterpartyOrgID := strings.TrimSpace(in.CounterpartyOrgID)
	unit := strings.TrimSpace(in.Unit)

	if id == "" || txID == "" || agreementID == "" || lineItemRef == "" || unit == "" {
		return nil, fmt.Errorf("%w: id, transaction_id, agreement_id, line_item_ref, and unit are required", ErrInvalidObligation)
	}
	if in.AgreementVersionNumber < 1 {
		return nil, fmt.Errorf("%w: agreement_version_number must be >= 1", ErrInvalidObligation)
	}
	if responsibleOrgID == "" || counterpartyOrgID == "" || responsibleOrgID == counterpartyOrgID {
		return nil, ErrInvalidParties
	}
	if in.ExpectedQuantity <= 0 {
		return nil, fmt.Errorf("%w: expected_quantity must be positive", ErrInvalidQuantity)
	}
	if in.DueAt.IsZero() {
		return nil, fmt.Errorf("%w: due_at is required", ErrInvalidTimestamp)
	}
	dueAt := in.DueAt.UTC().Round(0)

	milestones, err := validateMilestones(id, in.ExpectedQuantity, dueAt, in.Milestones)
	if err != nil {
		return nil, err
	}

	return &Obligation{
		id:                     id,
		transactionID:          txID,
		agreementID:            agreementID,
		agreementVersionNumber: in.AgreementVersionNumber,
		lineItemRef:            lineItemRef,
		responsibleOrgID:       responsibleOrgID,
		counterpartyOrgID:      counterpartyOrgID,
		expectedQuantity:       in.ExpectedQuantity,
		unit:                   unit,
		dueAt:                  dueAt,
		status:                 StatusPending,
		milestones:             milestones,
	}, nil
}

// DeriveFromAgreementVersion derives a new Obligation from an immutable agreement
// version and line item, aligning line_item_ref, expected_quantity, unit, and
// parties with the agreement aggregate.
func DeriveFromAgreementVersion(ag *agreement.Agreement, in DeriveInput) (*Obligation, error) {
	if ag == nil {
		return nil, fmt.Errorf("%w: agreement is required", ErrInvalidObligation)
	}
	ver, err := ag.Version(in.AgreementVersionNumber)
	if err != nil {
		return nil, err
	}
	lineID := strings.TrimSpace(in.LineItemRef)
	if lineID == "" {
		return nil, fmt.Errorf("%w: line_item_ref is required", ErrInvalidObligation)
	}
	item, ok := ver.Terms().LineItemByID(lineID)
	if !ok {
		return nil, fmt.Errorf("%w: line item %q not found in agreement version %d", ErrInvalidObligation, lineID, ver.VersionNumber())
	}

	responsibleOrgID := strings.TrimSpace(in.ResponsibleOrgID)
	var counterpartyOrgID string
	switch responsibleOrgID {
	case ag.SupplierOrganizationID():
		counterpartyOrgID = ag.BuyerOrganizationID()
	case ag.BuyerOrganizationID():
		counterpartyOrgID = ag.SupplierOrganizationID()
	default:
		return nil, fmt.Errorf("%w: responsible organization %q is not a party to agreement %q", ErrInvalidParties, responsibleOrgID, ag.ID())
	}

	dueAt := item.DeliveryDeadline()
	if dueAt.IsZero() {
		dueAt = in.DueAt
	}
	if dueAt.IsZero() {
		return nil, fmt.Errorf("%w: due_at is required when line item has no delivery deadline", ErrInvalidTimestamp)
	}

	return NewObligation(ObligationInput{
		ID:                     in.ID,
		TransactionID:          in.TransactionID,
		AgreementID:            ag.ID(),
		AgreementVersionNumber: ver.VersionNumber(),
		LineItemRef:            item.LineID(),
		ResponsibleOrgID:       responsibleOrgID,
		CounterpartyOrgID:      counterpartyOrgID,
		ExpectedQuantity:       item.Quantity(),
		Unit:                   item.Unit(),
		DueAt:                  dueAt,
		Milestones:             in.Milestones,
	})
}

// Rehydrate reconstructs a validated Obligation from persisted state.
func Rehydrate(in RehydrateInput) (*Obligation, error) {
	ob, err := NewObligation(ObligationInput{
		ID:                     in.ID,
		TransactionID:          in.TransactionID,
		AgreementID:            in.AgreementID,
		AgreementVersionNumber: in.AgreementVersionNumber,
		LineItemRef:            in.LineItemRef,
		ResponsibleOrgID:       in.ResponsibleOrgID,
		CounterpartyOrgID:      in.CounterpartyOrgID,
		ExpectedQuantity:       in.ExpectedQuantity,
		Unit:                   in.Unit,
		DueAt:                  in.DueAt,
		Milestones:             in.Milestones,
	})
	if err != nil {
		return nil, err
	}
	if in.FulfilledQuantity < 0 {
		return nil, fmt.Errorf("%w: fulfilled_quantity cannot be negative", ErrInvalidQuantity)
	}
	if in.FulfilledQuantity > in.ExpectedQuantity && !in.AllowOverFulfillment {
		return nil, fmt.Errorf("%w: fulfilled=%d expected=%d", ErrOverFulfillment, in.FulfilledQuantity, in.ExpectedQuantity)
	}
	if !validStatus(in.Status) {
		return nil, fmt.Errorf("%w: invalid status %q", ErrInvalidObligation, in.Status)
	}
	if in.PreDisputeStatus != "" {
		if in.Status != StatusDisputed || !canEnterDispute(in.PreDisputeStatus) {
			return nil, fmt.Errorf("%w: invalid pre_dispute_status %q for status %q", ErrInvalidObligation, in.PreDisputeStatus, in.Status)
		}
	}

	ob.fulfilledQuantity = in.FulfilledQuantity
	ob.status = in.Status
	ob.preDisputeStatus = in.PreDisputeStatus
	if !in.LastFulfilledAt.IsZero() {
		ob.lastFulfilledAt = in.LastFulfilledAt.UTC().Round(0)
	}
	return ob, nil
}

// ID returns the obligation identifier.
func (o *Obligation) ID() string {
	if o == nil {
		return ""
	}
	return o.id
}

// TransactionID returns the owning commercial transaction identifier.
func (o *Obligation) TransactionID() string {
	if o == nil {
		return ""
	}
	return o.transactionID
}

// AgreementID returns the originating agreement identifier.
func (o *Obligation) AgreementID() string {
	if o == nil {
		return ""
	}
	return o.agreementID
}

// AgreementVersionNumber returns the originating immutable agreement version number.
func (o *Obligation) AgreementVersionNumber() int64 {
	if o == nil {
		return 0
	}
	return o.agreementVersionNumber
}

// LineItemRef returns the originating agreement line item identifier.
func (o *Obligation) LineItemRef() string {
	if o == nil {
		return ""
	}
	return o.lineItemRef
}

// ResponsibleOrgID returns the organization responsible for fulfilling the obligation.
func (o *Obligation) ResponsibleOrgID() string {
	if o == nil {
		return ""
	}
	return o.responsibleOrgID
}

// CounterpartyOrgID returns the counterparty organization on the originating agreement.
func (o *Obligation) CounterpartyOrgID() string {
	if o == nil {
		return ""
	}
	return o.counterpartyOrgID
}

// ExpectedQuantity returns the contracted integer quantity.
func (o *Obligation) ExpectedQuantity() int64 {
	if o == nil {
		return 0
	}
	return o.expectedQuantity
}

// FulfilledQuantity returns the cumulative integer fulfilled quantity.
func (o *Obligation) FulfilledQuantity() int64 {
	if o == nil {
		return 0
	}
	return o.fulfilledQuantity
}

// Unit returns the trimmed unit of measure matching agreement.LineItem.Unit.
func (o *Obligation) Unit() string {
	if o == nil {
		return ""
	}
	return o.unit
}

// DueAt returns the due timestamp normalized to UTC.
func (o *Obligation) DueAt() time.Time {
	if o == nil {
		return time.Time{}
	}
	return o.dueAt
}

// Status returns the current lifecycle status.
func (o *Obligation) Status() Status {
	if o == nil {
		return ""
	}
	return o.status
}

// LastFulfilledAt returns the UTC timestamp of the most recent positive fulfillment, or zero.
func (o *Obligation) LastFulfilledAt() time.Time {
	if o == nil {
		return time.Time{}
	}
	return o.lastFulfilledAt
}

// Milestones returns a defensive copy of the ordered milestone slice.
func (o *Obligation) Milestones() []Milestone {
	if o == nil {
		return nil
	}
	return cloneMilestones(o.milestones)
}

// RecordFulfillment applies a validated, overflow-checked non-negative fulfillment
// increment. Over-fulfillment is rejected with ErrOverFulfillment unless
// in.AllowOverFulfillment is true. On any error, the Obligation is left unchanged.
func (o *Obligation) RecordFulfillment(in FulfillmentInput) error {
	if o == nil || !o.valid() {
		return ErrInvalidObligation
	}
	switch o.status {
	case StatusPending, StatusInProgress, StatusPartiallyCompleted:
	case StatusCompleted:
		if !in.AllowOverFulfillment {
			return fmt.Errorf("%w: cannot record fulfillment in status %s without AllowOverFulfillment", ErrInvalidTransition, o.status)
		}
	default:
		return fmt.Errorf("%w: cannot record fulfillment in status %s", ErrInvalidTransition, o.status)
	}

	if in.Quantity < 0 {
		return fmt.Errorf("%w: fulfillment quantity cannot be negative", ErrInvalidQuantity)
	}
	if in.OccurredAt.IsZero() {
		return fmt.Errorf("%w: fulfillment occurred_at is required", ErrInvalidTimestamp)
	}
	occurredAt := in.OccurredAt.UTC().Round(0)

	next, err := checkedAddInt64(o.fulfilledQuantity, in.Quantity)
	if err != nil {
		return err
	}
	if next > o.expectedQuantity && !in.AllowOverFulfillment {
		return fmt.Errorf("%w: %d exceeds expected %d", ErrOverFulfillment, next, o.expectedQuantity)
	}
	if in.Quantity == 0 {
		return nil
	}

	o.fulfilledQuantity = next
	o.lastFulfilledAt = occurredAt
	if next >= o.expectedQuantity {
		o.status = StatusCompleted
	} else {
		o.status = StatusPartiallyCompleted
	}
	return nil
}

// MarkDisputed transitions an open or completed obligation into StatusDisputed,
// recording the prior state so ResolveDispute can restore it accurately.
func (o *Obligation) MarkDisputed() error {
	if o == nil || !o.valid() {
		return ErrInvalidObligation
	}
	if !canEnterDispute(o.status) {
		return fmt.Errorf("%w: cannot dispute obligation in status %s", ErrInvalidTransition, o.status)
	}
	o.preDisputeStatus = o.status
	o.status = StatusDisputed
	return nil
}

// ResolveDispute exits StatusDisputed, restoring the recorded prior status (or
// deriving it from fulfillment progress when rehydrated without pre_dispute_status).
func (o *Obligation) ResolveDispute() error {
	if o == nil || !o.valid() {
		return ErrInvalidObligation
	}
	if o.status != StatusDisputed {
		return fmt.Errorf("%w: cannot resolve dispute from status %s", ErrInvalidTransition, o.status)
	}
	restored := o.preDisputeStatus
	if !canEnterDispute(restored) {
		restored = statusForProgress(o.fulfilledQuantity, o.expectedQuantity)
	}
	o.status = restored
	o.preDisputeStatus = ""
	return nil
}

// Cancel transitions a non-terminal obligation into StatusCancelled.
func (o *Obligation) Cancel() error {
	if o == nil || !o.valid() {
		return ErrInvalidObligation
	}
	switch o.status {
	case StatusPending, StatusInProgress, StatusPartiallyCompleted, StatusDisputed:
		o.status = StatusCancelled
		o.preDisputeStatus = ""
		return nil
	default:
		return fmt.Errorf("%w: cannot cancel obligation in status %s", ErrInvalidTransition, o.status)
	}
}

// IsOverdue reports whether the obligation is strictly past its UTC due_at
// timestamp relative to asOf. Completed, cancelled, and zero asOf return false.
func (o *Obligation) IsOverdue(asOf time.Time) bool {
	if o == nil || asOf.IsZero() || o.dueAt.IsZero() {
		return false
	}
	if o.status == StatusCompleted || o.status == StatusCancelled {
		return false
	}
	return asOf.UTC().Round(0).After(o.dueAt)
}

func (o *Obligation) valid() bool {
	return o != nil &&
		o.id != "" &&
		o.transactionID != "" &&
		o.agreementID != "" &&
		o.agreementVersionNumber >= 1 &&
		o.lineItemRef != "" &&
		o.responsibleOrgID != "" &&
		o.counterpartyOrgID != "" &&
		o.responsibleOrgID != o.counterpartyOrgID &&
		o.expectedQuantity > 0 &&
		o.fulfilledQuantity >= 0 &&
		o.unit != "" &&
		!o.dueAt.IsZero() &&
		o.dueAt.Location() == time.UTC &&
		validStatus(o.status)
}

func validStatus(status Status) bool {
	switch status {
	case StatusPending, StatusInProgress, StatusPartiallyCompleted, StatusCompleted, StatusDisputed, StatusCancelled:
		return true
	default:
		return false
	}
}

func canEnterDispute(status Status) bool {
	switch status {
	case StatusPending, StatusInProgress, StatusPartiallyCompleted, StatusCompleted:
		return true
	default:
		return false
	}
}

func statusForProgress(fulfilled, expected int64) Status {
	switch {
	case fulfilled >= expected:
		return StatusCompleted
	case fulfilled > 0:
		return StatusPartiallyCompleted
	default:
		return StatusPending
	}
}

func checkedAddInt64(a, b int64) (int64, error) {
	if a < 0 || b < 0 {
		return 0, fmt.Errorf("%w: negative operand in checked addition", ErrInvalidQuantity)
	}
	if a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}
