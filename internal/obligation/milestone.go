package obligation

import (
	"fmt"
	"strings"
	"time"
)

// MilestoneStatus represents the lifecycle state of an obligation milestone.
type MilestoneStatus string

const (
	// MilestonePending indicates a milestone has not yet been completed or cancelled.
	MilestonePending MilestoneStatus = "pending"
	// MilestoneCompleted indicates a milestone has been completed.
	MilestoneCompleted MilestoneStatus = "completed"
	// MilestoneCancelled indicates a milestone has been cancelled.
	MilestoneCancelled MilestoneStatus = "cancelled"
)

// MilestoneInput carries validated caller fields used to construct a Milestone.
type MilestoneInput struct {
	ID             string
	Name           string
	Sequence       int
	TargetQuantity int64
	DueAt          time.Time
	CompletedAt    time.Time
	Status         MilestoneStatus
	EvidenceRef    string
}

// Milestone is an ordered operational checkpoint belonging to an Obligation.
type Milestone struct {
	id             string
	obligationID   string
	sequence       int
	name           string
	targetQuantity int64
	dueAt          time.Time
	completedAt    time.Time
	status         MilestoneStatus
	evidenceRef    string
}

// ID returns the milestone identifier.
func (m Milestone) ID() string { return m.id }

// ObligationID returns the owning obligation identifier.
func (m Milestone) ObligationID() string { return m.obligationID }

// Sequence returns the milestone's strictly ascending order number.
func (m Milestone) Sequence() int { return m.sequence }

// Name returns the milestone's trimmed display name.
func (m Milestone) Name() string { return m.name }

// TargetQuantity returns the milestone's non-negative integer target quantity.
func (m Milestone) TargetQuantity() int64 { return m.targetQuantity }

// DueAt returns the milestone due timestamp normalized to UTC.
func (m Milestone) DueAt() time.Time { return m.dueAt }

// CompletedAt returns the milestone completion timestamp normalized to UTC, or zero when unset.
func (m Milestone) CompletedAt() time.Time { return m.completedAt }

// Status returns the milestone lifecycle status.
func (m Milestone) Status() MilestoneStatus { return m.status }

// EvidenceRef returns the optional trimmed completion evidence reference.
func (m Milestone) EvidenceRef() string { return m.evidenceRef }

func validMilestoneStatus(status MilestoneStatus) bool {
	switch status {
	case MilestonePending, MilestoneCompleted, MilestoneCancelled:
		return true
	default:
		return false
	}
}

func validateMilestones(
	obligationID string,
	expectedQuantity int64,
	obligationDueAt time.Time,
	inputs []MilestoneInput,
) ([]Milestone, error) {
	if len(inputs) == 0 {
		return nil, nil
	}

	out := make([]Milestone, len(inputs))
	seenIDs := make(map[string]struct{}, len(inputs))
	var (
		prevSeq int
		prevDue time.Time
		total   int64
	)

	for i, in := range inputs {
		id := strings.TrimSpace(in.ID)
		name := strings.TrimSpace(in.Name)
		evidenceRef := strings.TrimSpace(in.EvidenceRef)
		if id == "" || name == "" {
			return nil, fmt.Errorf("%w: milestone ID and name are required", ErrInvalidMilestone)
		}
		if _, dup := seenIDs[id]; dup {
			return nil, fmt.Errorf("%w: %q", ErrDuplicateMilestoneID, id)
		}
		seenIDs[id] = struct{}{}

		if in.Sequence < 1 {
			return nil, fmt.Errorf("%w: milestone %q sequence must be >= 1", ErrMilestoneOrder, id)
		}
		if i > 0 && in.Sequence <= prevSeq {
			return nil, fmt.Errorf("%w: milestone %q sequence %d must be greater than %d", ErrMilestoneOrder, id, in.Sequence, prevSeq)
		}

		if in.TargetQuantity < 0 {
			return nil, fmt.Errorf("%w: milestone %q target quantity cannot be negative", ErrInvalidQuantity, id)
		}

		if in.DueAt.IsZero() {
			return nil, fmt.Errorf("%w: milestone %q due_at is required", ErrInvalidTimestamp, id)
		}
		dueAt := in.DueAt.UTC().Round(0)
		if i > 0 && dueAt.Before(prevDue) {
			return nil, fmt.Errorf("%w: milestone %q due_at precedes previous milestone", ErrMilestoneOrder, id)
		}
		if dueAt.After(obligationDueAt) {
			return nil, fmt.Errorf("%w: milestone %q due_at exceeds obligation due_at", ErrMilestoneOrder, id)
		}

		status := in.Status
		if status == "" {
			status = MilestonePending
		}
		if !validMilestoneStatus(status) {
			return nil, fmt.Errorf("%w: milestone %q has invalid status %q", ErrInvalidMilestone, id, status)
		}

		var completedAt time.Time
		if !in.CompletedAt.IsZero() {
			if status != MilestoneCompleted {
				return nil, fmt.Errorf("%w: milestone %q has completed_at while status is %s", ErrInvalidMilestone, id, status)
			}
			completedAt = in.CompletedAt.UTC().Round(0)
		}

		sum, err := checkedAddInt64(total, in.TargetQuantity)
		if err != nil {
			return nil, fmt.Errorf("%w: summing milestone target quantities", err)
		}
		if sum > expectedQuantity {
			return nil, fmt.Errorf("%w: sum %d exceeds expected quantity %d", ErrMilestoneQuantityExceeded, sum, expectedQuantity)
		}
		total = sum

		out[i] = Milestone{
			id:             id,
			obligationID:   obligationID,
			sequence:       in.Sequence,
			name:           name,
			targetQuantity: in.TargetQuantity,
			dueAt:          dueAt,
			completedAt:    completedAt,
			status:         status,
			evidenceRef:    evidenceRef,
		}
		prevSeq = in.Sequence
		prevDue = dueAt
	}

	return out, nil
}

func cloneMilestones(src []Milestone) []Milestone {
	if len(src) == 0 {
		return nil
	}
	dst := make([]Milestone, len(src))
	copy(dst, src)
	return dst
}
