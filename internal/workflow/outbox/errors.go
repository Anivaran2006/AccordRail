package outbox

import (
	"errors"
	"strings"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

const maxLastErrorLen = 1024

var (
	// ErrIdempotencyConflict is returned when an idempotency key is reused with different event data.
	ErrIdempotencyConflict = errors.New("outbox idempotency key conflict")
	// ErrLeaseLost is returned when an event's processing lease is no longer owned by the worker.
	ErrLeaseLost = errors.New("outbox processing lease lost")
	// ErrNoHandler is returned when no handler is registered for an event type.
	ErrNoHandler = errors.New("no outbox handler registered for event type")
	// ErrInvalidEvent is returned when an event fails validation before insertion.
	ErrInvalidEvent = errors.New("invalid outbox event")
)

// sanitizeError converts an error into a bounded, single-line, redacted summary
// suitable for persisting in outbox_events.last_error.
func sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(logging.SanitizeString(err.Error()))
	if msg == "" {
		return ""
	}
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > maxLastErrorLen {
		return msg[:maxLastErrorLen-3] + "..."
	}
	return msg
}
