package outbox

import (
	"errors"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

const maxLastErrorLen = 1024

var (
	// ErrIdempotencyConflict is returned when Enqueue sees an existing row with the
	// same idempotency_key but different event attributes or payload.
	ErrIdempotencyConflict = errors.New("outbox idempotency key conflict")

	// ErrLeaseLost is returned when Ack or Fail no longer owns the processing lease
	// for the event (e.g. lease expired and another worker reclaimed or dead-lettered it).
	ErrLeaseLost = errors.New("outbox processing lease lost")

	// ErrNoHandler is returned when no handler is explicitly registered for an event_type.
	ErrNoHandler = errors.New("no outbox handler registered for event type")

	// ErrInvalidEvent is returned when NewEvent fails validation before database insert.
	ErrInvalidEvent = errors.New("invalid outbox event")

	// ErrNotFound is returned when the requested outbox event does not exist.
	ErrNotFound = errors.New("outbox event not found")

	// ErrNotDeadLetter is returned when a replay is requested for an event that is
	// not currently in dead_letter status.
	ErrNotDeadLetter = errors.New("outbox event is not in dead_letter status")

	// ErrInvalidReplayRequest is returned when a replay request is missing required
	// operator identity or reason metadata.
	ErrInvalidReplayRequest = errors.New("invalid outbox replay request")
)

// sanitizeError converts an error into a bounded, single-line, redacted summary
// suitable for persisting in outbox_events.last_error.
func sanitizeError(err error) string {
	if err == nil {
		return ""
	}
	return logging.Sanitize(err.Error(), maxLastErrorLen)
}
