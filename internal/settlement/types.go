// Package settlement models pure, deterministic settlement-basis calculation
// and guarded settlement-instruction approval transitions.
//
// The package performs no I/O, reads no clock, and uses no floating-point
// arithmetic. Monetary amounts reuse internal/platform/money.Money, and all
// timestamps must be explicitly provided in UTC.
package settlement

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/money"
)

// Status represents a lifecycle state of a settlement instruction.
// Names align with docs/architecture/domain-model.md section 12.2.
type Status string

const (
	StatusDraft           Status = "draft"
	StatusPendingApproval Status = "pending_approval"
	StatusApproved        Status = "approved"
	StatusReadyForHandoff Status = "ready_for_handoff"
	StatusHandedOff       Status = "handed_off"
	StatusConfirmed       Status = "confirmed"
	StatusFailed          Status = "failed"
	StatusCancelled       Status = "cancelled"
)

// Valid reports whether s is a known settlement instruction status.
func (s Status) Valid() bool {
	switch s {
	case StatusDraft,
		StatusPendingApproval,
		StatusApproved,
		StatusReadyForHandoff,
		StatusHandedOff,
		StatusConfirmed,
		StatusFailed,
		StatusCancelled:
		return true
	default:
		return false
	}
}

// IsTerminal reports whether no further lifecycle transitions are allowed from s.
func (s Status) IsTerminal() bool {
	return s == StatusConfirmed || s == StatusFailed || s == StatusCancelled
}

// Typed sentinel errors returned by this package. Match with errors.Is.
var (
	ErrInvalidInstruction    = errors.New("settlement: invalid instruction")
	ErrInvalidBasis          = errors.New("settlement: invalid settlement basis")
	ErrInvalidParties        = errors.New("settlement: invalid payer or beneficiary organization")
	ErrInvalidIdempotencyKey = errors.New("settlement: invalid idempotency key")
	ErrInvalidTimestamp      = errors.New("settlement: timestamp must be non-zero UTC")
	ErrInvalidCurrency       = money.ErrInvalidCurrency
	ErrCurrencyMismatch      = money.ErrCurrencyMismatch
	ErrOverflow              = money.ErrOverflow
	ErrNegativeAmount        = errors.New("settlement: amount must not be negative")
	ErrNegativeNetAmount     = errors.New("settlement: net amount must not be negative")
	ErrUnresolvedDiscrepancy = errors.New("settlement: unresolved blocking discrepancy")
	ErrMissingActor          = errors.New("settlement: actor attribution is required")
	ErrSelfApproval          = errors.New("settlement: self-approval violates separation of duties")
	ErrInvalidTransition     = errors.New("settlement: invalid status transition")
	ErrImmutableInstruction  = errors.New("settlement: instruction is immutable in its current state")
	ErrInvalidReplacement    = errors.New("settlement: invalid replacement instruction")
)

// Adjustment represents an explicit signed adjustment applied to a gross
// settlement basis (negative for credits/deductions, positive for surcharges).
type Adjustment struct {
	ID            string      `json:"id"`
	Reason        string      `json:"reason"`
	Amount        money.Money `json:"amount"`
	ResolutionRef string      `json:"resolution_ref,omitempty"`
}

// DiscrepancyRef links a reconciliation discrepancy to a settlement basis.
// A blocking discrepancy without a ResolutionRef prevents approval unless an
// explicit override reference is supplied during the approval transition.
type DiscrepancyRef struct {
	ID            string `json:"id"`
	Blocking      bool   `json:"blocking"`
	ResolutionRef string `json:"resolution_ref,omitempty"`
}

// SettlementBasis holds the approved commercial inputs used to compute an exact
// net settlement amount.
type SettlementBasis struct {
	GrossAmount   money.Money      `json:"gross_amount"`
	Adjustments   []Adjustment     `json:"adjustments,omitempty"`
	Discrepancies []DiscrepancyRef `json:"discrepancies,omitempty"`
	CalculatedAt  time.Time        `json:"calculated_at"`
}

// BasisResult captures the deterministic result of evaluating a SettlementBasis.
type BasisResult struct {
	NetAmount             money.Money `json:"net_amount"`
	AdjustmentTotal       money.Money `json:"adjustment_total"`
	ZeroNetSettled        bool        `json:"zero_net_settled"`
	UnresolvedBlockingIDs []string    `json:"unresolved_blocking_ids,omitempty"`
}

// CalculateBasis validates the settlement basis and computes its exact net
// amount using integer minor-unit arithmetic.
func CalculateBasis(basis SettlementBasis) (BasisResult, error) {
	if err := validateUTCTimestamp("calculated_at", basis.CalculatedAt); err != nil {
		return BasisResult{}, err
	}
	if !basis.GrossAmount.Currency().IsValid() {
		return BasisResult{}, fmt.Errorf("%w: gross_amount", ErrInvalidCurrency)
	}
	if basis.GrossAmount.IsNegative() {
		return BasisResult{}, fmt.Errorf("%w: gross_amount", ErrNegativeAmount)
	}

	currency := basis.GrossAmount.Currency()
	adjTotal, err := money.New(0, currency)
	if err != nil {
		return BasisResult{}, err
	}

	seenAdj := make(map[string]struct{}, len(basis.Adjustments))
	for i, adj := range basis.Adjustments {
		id := strings.TrimSpace(adj.ID)
		if id == "" {
			return BasisResult{}, fmt.Errorf("%w: adjustment[%d] id is required", ErrInvalidBasis, i)
		}
		if _, dup := seenAdj[id]; dup {
			return BasisResult{}, fmt.Errorf("%w: duplicate adjustment id %q", ErrInvalidBasis, id)
		}
		seenAdj[id] = struct{}{}

		if strings.TrimSpace(adj.Reason) == "" {
			return BasisResult{}, fmt.Errorf("%w: adjustment %q reason is required", ErrInvalidBasis, id)
		}
		if !adj.Amount.Currency().IsValid() {
			return BasisResult{}, fmt.Errorf("%w: adjustment %q", ErrInvalidCurrency, id)
		}
		if adj.Amount.Currency() != currency {
			return BasisResult{}, fmt.Errorf(
				"%w: adjustment %q uses %s, basis uses %s",
				ErrCurrencyMismatch,
				id,
				adj.Amount.Currency().Code(),
				currency.Code(),
			)
		}
		adjTotal, err = adjTotal.Add(adj.Amount)
		if err != nil {
			return BasisResult{}, fmt.Errorf("settlement: sum adjustment %q: %w", id, err)
		}
	}

	net, err := basis.GrossAmount.Add(adjTotal)
	if err != nil {
		return BasisResult{}, fmt.Errorf("settlement: calculate net amount: %w", err)
	}
	if net.IsNegative() {
		return BasisResult{}, fmt.Errorf("%w: %s %s", ErrNegativeNetAmount, net.String(), currency.Code())
	}

	seenDisc := make(map[string]struct{}, len(basis.Discrepancies))
	var unresolved []string
	for i, disc := range basis.Discrepancies {
		id := strings.TrimSpace(disc.ID)
		if id == "" {
			return BasisResult{}, fmt.Errorf("%w: discrepancy[%d] id is required", ErrInvalidBasis, i)
		}
		if _, dup := seenDisc[id]; dup {
			return BasisResult{}, fmt.Errorf("%w: duplicate discrepancy id %q", ErrInvalidBasis, id)
		}
		seenDisc[id] = struct{}{}
		if disc.Blocking && strings.TrimSpace(disc.ResolutionRef) == "" {
			unresolved = append(unresolved, id)
		}
	}

	return BasisResult{
		NetAmount:             net,
		AdjustmentTotal:       adjTotal,
		ZeroNetSettled:        net.IsZero(),
		UnresolvedBlockingIDs: unresolved,
	}, nil
}

func cloneBasis(basis SettlementBasis) SettlementBasis {
	cloned := SettlementBasis{
		GrossAmount:  basis.GrossAmount,
		CalculatedAt: basis.CalculatedAt.UTC().Round(0),
	}
	if len(basis.Adjustments) > 0 {
		cloned.Adjustments = make([]Adjustment, len(basis.Adjustments))
		for i, adj := range basis.Adjustments {
			cloned.Adjustments[i] = Adjustment{
				ID:            strings.TrimSpace(adj.ID),
				Reason:        strings.TrimSpace(adj.Reason),
				Amount:        adj.Amount,
				ResolutionRef: strings.TrimSpace(adj.ResolutionRef),
			}
		}
	}
	if len(basis.Discrepancies) > 0 {
		cloned.Discrepancies = make([]DiscrepancyRef, len(basis.Discrepancies))
		for i, disc := range basis.Discrepancies {
			cloned.Discrepancies[i] = DiscrepancyRef{
				ID:            strings.TrimSpace(disc.ID),
				Blocking:      disc.Blocking,
				ResolutionRef: strings.TrimSpace(disc.ResolutionRef),
			}
		}
	}
	return cloned
}

func validateUTCTimestamp(field string, ts time.Time) error {
	if ts.IsZero() {
		return fmt.Errorf("%w: %s is required", ErrInvalidTimestamp, field)
	}
	if _, offset := ts.Zone(); offset != 0 {
		return fmt.Errorf("%w: %s must be UTC", ErrInvalidTimestamp, field)
	}
	return nil
}

func validateIdempotencyKey(key string) (string, error) {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return "", fmt.Errorf("%w: key is required", ErrInvalidIdempotencyKey)
	}
	if len(trimmed) > 128 {
		return "", fmt.Errorf("%w: key exceeds 128 characters", ErrInvalidIdempotencyKey)
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c <= 0x20 || c == 0x7f {
			return "", fmt.Errorf("%w: key must not contain whitespace or control characters", ErrInvalidIdempotencyKey)
		}
	}
	return trimmed, nil
}
