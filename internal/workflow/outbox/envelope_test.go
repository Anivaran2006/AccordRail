package outbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/events"
)

func validEnvelope(t *testing.T) events.Envelope {
	t.Helper()
	envelope, err := events.NewEnvelope(
		"evt-123",
		"invoice.created",
		"invoice",
		"inv-123",
		nil,
		time.Date(2027, time.January, 1, 12, 30, 0, 0, time.UTC),
		json.RawMessage(`{"amount":100,"currency":"USD"}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() error = %v", err)
	}
	return envelope
}

func TestNewEventFromEnvelope(t *testing.T) {
	t.Run("valid envelope maps fields", func(t *testing.T) {
		envelope := validEnvelope(t)
		newEvent, err := NewEventFromEnvelope(envelope, 7)
		if err != nil {
			t.Fatalf("NewEventFromEnvelope() error = %v", err)
		}
		if newEvent.EventType != envelope.EventType {
			t.Fatalf("EventType = %q, want %q", newEvent.EventType, envelope.EventType)
		}
		if newEvent.AggregateType != envelope.AggregateType {
			t.Fatalf("AggregateType = %q, want %q", newEvent.AggregateType, envelope.AggregateType)
		}
		if newEvent.AggregateID != envelope.AggregateID {
			t.Fatalf("AggregateID = %q, want %q", newEvent.AggregateID, envelope.AggregateID)
		}
		if newEvent.IdempotencyKey != envelope.EventID {
			t.Fatalf("IdempotencyKey = %q, want envelope EventID %q", newEvent.IdempotencyKey, envelope.EventID)
		}
		if newEvent.OrganizationID != nil {
			t.Fatalf("OrganizationID = %v, want nil", newEvent.OrganizationID)
		}
		if newEvent.MaxAttempts != 7 {
			t.Fatalf("MaxAttempts = %d, want 7", newEvent.MaxAttempts)
		}
		var persisted map[string]json.RawMessage
		if err := json.Unmarshal(newEvent.Payload, &persisted); err != nil {
			t.Fatalf("unmarshal persisted payload: %v", err)
		}
		rawDiscriminator, exists := persisted[persistedEnvelopeDiscriminatorKey]
		if !exists {
			t.Fatalf("persisted payload lacks %q discriminator", persistedEnvelopeDiscriminatorKey)
		}
		var discriminator struct {
			Format  string `json:"format"`
			Version uint16 `json:"version"`
		}
		if err := json.Unmarshal(rawDiscriminator, &discriminator); err != nil {
			t.Fatalf("unmarshal persisted discriminator: %v", err)
		}
		if discriminator.Format != persistedEnvelopeDiscriminatorFormat ||
			discriminator.Version != persistedEnvelopeDiscriminatorVersion {
			t.Fatalf("discriminator = %#v, want format=%q version=%d",
				discriminator, persistedEnvelopeDiscriminatorFormat, persistedEnvelopeDiscriminatorVersion)
		}

		decoded, err := events.Decode(newEvent.Payload)
		if err != nil {
			t.Fatalf("Decode() stored envelope error = %v", err)
		}
		if decoded.EventID != envelope.EventID {
			t.Fatalf("stored envelope EventID = %q, want %q", decoded.EventID, envelope.EventID)
		}
	})

	t.Run("database row ID remains distinct", func(t *testing.T) {
		envelope := validEnvelope(t)
		newEvent, err := NewEventFromEnvelope(envelope, 3)
		if err != nil {
			t.Fatalf("NewEventFromEnvelope() error = %v", err)
		}
		if newEvent.IdempotencyKey != "evt-123" {
			t.Fatalf("IdempotencyKey = %q, want evt-123", newEvent.IdempotencyKey)
		}

		row := Event{
			ID:             "db-row-uuid",
			EventType:      envelope.EventType,
			AggregateType:  envelope.AggregateType,
			AggregateID:    envelope.AggregateID,
			IdempotencyKey: newEvent.IdempotencyKey,
			Payload:        newEvent.Payload,
		}
		decoded, isEnvelope, err := DecodeEnvelope(row)
		if err != nil {
			t.Fatalf("DecodeEnvelope() error = %v", err)
		}
		if !isEnvelope {
			t.Fatal("DecodeEnvelope() did not identify the envelope")
		}
		if decoded.EventID == row.ID {
			t.Fatalf("Envelope EventID unexpectedly equals database row ID %q", row.ID)
		}
		if decoded.EventID != "evt-123" {
			t.Fatalf("Envelope EventID = %q, want evt-123", decoded.EventID)
		}
	})

	t.Run("optional organization ID", func(t *testing.T) {
		organization := "org-123"
		envelope, err := events.NewEnvelope(
			"evt-org",
			"test.event",
			"test",
			"agg-org",
			&organization,
			time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
			json.RawMessage(`{}`),
		)
		if err != nil {
			t.Fatalf("NewEnvelope() error = %v", err)
		}
		newEvent, err := NewEventFromEnvelope(envelope, 0)
		if err != nil {
			t.Fatalf("NewEventFromEnvelope() error = %v", err)
		}
		if newEvent.OrganizationID == nil || *newEvent.OrganizationID != organization {
			t.Fatalf("OrganizationID = %v, want %q", newEvent.OrganizationID, organization)
		}
	})

	t.Run("invalid envelope", func(t *testing.T) {
		envelope := validEnvelope(t)
		envelope.EventID = " "
		if _, err := NewEventFromEnvelope(envelope, 3); !errors.Is(err, events.ErrInvalidEnvelope) {
			t.Fatalf("NewEventFromEnvelope() error = %v, want ErrInvalidEnvelope", err)
		}
	})

	t.Run("unsupported schema", func(t *testing.T) {
		envelope := validEnvelope(t)
		envelope.SchemaVersion = 2
		if _, err := NewEventFromEnvelope(envelope, 3); !errors.Is(err, events.ErrUnsupportedSchemaVersion) {
			t.Fatalf("NewEventFromEnvelope() error = %v, want ErrUnsupportedSchemaVersion", err)
		}
	})

	t.Run("negative max attempts", func(t *testing.T) {
		if _, err := NewEventFromEnvelope(validEnvelope(t), -1); !errors.Is(err, ErrInvalidEvent) {
			t.Fatalf("NewEventFromEnvelope() error = %v, want ErrInvalidEvent", err)
		}
	})
}

func TestDecodeEnvelope(t *testing.T) {
	envelope := validEnvelope(t)
	organization := "org-123"
	envelope.OrganizationID = &organization
	newEvent, err := NewEventFromEnvelope(envelope, 5)
	if err != nil {
		t.Fatalf("NewEventFromEnvelope() error = %v", err)
	}

	tests := []struct {
		name       string
		mutate     func(*Event)
		wantErr    error
		wantLegacy bool
	}{
		{
			name: "valid envelope",
			mutate: func(event *Event) {
				event.OrganizationID = &organization
			},
		},
		{
			name: "event type mismatch",
			mutate: func(event *Event) {
				event.OrganizationID = &organization
				event.EventType = "invoice.updated"
			},
			wantErr: ErrEnvelopeMetadataMismatch,
		},
		{
			name: "aggregate type mismatch",
			mutate: func(event *Event) {
				event.OrganizationID = &organization
				event.AggregateType = "order"
			},
			wantErr: ErrEnvelopeMetadataMismatch,
		},
		{
			name: "aggregate ID mismatch",
			mutate: func(event *Event) {
				event.OrganizationID = &organization
				event.AggregateID = "inv-other"
			},
			wantErr: ErrEnvelopeMetadataMismatch,
		},
		{
			name: "organization mismatch",
			mutate: func(event *Event) {
				other := "org-other"
				event.OrganizationID = &other
			},
			wantErr: ErrEnvelopeMetadataMismatch,
		},
		{
			name: "idempotency mismatch",
			mutate: func(event *Event) {
				event.OrganizationID = &organization
				event.IdempotencyKey = "different-id"
			},
			wantErr: ErrEnvelopeMetadataMismatch,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			row := Event{
				ID:             "db-row-uuid",
				OrganizationID: nil,
				EventType:      newEvent.EventType,
				AggregateType:  newEvent.AggregateType,
				AggregateID:    newEvent.AggregateID,
				IdempotencyKey: newEvent.IdempotencyKey,
				Payload:        newEvent.Payload,
				CreatedAt:      envelope.OccurredAt,
			}
			tc.mutate(&row)
			decoded, isEnvelope, err := DecodeEnvelope(row)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("DecodeEnvelope() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("DecodeEnvelope() error = %v", err)
			}
			if !isEnvelope {
				t.Fatal("DecodeEnvelope() did not identify envelope")
			}
			if decoded.EventID != envelope.EventID {
				t.Fatalf("EventID = %q, want %q", decoded.EventID, envelope.EventID)
			}
			if tc.wantLegacy {
				t.Fatal("unreachable")
			}
		})
	}
}

func TestLegacyPayloadCompatibility(t *testing.T) {
	createdAt := time.Date(2027, time.January, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		payload json.RawMessage
	}{
		{name: "schema_version only", payload: json.RawMessage(`{"amount":100,"schema_version":"business-field"}`)},
		{name: "full envelope shape without discriminator", payload: json.RawMessage(`{"schema_version":1,"event_id":"legacy-event-id","event_type":"invoice.created","aggregate_type":"invoice","aggregate_id":"inv-123","occurred_at":"2027-01-01T10:00:00Z","payload":{"amount":100}}`)},
		{name: "event_id only", payload: json.RawMessage(`{"amount":100,"event_id":"business-source-id"}`)},
		{name: "occurred_at only", payload: json.RawMessage(`{"amount":100,"occurred_at":"2027-01-01T10:00:00Z"}`)},
		{name: "schema and event ID", payload: json.RawMessage(`{"amount":100,"schema_version":"business-field","event_id":"business-source-id"}`)},
		{name: "schema and occurred at", payload: json.RawMessage(`{"amount":100,"schema_version":"business-field","occurred_at":"2027-01-01T10:00:00Z"}`)},
		{name: "event ID and occurred at", payload: json.RawMessage(`{"amount":100,"event_id":"business-source-id","occurred_at":"2027-01-01T10:00:00Z"}`)},
		{name: "schema event ID occurred at", payload: json.RawMessage(`{"amount":100,"schema_version":"business-field","event_id":"business-source-id","occurred_at":"2027-01-01T10:00:00Z"}`)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			row := Event{
				ID:             "db-row-uuid",
				EventType:      "invoice.created",
				AggregateType:  "invoice",
				AggregateID:    "inv-123",
				IdempotencyKey: "legacy-idempotency-key",
				Payload:        tc.payload,
				CreatedAt:      createdAt,
			}

			envelope, isEnvelope, err := DecodeEnvelope(row)
			if err != nil {
				t.Fatalf("DecodeEnvelope() error = %v", err)
			}
			if isEnvelope {
				t.Fatal("legacy payload was incorrectly identified as an envelope")
			}
			if envelope.EventID != row.ID {
				t.Fatalf("compatibility EventID = %q, want database row ID %q", envelope.EventID, row.ID)
			}
			if !envelope.OccurredAt.Equal(createdAt) {
				t.Fatalf("compatibility OccurredAt = %v, want %v", envelope.OccurredAt, createdAt)
			}
			if envelope.EventType != row.EventType ||
				envelope.AggregateType != row.AggregateType ||
				envelope.AggregateID != row.AggregateID {
				t.Fatalf("legacy metadata mismatch: envelope=%#v row=%#v", envelope, row)
			}
			if !bytes.Equal(envelope.Payload, row.Payload) {
				t.Fatalf("legacy payload = %s, want %s", envelope.Payload, row.Payload)
			}
		})
	}
}

func TestMalformedPersistedEnvelopeDiscriminator(t *testing.T) {
	tests := []struct {
		name    string
		payload json.RawMessage
	}{
		{name: "missing fields", payload: json.RawMessage(`{"_accordrail_envelope":{}}`)},
		{name: "wrong format", payload: json.RawMessage(`{"_accordrail_envelope":{"format":"other","version":1},"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`)},
		{name: "wrong version", payload: json.RawMessage(`{"_accordrail_envelope":{"format":"accordrail.event-envelope","version":2},"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`)},
		{name: "string discriminator", payload: json.RawMessage(`{"_accordrail_envelope":"v1","schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`)},
		{name: "null discriminator", payload: json.RawMessage(`{"_accordrail_envelope":null,"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			row := Event{
				ID:             "db-row-uuid",
				EventType:      "test",
				AggregateType:  "test",
				AggregateID:    "agg",
				IdempotencyKey: "evt",
				Payload:        tc.payload,
				CreatedAt:      time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
			}
			if _, isEnvelope, err := DecodeEnvelope(row); !errors.Is(err, events.ErrInvalidEnvelope) || !isEnvelope {
				t.Fatalf("DecodeEnvelope() isEnvelope=%v error=%v, want identified and ErrInvalidEnvelope", isEnvelope, err)
			}
		})
	}
}

func TestMalformedIdentifiedEnvelope(t *testing.T) {
	tests := []struct {
		name    string
		payload json.RawMessage
		wantErr error
	}{
		{
			name: "missing schema with complete envelope shape",
			payload: json.RawMessage(`{
				"_accordrail_envelope":{"format":"accordrail.event-envelope","version":1},
				"event_id":"evt-123",
				"event_type":"test.event",
				"aggregate_type":"test",
				"aggregate_id":"agg-123",
				"occurred_at":"2027-01-01T00:00:00Z",
				"payload":{}
			}`),
			wantErr: events.ErrInvalidEnvelope,
		},
		{
			name: "unsupported schema",
			payload: json.RawMessage(`{
				"_accordrail_envelope":{"format":"accordrail.event-envelope","version":1},
				"schema_version":2,
				"event_id":"evt-123",
				"event_type":"test.event",
				"aggregate_type":"test",
				"aggregate_id":"agg-123",
				"occurred_at":"2027-01-01T00:00:00Z",
				"payload":{}
			}`),
			wantErr: events.ErrUnsupportedSchemaVersion,
		},
		{
			name: "missing event ID",
			payload: json.RawMessage(`{
				"_accordrail_envelope":{"format":"accordrail.event-envelope","version":1},
				"schema_version":1,
				"event_type":"test.event",
				"aggregate_type":"test",
				"aggregate_id":"agg-123",
				"occurred_at":"2027-01-01T00:00:00Z",
				"payload":{}
			}`),
			wantErr: events.ErrInvalidEnvelope,
		},
		{
			name: "missing payload",
			payload: json.RawMessage(`{
				"_accordrail_envelope":{"format":"accordrail.event-envelope","version":1},
				"schema_version":1,
				"event_id":"evt-123",
				"event_type":"test.event",
				"aggregate_type":"test",
				"aggregate_id":"agg-123",
				"occurred_at":"2027-01-01T00:00:00Z"
			}`),
			wantErr: events.ErrInvalidEnvelope,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			row := Event{
				ID:             "db-row-uuid",
				EventType:      "test.event",
				AggregateType:  "test",
				AggregateID:    "agg-123",
				IdempotencyKey: "evt-123",
				Payload:        tc.payload,
				CreatedAt:      time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
			}
			if _, isEnvelope, err := DecodeEnvelope(row); !errors.Is(err, tc.wantErr) || !isEnvelope {
				t.Fatalf("DecodeEnvelope() isEnvelope=%v error=%v, want identified and %v", isEnvelope, err, tc.wantErr)
			}
		})
	}
}

func TestLargeJSONNumberPreservation(t *testing.T) {
	envelope, err := events.NewEnvelope(
		"evt-large",
		"test.event",
		"test",
		"agg-large",
		nil,
		time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
		json.RawMessage(`{"large":900719925474099312345678901234567890}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() error = %v", err)
	}
	newEvent, err := NewEventFromEnvelope(envelope, 3)
	if err != nil {
		t.Fatalf("NewEventFromEnvelope() error = %v", err)
	}
	row := Event{
		ID:             "db-row-uuid",
		EventType:      envelope.EventType,
		AggregateType:  envelope.AggregateType,
		AggregateID:    envelope.AggregateID,
		IdempotencyKey: envelope.EventID,
		Payload:        newEvent.Payload,
		CreatedAt:      envelope.OccurredAt,
	}
	decoded, isEnvelope, err := DecodeEnvelope(row)
	if err != nil {
		t.Fatalf("DecodeEnvelope() error = %v", err)
	}
	if !isEnvelope {
		t.Fatal("large-number payload was not identified as an envelope")
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(decoded.Payload, &value); err != nil {
		t.Fatalf("unmarshal decoded payload: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(value["large"]), []byte("900719925474099312345678901234567890")) {
		t.Fatalf("large number = %s, want exact decimal integer", value["large"])
	}
}

func TestExistingDirectNewEventBehaviour(t *testing.T) {
	valid := NewEvent{
		EventType:      "invoice.created",
		AggregateType:  "invoice",
		AggregateID:    "inv-123",
		IdempotencyKey: "idem-123",
		Payload:        json.RawMessage(`{"amount":100}`),
	}
	if err := validateNewEvent(valid); err != nil {
		t.Fatalf("validateNewEvent() valid error = %v", err)
	}
	valid.Payload = json.RawMessage(`[]`)
	if err := validateNewEvent(valid); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("validateNewEvent() array payload error = %v, want ErrInvalidEvent", err)
	}
}
