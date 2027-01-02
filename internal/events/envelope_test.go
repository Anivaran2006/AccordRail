package events

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func validEnvelope(t *testing.T) Envelope {
	t.Helper()
	envelope, err := NewEnvelope(
		"evt-123",
		"invoice.created",
		"invoice",
		"inv-123",
		nil,
		time.Date(2027, time.January, 1, 12, 30, 0, 123, time.FixedZone("UTC+0530", 5*60*60+30*60)),
		json.RawMessage(`{"amount":100,"currency":"USD"}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() error = %v", err)
	}
	return envelope
}

func TestNewEnvelopeValid(t *testing.T) {
	envelope := validEnvelope(t)
	if envelope.SchemaVersion != SchemaVersionV1 {
		t.Fatalf("SchemaVersion = %d, want %d", envelope.SchemaVersion, SchemaVersionV1)
	}
	if envelope.OccurredAt.Location() != time.UTC {
		t.Fatalf("OccurredAt location = %v, want UTC", envelope.OccurredAt.Location())
	}
	if envelope.Payload == nil {
		t.Fatal("Payload = nil, want object JSON")
	}
}

func TestOptionalOrganizationID(t *testing.T) {
	tests := []struct {
		name             string
		organizationID   *string
		wantOrganization bool
		wantErr          error
	}{
		{name: "nil", organizationID: nil, wantOrganization: false},
		{name: "valid", organizationID: stringPointer("org-123"), wantOrganization: true},
		{name: "blank", organizationID: stringPointer("   "), wantErr: ErrInvalidEnvelope},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			envelope, err := NewEnvelope(
				"evt-123",
				"invoice.created",
				"invoice",
				"inv-123",
				tc.organizationID,
				time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
				json.RawMessage(`{}`),
			)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NewEnvelope() error = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewEnvelope() error = %v", err)
			}
			if got := envelope.OrganizationID != nil; got != tc.wantOrganization {
				t.Fatalf("OrganizationID presence = %v, want %v", got, tc.wantOrganization)
			}
		})
	}
}

func TestEnvelopeMissingAndBlankFields(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Envelope)
	}{
		{name: "missing event ID", mutate: func(e *Envelope) { e.EventID = "" }},
		{name: "blank event ID", mutate: func(e *Envelope) { e.EventID = "  " }},
		{name: "missing event type", mutate: func(e *Envelope) { e.EventType = "" }},
		{name: "blank event type", mutate: func(e *Envelope) { e.EventType = "\t" }},
		{name: "missing aggregate type", mutate: func(e *Envelope) { e.AggregateType = "" }},
		{name: "blank aggregate type", mutate: func(e *Envelope) { e.AggregateType = " " }},
		{name: "missing aggregate ID", mutate: func(e *Envelope) { e.AggregateID = "" }},
		{name: "blank aggregate ID", mutate: func(e *Envelope) { e.AggregateID = "\n" }},
		{name: "blank organization ID", mutate: func(e *Envelope) { e.OrganizationID = stringPointer(" ") }},
		{name: "zero timestamp", mutate: func(e *Envelope) { e.OccurredAt = time.Time{} }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			envelope := validEnvelope(t)
			tc.mutate(&envelope)
			if err := envelope.Validate(); !errors.Is(err, ErrInvalidEnvelope) {
				t.Fatalf("Validate() error = %v, want ErrInvalidEnvelope", err)
			}
		})
	}
}

func TestEnvelopeTimestampNormalization(t *testing.T) {
	offset := time.FixedZone("UTC+0530", 5*60*60+30*60)
	input := time.Date(2027, time.January, 2, 18, 15, 22, 123456789, offset)
	envelope, err := NewEnvelope(
		"evt-123",
		"test.event",
		"test",
		"agg-123",
		nil,
		input,
		json.RawMessage(`{}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() error = %v", err)
	}
	if envelope.OccurredAt.Location() != time.UTC {
		t.Fatalf("OccurredAt location = %v, want UTC", envelope.OccurredAt.Location())
	}
	if !envelope.OccurredAt.Equal(input) {
		t.Fatalf("OccurredAt = %v, want instant %v", envelope.OccurredAt, input)
	}
	if envelope.OccurredAt.Nanosecond() != 123456789 {
		t.Fatalf("OccurredAt nanoseconds = %d, want 123456789", envelope.OccurredAt.Nanosecond())
	}
}

func TestEnvelopePayloadValidation(t *testing.T) {
	tests := []struct {
		name    string
		payload json.RawMessage
	}{
		{name: "empty", payload: nil},
		{name: "whitespace", payload: json.RawMessage(`   `)},
		{name: "malformed", payload: json.RawMessage(`{"missing":`)},
		{name: "null", payload: json.RawMessage(`null`)},
		{name: "array", payload: json.RawMessage(`[]`)},
		{name: "string", payload: json.RawMessage(`"value"`)},
		{name: "number", payload: json.RawMessage(`123`)},
		{name: "boolean", payload: json.RawMessage(`true`)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			envelope := validEnvelope(t)
			envelope.Payload = tc.payload
			if err := envelope.Validate(); !errors.Is(err, ErrInvalidEnvelope) {
				t.Fatalf("Validate() error = %v, want ErrInvalidEnvelope", err)
			}
		})
	}
}

func TestUnsupportedSchemaVersion(t *testing.T) {
	envelope := validEnvelope(t)
	envelope.SchemaVersion = 2
	if err := envelope.Validate(); !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("Validate() error = %v, want ErrUnsupportedSchemaVersion", err)
	}

	decodedEnvelope, err := Decode([]byte(`{
		"schema_version": 99,
		"event_id":"evt-123",
		"event_type":"test.event",
		"aggregate_type":"test",
		"aggregate_id":"agg-123",
		"occurred_at":"2027-01-01T00:00:00Z",
		"payload":{}
	}`))
	if !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("Decode() envelope = %v, error = %v, want ErrUnsupportedSchemaVersion", decodedEnvelope, err)
	}
}

func TestDecodeAcceptsUnknownAdditiveFields(t *testing.T) {
	data := []byte(`{
		"schema_version":1,
		"event_id":"evt-123",
		"event_type":"test.event",
		"aggregate_type":"test",
		"aggregate_id":"agg-123",
		"organization_id":"org-123",
		"occurred_at":"2027-01-01T00:00:00Z",
		"payload":{"amount":100},
		"future_optional":{"enabled":true}
	}`)
	envelope, err := Decode(data)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if envelope.OrganizationID == nil || *envelope.OrganizationID != "org-123" {
		t.Fatalf("OrganizationID = %v, want org-123", envelope.OrganizationID)
	}
}

func TestDecodeRejectsMalformedAndMissingFields(t *testing.T) {
	tests := []struct {
		name string
		data string
		err  error
	}{
		{name: "empty", data: "", err: ErrInvalidEnvelope},
		{name: "not object", data: `[]`, err: ErrInvalidEnvelope},
		{name: "null", data: `null`, err: ErrInvalidEnvelope},
		{name: "missing schema", data: `{"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "missing event ID", data: `{"schema_version":1,"event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "missing event type", data: `{"schema_version":1,"event_id":"evt","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "missing aggregate type", data: `{"schema_version":1,"event_id":"evt","event_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "missing aggregate ID", data: `{"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "missing timestamp", data: `{"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "missing payload", data: `{"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z"}`, err: ErrInvalidEnvelope},
		{name: "blank organization", data: `{"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","organization_id":" ","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`, err: ErrInvalidEnvelope},
		{name: "malformed JSON", data: `{`, err: ErrInvalidEnvelope},
		{name: "trailing JSON", data: `{"schema_version":1,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}} {}`, err: ErrInvalidEnvelope},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode([]byte(tc.data)); !errors.Is(err, tc.err) {
				t.Fatalf("Decode() error = %v, want %v", err, tc.err)
			}
		})
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	envelope := validEnvelope(t)
	envelope.OrganizationID = stringPointer("org-123")

	encoded, err := envelope.Encode()
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if decoded.SchemaVersion != envelope.SchemaVersion ||
		decoded.EventID != envelope.EventID ||
		decoded.EventType != envelope.EventType ||
		decoded.AggregateType != envelope.AggregateType ||
		decoded.AggregateID != envelope.AggregateID ||
		!decoded.OccurredAt.Equal(envelope.OccurredAt) ||
		!bytes.Equal(decoded.Payload, envelope.Payload) {
		t.Fatalf("round trip mismatch:\nencoded envelope: %#v\ndecoded envelope: %#v", envelope, decoded)
	}
	if decoded.OrganizationID == nil || *decoded.OrganizationID != "org-123" {
		t.Fatalf("OrganizationID = %v, want org-123", decoded.OrganizationID)
	}
}

func TestNonblankIdentifierValuesArePreserved(t *testing.T) {
	envelope, err := NewEnvelope(
		" evt / 123 ",
		" invoice.created ",
		" invoice type ",
		" inv / 123 ",
		stringPointer(" org / 123 "),
		time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
		json.RawMessage(`{"amount":100}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() error = %v", err)
	}

	encoded, err := envelope.Encode()
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}

	if envelope.EventID != " evt / 123 " {
		t.Fatalf("NewEnvelope() EventID = %q, want exact value", envelope.EventID)
	}
	if envelope.EventType != " invoice.created " {
		t.Fatalf("NewEnvelope() EventType = %q, want exact value", envelope.EventType)
	}
	if envelope.AggregateType != " invoice type " {
		t.Fatalf("NewEnvelope() AggregateType = %q, want exact value", envelope.AggregateType)
	}
	if envelope.AggregateID != " inv / 123 " {
		t.Fatalf("NewEnvelope() AggregateID = %q, want exact value", envelope.AggregateID)
	}
	if envelope.OrganizationID == nil || *envelope.OrganizationID != " org / 123 " {
		t.Fatalf("NewEnvelope() OrganizationID = %v, want exact value", envelope.OrganizationID)
	}

	if decoded.EventID != envelope.EventID {
		t.Fatalf("Decode() EventID = %q, want %q", decoded.EventID, envelope.EventID)
	}
	if decoded.EventType != envelope.EventType {
		t.Fatalf("Decode() EventType = %q, want %q", decoded.EventType, envelope.EventType)
	}
	if decoded.AggregateType != envelope.AggregateType {
		t.Fatalf("Decode() AggregateType = %q, want %q", decoded.AggregateType, envelope.AggregateType)
	}
	if decoded.AggregateID != envelope.AggregateID {
		t.Fatalf("Decode() AggregateID = %q, want %q", decoded.AggregateID, envelope.AggregateID)
	}
	if decoded.OrganizationID == nil || envelope.OrganizationID == nil ||
		*decoded.OrganizationID != *envelope.OrganizationID {
		t.Fatalf("Decode() OrganizationID = %v, want %v", decoded.OrganizationID, envelope.OrganizationID)
	}
}

func TestStandardLibraryJSONCompatibility(t *testing.T) {
	t.Run("json Marshal delegates to validated encoder", func(t *testing.T) {
		envelope := validEnvelope(t)
		encoded, err := json.Marshal(envelope)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		direct, err := envelope.Encode()
		if err != nil {
			t.Fatalf("Encode() error = %v", err)
		}
		if !bytes.Equal(encoded, direct) {
			t.Fatalf("json.Marshal() = %s, want Encode() = %s", encoded, direct)
		}
	})

	t.Run("json Unmarshal delegates to compatible decoder", func(t *testing.T) {
		encoded, err := validEnvelope(t).Encode()
		if err != nil {
			t.Fatalf("Encode() error = %v", err)
		}

		encoded = append(bytes.TrimSuffix(encoded, []byte("}")), []byte(`,"future_optional":{"enabled":true}}`)...)
		var envelope Envelope
		if err := json.Unmarshal(encoded, &envelope); err != nil {
			t.Fatalf("json.Unmarshal() error = %v", err)
		}
		direct, err := Decode(encoded)
		if err != nil {
			t.Fatalf("Decode() error = %v", err)
		}
		if envelope.EventID != direct.EventID ||
			envelope.Payload == nil ||
			!bytes.Equal(envelope.Payload, direct.Payload) {
			t.Fatalf("json.Unmarshal() envelope = %#v, Decode() envelope = %#v", envelope, direct)
		}
	})

	t.Run("invalid envelope is compatible with sentinels", func(t *testing.T) {
		invalidEnvelope := Envelope{
			SchemaVersion: 2,
			EventID:       "evt",
			EventType:     "test",
			AggregateType: "test",
			AggregateID:   "agg",
			OccurredAt:    time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
			Payload:       json.RawMessage(`{}`),
		}
		if _, err := json.Marshal(invalidEnvelope); !errors.Is(err, ErrUnsupportedSchemaVersion) {
			t.Fatalf("json.Marshal() error = %v, want ErrUnsupportedSchemaVersion", err)
		}

		tests := []struct {
			name string
			data []byte
			err  error
		}{
			{
				name: "unsupported schema",
				data: []byte(`{"schema_version":2,"event_id":"evt","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`),
				err:  ErrUnsupportedSchemaVersion,
			},
			{
				name: "missing required field",
				data: []byte(`{"schema_version":1,"event_id":"","event_type":"test","aggregate_type":"test","aggregate_id":"agg","occurred_at":"2027-01-01T00:00:00Z","payload":{}}`),
				err:  ErrInvalidEnvelope,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				var envelope Envelope
				err := json.Unmarshal(tc.data, &envelope)
				if !errors.Is(err, tc.err) {
					t.Fatalf("json.Unmarshal() error = %v, want errors.Is(_, %v)", err, tc.err)
				}
			})
		}
	})
}

func TestDeterministicEncoding(t *testing.T) {
	first, err := NewEnvelope(
		"evt-123",
		"test.event",
		"test",
		"agg-123",
		nil,
		time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
		json.RawMessage(`{"b":2,"a":1,"nested":{"z":true,"c":3}}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() first error = %v", err)
	}
	second, err := NewEnvelope(
		"evt-123",
		"test.event",
		"test",
		"agg-123",
		nil,
		time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
		json.RawMessage(`{"a":1,"b":2,"nested":{"c":3,"z":true}}`),
	)
	if err != nil {
		t.Fatalf("NewEnvelope() second error = %v", err)
	}

	firstJSON, err := first.Encode()
	if err != nil {
		t.Fatalf("first Encode() error = %v", err)
	}
	secondJSON, err := second.Encode()
	if err != nil {
		t.Fatalf("second Encode() error = %v", err)
	}
	if !bytes.Equal(firstJSON, secondJSON) {
		t.Fatalf("equivalent envelopes encoded differently:\n%s\n%s", firstJSON, secondJSON)
	}
}

func TestLargeJSONNumberPreserved(t *testing.T) {
	payload := json.RawMessage(`{"large":900719925474099312345678901234567890}`)
	envelope, err := NewEnvelope(
		"evt-large",
		"test.event",
		"test",
		"agg-large",
		nil,
		time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC),
		payload,
	)
	if err != nil {
		t.Fatalf("NewEnvelope() error = %v", err)
	}

	encoded, err := envelope.Encode()
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}
	decoded, err := Decode(encoded)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	var value map[string]json.RawMessage
	if err := json.Unmarshal(decoded.Payload, &value); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(value["large"]), []byte("900719925474099312345678901234567890")) {
		t.Fatalf("large number = %s, want exact decimal integer", value["large"])
	}
}

func stringPointer(value string) *string {
	return &value
}
