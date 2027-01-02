package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// SchemaVersion identifies the envelope schema major version.
type SchemaVersion uint16

const SchemaVersionV1 SchemaVersion = 1

// Envelope is the transport-neutral contract shared by event producers and
// consumers. Payload remains opaque to this package except that it must be a
// JSON object.
type Envelope struct {
	SchemaVersion  SchemaVersion   `json:"schema_version"`
	EventID        string          `json:"event_id"`
	EventType      string          `json:"event_type"`
	AggregateType  string          `json:"aggregate_type"`
	AggregateID    string          `json:"aggregate_id"`
	OrganizationID *string         `json:"organization_id,omitempty"`
	OccurredAt     time.Time       `json:"occurred_at"`
	Payload        json.RawMessage `json:"payload"`
}

// NewEnvelope creates an envelope using schema version 1.
func NewEnvelope(
	eventID string,
	eventType string,
	aggregateType string,
	aggregateID string,
	organizationID *string,
	occurredAt time.Time,
	payload json.RawMessage,
) (Envelope, error) {
	var normalizedOrganizationID *string
	if organizationID != nil {
		organization := *organizationID
		normalizedOrganizationID = &organization
	}

	envelope := Envelope{
		SchemaVersion:  SchemaVersionV1,
		EventID:        eventID,
		EventType:      eventType,
		AggregateType:  aggregateType,
		AggregateID:    aggregateID,
		OrganizationID: normalizedOrganizationID,
		OccurredAt:     occurredAt.UTC().Round(0),
		Payload:        payload,
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, err
	}
	canonicalPayload, err := normalizePayload(envelope.Payload)
	if err != nil {
		return Envelope{}, err
	}
	envelope.Payload = canonicalPayload
	return envelope, nil
}

// Validate checks required fields and the supported schema version.
func (e Envelope) Validate() error {
	if e.SchemaVersion == 0 {
		return fmt.Errorf("%w: schema_version is required", ErrInvalidEnvelope)
	}
	if e.SchemaVersion != SchemaVersionV1 {
		return fmt.Errorf("%w: %d", ErrUnsupportedSchemaVersion, e.SchemaVersion)
	}

	fields := []struct {
		name  string
		value string
	}{
		{name: "event_id", value: e.EventID},
		{name: "event_type", value: e.EventType},
		{name: "aggregate_type", value: e.AggregateType},
		{name: "aggregate_id", value: e.AggregateID},
	}
	for _, field := range fields {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("%w: %s is required", ErrInvalidEnvelope, field.name)
		}
	}
	if e.OrganizationID != nil && strings.TrimSpace(*e.OrganizationID) == "" {
		return fmt.Errorf("%w: organization_id cannot be blank", ErrInvalidEnvelope)
	}
	if e.OccurredAt.IsZero() {
		return fmt.Errorf("%w: occurred_at is required", ErrInvalidEnvelope)
	}
	if _, err := normalizePayload(e.Payload); err != nil {
		return err
	}
	return nil
}

// Encode serializes the envelope deterministically with standard library JSON.
func (e Envelope) Encode() ([]byte, error) {
	if err := e.Validate(); err != nil {
		return nil, err
	}

	copyEnvelope := e
	copyEnvelope.OccurredAt = e.OccurredAt.UTC().Round(0)
	canonicalPayload, err := normalizePayload(e.Payload)
	if err != nil {
		return nil, err
	}
	copyEnvelope.Payload = canonicalPayload

	encoded, err := json.Marshal(struct {
		SchemaVersion  SchemaVersion   `json:"schema_version"`
		EventID        string          `json:"event_id"`
		EventType      string          `json:"event_type"`
		AggregateType  string          `json:"aggregate_type"`
		AggregateID    string          `json:"aggregate_id"`
		OrganizationID *string         `json:"organization_id,omitempty"`
		OccurredAt     time.Time       `json:"occurred_at"`
		Payload        json.RawMessage `json:"payload"`
	}{
		SchemaVersion:  copyEnvelope.SchemaVersion,
		EventID:        copyEnvelope.EventID,
		EventType:      copyEnvelope.EventType,
		AggregateType:  copyEnvelope.AggregateType,
		AggregateID:    copyEnvelope.AggregateID,
		OrganizationID: copyEnvelope.OrganizationID,
		OccurredAt:     copyEnvelope.OccurredAt,
		Payload:        copyEnvelope.Payload,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: encode JSON: %v", ErrInvalidEnvelope, err)
	}
	return encoded, nil
}

// MarshalJSON makes json.Marshal use the validated envelope encoder.
func (e Envelope) MarshalJSON() ([]byte, error) {
	return e.Encode()
}

// UnmarshalJSON makes json.Unmarshal use the compatible top-level decoder.
func (e *Envelope) UnmarshalJSON(data []byte) error {
	if e == nil {
		return fmt.Errorf("%w: cannot unmarshal into nil Envelope", ErrInvalidEnvelope)
	}
	decoded, err := Decode(data)
	if err != nil {
		return err
	}
	*e = decoded
	return nil
}

// Decode parses an envelope JSON object. Unknown top-level fields are ignored.
func Decode(data []byte) (Envelope, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return Envelope{}, fmt.Errorf("%w: envelope JSON is empty", ErrInvalidEnvelope)
	}
	if trimmed[0] != '{' {
		return Envelope{}, fmt.Errorf("%w: envelope must be a JSON object", ErrInvalidEnvelope)
	}

	var wire struct {
		SchemaVersion  *SchemaVersion  `json:"schema_version"`
		EventID        *string         `json:"event_id"`
		EventType      *string         `json:"event_type"`
		AggregateType  *string         `json:"aggregate_type"`
		AggregateID    *string         `json:"aggregate_id"`
		OrganizationID *string         `json:"organization_id"`
		OccurredAt     *time.Time      `json:"occurred_at"`
		Payload        json.RawMessage `json:"payload"`
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(&wire); err != nil {
		return Envelope{}, fmt.Errorf("%w: decode JSON: %v", ErrInvalidEnvelope, err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err == nil {
			return Envelope{}, fmt.Errorf("%w: envelope must contain a single JSON object", ErrInvalidEnvelope)
		}
		return Envelope{}, fmt.Errorf("%w: decode trailing JSON: %v", ErrInvalidEnvelope, err)
	}

	if wire.SchemaVersion == nil {
		return Envelope{}, fmt.Errorf("%w: schema_version is required", ErrInvalidEnvelope)
	}
	if *wire.SchemaVersion != SchemaVersionV1 {
		return Envelope{}, fmt.Errorf("%w: %d", ErrUnsupportedSchemaVersion, *wire.SchemaVersion)
	}
	if wire.EventID == nil {
		return Envelope{}, fmt.Errorf("%w: event_id is required", ErrInvalidEnvelope)
	}
	if wire.EventType == nil {
		return Envelope{}, fmt.Errorf("%w: event_type is required", ErrInvalidEnvelope)
	}
	if wire.AggregateType == nil {
		return Envelope{}, fmt.Errorf("%w: aggregate_type is required", ErrInvalidEnvelope)
	}
	if wire.AggregateID == nil {
		return Envelope{}, fmt.Errorf("%w: aggregate_id is required", ErrInvalidEnvelope)
	}
	if wire.OccurredAt == nil {
		return Envelope{}, fmt.Errorf("%w: occurred_at is required", ErrInvalidEnvelope)
	}

	envelope := Envelope{
		SchemaVersion:  *wire.SchemaVersion,
		EventID:        *wire.EventID,
		EventType:      *wire.EventType,
		AggregateType:  *wire.AggregateType,
		AggregateID:    *wire.AggregateID,
		OrganizationID: wire.OrganizationID,
		OccurredAt:     wire.OccurredAt.UTC().Round(0),
		Payload:        wire.Payload,
	}
	if err := envelope.Validate(); err != nil {
		return Envelope{}, err
	}
	canonicalPayload, err := normalizePayload(envelope.Payload)
	if err != nil {
		return Envelope{}, err
	}
	envelope.Payload = canonicalPayload
	return envelope, nil
}

func normalizePayload(payload json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: payload is required", ErrInvalidEnvelope)
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, fmt.Errorf("%w: payload must be valid JSON object", ErrInvalidEnvelope)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: payload must contain a single JSON value", ErrInvalidEnvelope)
	}
	object, ok := value.(map[string]any)
	if !ok || object == nil {
		return nil, fmt.Errorf("%w: payload must be a JSON object", ErrInvalidEnvelope)
	}

	canonical, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%w: normalize payload JSON", ErrInvalidEnvelope)
	}
	return json.RawMessage(canonical), nil
}
