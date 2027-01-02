package inbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/events"
)

func TestEntryValidate(t *testing.T) {
	validOrg := "11111111-1111-1111-1111-111111111111"

	valid := Entry{
		ConsumerID:     "reconciliation-worker",
		EventID:        "evt_123",
		EventType:      "invoice.created",
		OrganizationID: &validOrg,
		Retention:      24 * time.Hour,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid Entry.Validate() error = %v", err)
	}

	minimal := Entry{
		ConsumerID: "webhook-dispatcher",
		EventID:    "evt_456",
	}
	if err := minimal.Validate(); err != nil {
		t.Fatalf("minimal Entry.Validate() error = %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Entry)
	}{
		{
			name:   "empty consumer_id",
			mutate: func(e *Entry) { e.ConsumerID = "" },
		},
		{
			name:   "whitespace consumer_id",
			mutate: func(e *Entry) { e.ConsumerID = "consumer 1" },
		},
		{
			name:   "leading space consumer_id",
			mutate: func(e *Entry) { e.ConsumerID = " consumer-1" },
		},
		{
			name:   "control char consumer_id",
			mutate: func(e *Entry) { e.ConsumerID = "consumer\n1" },
		},
		{
			name:   "oversized consumer_id",
			mutate: func(e *Entry) { e.ConsumerID = strings.Repeat("c", MaxIdentifierLength+1) },
		},
		{
			name:   "empty event_id",
			mutate: func(e *Entry) { e.EventID = "" },
		},
		{
			name:   "whitespace event_id",
			mutate: func(e *Entry) { e.EventID = "evt 1" },
		},
		{
			name:   "control char event_id",
			mutate: func(e *Entry) { e.EventID = "evt\x001" },
		},
		{
			name:   "oversized event_id",
			mutate: func(e *Entry) { e.EventID = strings.Repeat("e", MaxIdentifierLength+1) },
		},
		{
			name:   "whitespace event_type",
			mutate: func(e *Entry) { e.EventType = "invoice created" },
		},
		{
			name:   "oversized event_type",
			mutate: func(e *Entry) { e.EventType = strings.Repeat("t", MaxIdentifierLength+1) },
		},
		{
			name: "blank organization_id",
			mutate: func(e *Entry) {
				s := "   "
				e.OrganizationID = &s
			},
		},
		{
			name: "invalid uuid organization_id",
			mutate: func(e *Entry) {
				s := "not-a-uuid"
				e.OrganizationID = &s
			},
		},
		{
			name:   "negative retention",
			mutate: func(e *Entry) { e.Retention = -time.Minute },
		},
		{
			name:   "sub-second retention",
			mutate: func(e *Entry) { e.Retention = 500 * time.Millisecond },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := valid
			tc.mutate(&entry)
			err := entry.Validate()
			if !errors.Is(err, ErrInvalidEntry) {
				t.Fatalf("Validate() error = %v, want ErrInvalidEntry", err)
			}
		})
	}
}

func TestResultIsDuplicate(t *testing.T) {
	accepted := Result{Status: StatusAccepted}
	if accepted.IsDuplicate() {
		t.Fatal("expected StatusAccepted.IsDuplicate() == false")
	}

	dup := Result{Status: StatusDuplicate}
	if !dup.IsDuplicate() {
		t.Fatal("expected StatusDuplicate.IsDuplicate() == true")
	}
}

func TestStoreGuardsWithoutDatabase(t *testing.T) {
	store := NewStore(nil)
	ctx := context.Background()

	_, err := store.Record(ctx, nil, Entry{
		ConsumerID: "consumer-a",
		EventID:    "evt-1",
	})
	if !errors.Is(err, ErrNilTransaction) {
		t.Fatalf("Record(nil tx) error = %v, want ErrNilTransaction", err)
	}

	_, err = store.RecordEnvelope(ctx, nil, "consumer-a", events.Envelope{
		SchemaVersion: events.SchemaVersionV1,
		EventID:       "evt-1",
		EventType:     "invoice.created",
		AggregateType: "invoice",
		AggregateID:   "inv-1",
		OccurredAt:    time.Now().UTC(),
		Payload:       json.RawMessage(`{"secret":"do-not-store"}`),
	}, 0)
	if !errors.Is(err, ErrNilTransaction) {
		t.Fatalf("RecordEnvelope(nil tx) error = %v, want ErrNilTransaction", err)
	}

	if _, err := store.PruneExpired(ctx, 10); err == nil {
		t.Fatal("PruneExpired(nil pool) error = nil, want error")
	}
}
