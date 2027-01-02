package inbox

import "errors"

var (
	// ErrInvalidEntry is returned when an inbox entry has missing, malformed,
	// or out-of-bounds consumer/event identifiers, organization_id, or retention.
	ErrInvalidEntry = errors.New("inbox: invalid entry")

	// ErrNilTransaction is returned when a transaction-scoped inbox operation is
	// called with a nil pgx.Tx.
	ErrNilTransaction = errors.New("inbox: transaction is required")
)
