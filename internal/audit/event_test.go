package audit

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestNewEventValidAndDefensiveCopy(t *testing.T) {
	loc := time.FixedZone("IST", 5*3600+30*60)
	occurred := time.Date(2026, 4, 15, 14, 30, 0, 0, loc)
	meta := map[string]any{
		"version": 2,
		"nested": map[string]any{
			"reason": "supplier_approved",
		},
		"tags": []any{"commercial", "v2"},
	}

	ev, err := NewEvent(
		"aud-1",
		"org-1",
		"user-1",
		"agreement.approved",
		"agreement",
		"agr-1",
		occurred,
		meta,
	)
	if err != nil {
		t.Fatalf("NewEvent() error = %v", err)
	}

	if ev.OccurredAt.Location() != time.UTC {
		t.Fatalf("OccurredAt location = %v, want UTC", ev.OccurredAt.Location())
	}
	if !ev.OccurredAt.Equal(occurred) {
		t.Fatalf("OccurredAt = %v, want %v", ev.OccurredAt, occurred.UTC())
	}

	// Mutating caller map must not affect Event.Metadata.
	meta["version"] = 999
	meta["nested"].(map[string]any)["reason"] = "tampered"
	if got := ev.Metadata["nested"].(map[string]any)["reason"]; got != "supplier_approved" {
		t.Fatalf("Metadata was not defensively cloned: got %v, want supplier_approved", got)
	}
}

func TestNewEventNilMetadataNormalizesToEmptyObject(t *testing.T) {
	ev, err := NewEvent(
		"aud-nil",
		"org-1",
		"user-1",
		"agreement.created",
		"agreement",
		"agr-1",
		time.Now(),
		nil,
	)
	if err != nil {
		t.Fatalf("NewEvent() error = %v", err)
	}
	if ev.Metadata == nil || len(ev.Metadata) != 0 {
		t.Fatalf("Metadata = %#v, want empty non-nil map", ev.Metadata)
	}
}

func TestEventValidationRejectsInvalidIdentifiers(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name string
		ev   Event
	}{
		{
			name: "blank id",
			ev:   Event{ID: "  ", OrganizationID: "org-1", ActorID: "u-1", Action: "a", ResourceType: "agreement", ResourceID: "r-1", OccurredAt: now},
		},
		{
			name: "blank organization_id",
			ev:   Event{ID: "aud-1", OrganizationID: "", ActorID: "u-1", Action: "a", ResourceType: "agreement", ResourceID: "r-1", OccurredAt: now},
		},
		{
			name: "blank actor_id",
			ev:   Event{ID: "aud-1", OrganizationID: "org-1", ActorID: "\t", Action: "a", ResourceType: "agreement", ResourceID: "r-1", OccurredAt: now},
		},
		{
			name: "blank action",
			ev:   Event{ID: "aud-1", OrganizationID: "org-1", ActorID: "u-1", Action: "", ResourceType: "agreement", ResourceID: "r-1", OccurredAt: now},
		},
		{
			name: "blank resource_type",
			ev:   Event{ID: "aud-1", OrganizationID: "org-1", ActorID: "u-1", Action: "a", ResourceType: "", ResourceID: "r-1", OccurredAt: now},
		},
		{
			name: "blank resource_id",
			ev:   Event{ID: "aud-1", OrganizationID: "org-1", ActorID: "u-1", Action: "a", ResourceType: "agreement", ResourceID: "", OccurredAt: now},
		},
		{
			name: "zero occurred_at",
			ev:   Event{ID: "aud-1", OrganizationID: "org-1", ActorID: "u-1", Action: "a", ResourceType: "agreement", ResourceID: "r-1"},
		},
		{
			name: "oversized id",
			ev:   Event{ID: strings.Repeat("a", MaxIDLength+1), OrganizationID: "org-1", ActorID: "u-1", Action: "a", ResourceType: "agreement", ResourceID: "r-1", OccurredAt: now},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.ev.Validate()
			if !errors.Is(err, ErrInvalidEvent) {
				t.Fatalf("Validate() error = %v, want ErrInvalidEvent", err)
			}
		})
	}
}

func TestEventValidationRejectsInvalidAndOversizedMetadata(t *testing.T) {
	now := time.Now().UTC()

	t.Run("oversized metadata", func(t *testing.T) {
		ev := Event{
			ID:             "aud-big",
			OrganizationID: "org-1",
			ActorID:        "u-1",
			Action:         "agreement.updated",
			ResourceType:   "agreement",
			ResourceID:     "agr-1",
			OccurredAt:     now,
			Metadata: map[string]any{
				"blob": strings.Repeat("x", MaxMetadataBytes+100),
			},
		}
		err := ev.Validate()
		if !errors.Is(err, ErrInvalidEvent) || !errors.Is(err, ErrMetadataTooLarge) {
			t.Fatalf("Validate() error = %v, want ErrInvalidEvent and ErrMetadataTooLarge", err)
		}
	})

	t.Run("excessive depth", func(t *testing.T) {
		nested := map[string]any{"leaf": "ok"}
		for i := 0; i < MaxMetadataDepth+1; i++ {
			nested = map[string]any{"child": nested}
		}
		ev := Event{
			ID:             "aud-deep",
			OrganizationID: "org-1",
			ActorID:        "u-1",
			Action:         "agreement.updated",
			ResourceType:   "agreement",
			ResourceID:     "agr-1",
			OccurredAt:     now,
			Metadata:       nested,
		}
		err := ev.Validate()
		if !errors.Is(err, ErrInvalidEvent) || !errors.Is(err, ErrInvalidMetadata) {
			t.Fatalf("Validate() error = %v, want ErrInvalidEvent and ErrInvalidMetadata", err)
		}
	})

	t.Run("blank metadata key", func(t *testing.T) {
		ev := Event{
			ID:             "aud-blank-key",
			OrganizationID: "org-1",
			ActorID:        "u-1",
			Action:         "agreement.updated",
			ResourceType:   "agreement",
			ResourceID:     "agr-1",
			OccurredAt:     now,
			Metadata:       map[string]any{"  ": "value"},
		}
		err := ev.Validate()
		if !errors.Is(err, ErrInvalidEvent) || !errors.Is(err, ErrInvalidMetadata) {
			t.Fatalf("Validate() error = %v, want ErrInvalidEvent and ErrInvalidMetadata", err)
		}
	})

	t.Run("oversized metadata key", func(t *testing.T) {
		ev := Event{
			ID:             "aud-long-key",
			OrganizationID: "org-1",
			ActorID:        "u-1",
			Action:         "agreement.updated",
			ResourceType:   "agreement",
			ResourceID:     "agr-1",
			OccurredAt:     now,
			Metadata:       map[string]any{strings.Repeat("k", MaxMetadataKeyLength+1): "value"},
		}
		err := ev.Validate()
		if !errors.Is(err, ErrInvalidEvent) || !errors.Is(err, ErrInvalidMetadata) {
			t.Fatalf("Validate() error = %v, want ErrInvalidEvent and ErrInvalidMetadata", err)
		}
	})

	t.Run("non-json-serializable value", func(t *testing.T) {
		ev := Event{
			ID:             "aud-nan",
			OrganizationID: "org-1",
			ActorID:        "u-1",
			Action:         "agreement.updated",
			ResourceType:   "agreement",
			ResourceID:     "agr-1",
			OccurredAt:     now,
			Metadata:       map[string]any{"bad": math.NaN()},
		}
		err := ev.Validate()
		if !errors.Is(err, ErrInvalidEvent) || !errors.Is(err, ErrInvalidMetadata) {
			t.Fatalf("Validate() error = %v, want ErrInvalidEvent and ErrInvalidMetadata", err)
		}
	})
}

func TestEventValidationRejectsSensitiveMetadataWithoutLeakingValues(t *testing.T) {
	now := time.Now().UTC()
	secretVal := "super-secret-value-do-not-leak"

	cases := []struct {
		name     string
		metadata map[string]any
	}{
		{
			name:     "top-level password",
			metadata: map[string]any{"password": secretVal},
		},
		{
			name:     "top-level api_key",
			metadata: map[string]any{"api_key": secretVal},
		},
		{
			name:     "nested access_token",
			metadata: map[string]any{"auth": map[string]any{"access_token": secretVal}},
		},
		{
			name:     "slice element client_secret",
			metadata: map[string]any{"items": []any{map[string]any{"client_secret": secretVal}}},
		},
		{
			name:     "typed map token",
			metadata: map[string]any{"headers": map[string]string{"Authorization": "Bearer " + secretVal}},
		},
		{
			name:     "embedded bearer token in string value",
			metadata: map[string]any{"note": "Bearer " + secretVal},
		},
		{
			name:     "embedded url credentials in string value",
			metadata: map[string]any{"endpoint": "postgres://accordrail:" + secretVal + "@localhost:5432/db"},
		},
		{
			name:     "embedded key-value secret in string value",
			metadata: map[string]any{"detail": "password=" + secretVal},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewEvent(
				"aud-sec",
				"org-1",
				"u-1",
				"integration.configured",
				"webhook",
				"wh-1",
				now,
				tc.metadata,
			)
			if !errors.Is(err, ErrInvalidEvent) || !errors.Is(err, ErrSensitiveMetadata) {
				t.Fatalf("NewEvent() error = %v, want ErrInvalidEvent and ErrSensitiveMetadata", err)
			}
			if strings.Contains(err.Error(), secretVal) {
				t.Fatalf("error message leaked secret value: %v", err)
			}
		})
	}
}
