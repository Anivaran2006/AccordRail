package audit

import "errors"

var (
	// ErrInvalidEvent indicates an audit event failed structural or identifier validation.
	ErrInvalidEvent = errors.New("invalid audit event")

	// ErrInvalidMetadata indicates audit metadata is malformed, exceeds depth bounds,
	// or contains invalid keys or non-JSON-serializable values.
	ErrInvalidMetadata = errors.New("invalid audit metadata")

	// ErrMetadataTooLarge indicates serialized audit metadata exceeds MaxMetadataBytes.
	ErrMetadataTooLarge = errors.New("audit metadata exceeds size limit")

	// ErrSensitiveMetadata indicates audit metadata contains a credential-like key or value.
	ErrSensitiveMetadata = errors.New("audit metadata contains sensitive credential-like content")

	// ErrInvalidArgument indicates a missing pool, nil transaction, blank query parameter,
	// or invalid list filter.
	ErrInvalidArgument = errors.New("audit store: invalid argument")

	// ErrDuplicateEvent indicates an audit event with the same ID already exists.
	ErrDuplicateEvent = errors.New("audit store: duplicate event id")

	// ErrNotFound indicates the requested audit event does not exist for the organization.
	ErrNotFound = errors.New("audit store: event not found")
)
