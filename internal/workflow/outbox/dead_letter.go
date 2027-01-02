package outbox

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

const (
	// DefaultDeadLetterLimit is used when DeadLetterFilter.Limit is zero.
	DefaultDeadLetterLimit = 50
	// MaxDeadLetterLimit is the maximum page size for dead-letter inspection.
	MaxDeadLetterLimit = 200
	// MaxReplayReasonLen bounds the operator-supplied replay reason.
	MaxReplayReasonLen = 1024
)

// DeadLetterFilter constrains paginated dead-letter inspection queries.
type DeadLetterFilter struct {
	OrganizationID *string
	EventType      string
	AggregateType  string
	Limit          int
	Offset         int
}

// DeadLetterRecord is a safe diagnostic projection of a dead-letter outbox event.
// It intentionally omits raw payload bytes and sanitizes error text.
type DeadLetterRecord struct {
	ID               string
	OrganizationID   *string
	EventType        string
	AggregateType    string
	AggregateID      string
	IdempotencyKey   string
	Status           Status
	Attempts         int
	MaxAttempts      int
	LastError        *string
	PayloadSizeBytes int
	CreatedAt        time.Time
	NextAttemptAt    time.Time
}

// DeadLetterPage contains a page of safe dead-letter diagnostic records.
type DeadLetterPage struct {
	Records []DeadLetterRecord
	HasMore bool
}

// ReplayRequest identifies the dead-letter event to replay and the operator
// identity and reason recorded in the audit trail.
type ReplayRequest struct {
	EventID    string
	OperatorID string
	Reason     string
}

func validateDeadLetterFilter(filter DeadLetterFilter) (int, int, error) {
	if filter.Limit < 0 || filter.Limit > MaxDeadLetterLimit {
		return 0, 0, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidReplayRequest, MaxDeadLetterLimit)
	}
	if filter.Offset < 0 {
		return 0, 0, fmt.Errorf("%w: offset cannot be negative", ErrInvalidReplayRequest)
	}
	if filter.OrganizationID != nil && strings.TrimSpace(*filter.OrganizationID) == "" {
		return 0, 0, fmt.Errorf("%w: organization_id cannot be blank", ErrInvalidReplayRequest)
	}
	limit := filter.Limit
	if limit == 0 {
		limit = DefaultDeadLetterLimit
	}
	return limit, filter.Offset, nil
}

func validateReplayRequest(req ReplayRequest) error {
	if strings.TrimSpace(req.EventID) == "" {
		return fmt.Errorf("%w: event_id is required", ErrInvalidReplayRequest)
	}
	if strings.TrimSpace(req.OperatorID) == "" {
		return fmt.Errorf("%w: operator_id is required", ErrInvalidReplayRequest)
	}
	if strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: reason is required", ErrInvalidReplayRequest)
	}
	if len(req.Reason) > MaxReplayReasonLen {
		return fmt.Errorf("%w: reason exceeds maximum length of %d bytes", ErrInvalidReplayRequest, MaxReplayReasonLen)
	}
	return nil
}

func sanitizeDiagnosticError(raw *string) *string {
	if raw == nil {
		return nil
	}
	cleaned := logging.Sanitize(*raw, maxLastErrorLen)
	if cleaned == "" {
		return nil
	}
	return &cleaned
}

func newAuditEventID(outboxEventID string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("outbox-replay-%s-%d", outboxEventID, time.Now().UTC().UnixNano())
	}
	return fmt.Sprintf("outbox-replay-%s-%s", outboxEventID, hex.EncodeToString(buf[:]))
}
