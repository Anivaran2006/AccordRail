package outbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Raizeo/AccordRail/internal/events"
)

// ErrEnvelopeMetadataMismatch identifies conflicting envelope and outbox metadata.
var ErrEnvelopeMetadataMismatch = errors.New("outbox envelope metadata mismatch")

const (
	persistedEnvelopeDiscriminatorKey     = "_accordrail_envelope"
	persistedEnvelopeDiscriminatorFormat  = "accordrail.event-envelope"
	persistedEnvelopeDiscriminatorVersion = 1
)

// NewEventFromEnvelope converts a validated envelope into the existing outbox
// NewEvent representation. The complete envelope is stored in Payload, while
// duplicated routing fields are stored in their existing outbox columns.
func NewEventFromEnvelope(envelope events.Envelope, maxAttempts int) (NewEvent, error) {
	if err := envelope.Validate(); err != nil {
		return NewEvent{}, err
	}
	encoded, err := envelope.Encode()
	if err != nil {
		return NewEvent{}, err
	}
	persistedPayload, err := addPersistedEnvelopeDiscriminator(encoded)
	if err != nil {
		return NewEvent{}, err
	}

	var organizationID *string
	if envelope.OrganizationID != nil {
		organization := *envelope.OrganizationID
		organizationID = &organization
	}

	newEvent := NewEvent{
		OrganizationID: organizationID,
		EventType:      envelope.EventType,
		AggregateType:  envelope.AggregateType,
		AggregateID:    envelope.AggregateID,
		IdempotencyKey: envelope.EventID,
		Payload:        persistedPayload,
		MaxAttempts:    maxAttempts,
	}
	if err := validateNewEvent(newEvent); err != nil {
		return NewEvent{}, err
	}
	return newEvent, nil
}

// DecodeEnvelope decodes an envelope from a persisted outbox event.
// The boolean reports whether the payload was positively identified as a
// durable envelope. Legacy payloads return a compatibility envelope with:
// - EventID derived from the database row ID
// - OccurredAt derived from the database row CreatedAt
// This fallback EventID is a compatibility identity, not a producer-supplied ID.
func DecodeEnvelope(event Event) (events.Envelope, bool, error) {
	identified, err := identifyEnvelopePayload(event.Payload)
	if err != nil {
		return events.Envelope{}, identified, err
	}
	if !identified {
		compatibility, err := legacyEnvelope(event)
		if err != nil {
			return events.Envelope{}, false, err
		}
		return compatibility, false, nil
	}

	envelope, err := events.Decode(event.Payload)
	if err != nil {
		return events.Envelope{}, true, err
	}
	if err := validateEnvelopeMetadata(event, envelope); err != nil {
		return events.Envelope{}, true, err
	}
	return envelope, true, nil
}

// EnvelopeFromEvent is an explicit-name convenience wrapper around DecodeEnvelope.
func EnvelopeFromEvent(event Event) (events.Envelope, bool, error) {
	return DecodeEnvelope(event)
}

// DecodeEnvelope decodes envelope data for a persisted Event.
func (event Event) DecodeEnvelope() (events.Envelope, bool, error) {
	return DecodeEnvelope(event)
}

// identifyEnvelopePayload recognizes only the reserved persisted-envelope
// discriminator. Envelope-like legacy fields and schema_version values alone
// do not identify an envelope.
func identifyEnvelopePayload(payload json.RawMessage) (bool, error) {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return false, fmt.Errorf("%w: payload is required", ErrInvalidEvent)
	}
	if trimmed[0] != '{' {
		return false, nil
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var object map[string]json.RawMessage
	if err := decoder.Decode(&object); err != nil {
		return false, nil
	}
	if object == nil {
		return false, nil
	}
	rawDiscriminator, exists := object[persistedEnvelopeDiscriminatorKey]
	if !exists {
		return false, nil
	}

	var discriminator struct {
		Format  *string `json:"format"`
		Version *uint16 `json:"version"`
	}
	if err := json.Unmarshal(rawDiscriminator, &discriminator); err != nil ||
		discriminator.Format == nil ||
		discriminator.Version == nil ||
		*discriminator.Format != persistedEnvelopeDiscriminatorFormat ||
		*discriminator.Version != persistedEnvelopeDiscriminatorVersion {
		return true, fmt.Errorf("%w: malformed persisted envelope discriminator", events.ErrInvalidEnvelope)
	}
	return true, nil
}

func addPersistedEnvelopeDiscriminator(envelopeJSON []byte) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(envelopeJSON, &object); err != nil {
		return nil, fmt.Errorf("%w: encode persisted envelope", events.ErrInvalidEnvelope)
	}
	discriminator, err := json.Marshal(struct {
		Format  string `json:"format"`
		Version uint16 `json:"version"`
	}{
		Format:  persistedEnvelopeDiscriminatorFormat,
		Version: persistedEnvelopeDiscriminatorVersion,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: encode persisted envelope discriminator", events.ErrInvalidEnvelope)
	}
	object[persistedEnvelopeDiscriminatorKey] = discriminator

	persisted, err := json.Marshal(object)
	if err != nil {
		return nil, fmt.Errorf("%w: encode persisted envelope", events.ErrInvalidEnvelope)
	}
	return persisted, nil
}

func legacyEnvelope(event Event) (events.Envelope, error) {
	if event.Payload == nil {
		return events.Envelope{}, fmt.Errorf("%w: legacy payload is required", ErrInvalidEvent)
	}
	envelope := events.Envelope{
		SchemaVersion:  events.SchemaVersionV1,
		EventID:        event.ID,
		EventType:      event.EventType,
		AggregateType:  event.AggregateType,
		AggregateID:    event.AggregateID,
		OrganizationID: copyStringPointer(event.OrganizationID),
		OccurredAt:     event.CreatedAt,
		Payload:        event.Payload,
	}
	if err := envelope.Validate(); err != nil {
		return events.Envelope{}, fmt.Errorf("legacy compatibility envelope: %w", err)
	}
	return envelope, nil
}

func validateEnvelopeMetadata(event Event, envelope events.Envelope) error {
	if event.EventType != envelope.EventType {
		return fmt.Errorf("%w: event_type outbox=%q envelope=%q",
			ErrEnvelopeMetadataMismatch, event.EventType, envelope.EventType)
	}
	if event.AggregateType != envelope.AggregateType {
		return fmt.Errorf("%w: aggregate_type outbox=%q envelope=%q",
			ErrEnvelopeMetadataMismatch, event.AggregateType, envelope.AggregateType)
	}
	if event.AggregateID != envelope.AggregateID {
		return fmt.Errorf("%w: aggregate_id outbox=%q envelope=%q",
			ErrEnvelopeMetadataMismatch, event.AggregateID, envelope.AggregateID)
	}

	if event.OrganizationID == nil || envelope.OrganizationID == nil {
		if event.OrganizationID != nil || envelope.OrganizationID != nil {
			return fmt.Errorf("%w: organization_id outbox and envelope differ",
				ErrEnvelopeMetadataMismatch)
		}
	} else if *event.OrganizationID != *envelope.OrganizationID {
		return fmt.Errorf("%w: organization_id outbox=%q envelope=%q",
			ErrEnvelopeMetadataMismatch, *event.OrganizationID, *envelope.OrganizationID)
	}

	if event.IdempotencyKey != "" && event.IdempotencyKey != envelope.EventID {
		return fmt.Errorf("%w: idempotency_key outbox=%q envelope_event_id=%q",
			ErrEnvelopeMetadataMismatch, event.IdempotencyKey, envelope.EventID)
	}
	return nil
}

func copyStringPointer(value *string) *string {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
