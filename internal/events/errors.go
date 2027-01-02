package events

import "errors"

var (
	// ErrInvalidEnvelope identifies a missing or malformed event envelope.
	ErrInvalidEnvelope = errors.New("events: invalid envelope")

	// ErrUnsupportedSchemaVersion identifies a schema version this decoder
	// does not support.
	ErrUnsupportedSchemaVersion = errors.New("events: unsupported envelope schema version")
)
