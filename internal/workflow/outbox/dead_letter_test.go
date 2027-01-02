package outbox

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestDeadLetterRecordOmitsRawPayload(t *testing.T) {
	typ := reflect.TypeOf(DeadLetterRecord{})
	if _, ok := typ.FieldByName("Payload"); ok {
		t.Fatal("DeadLetterRecord must not expose raw Payload field")
	}
}

func TestValidateDeadLetterFilterAndReplayRequest(t *testing.T) {
	blank := "  "
	if _, _, err := validateDeadLetterFilter(DeadLetterFilter{Limit: -1}); !errors.Is(err, ErrInvalidReplayRequest) {
		t.Fatalf("negative limit error = %v, want ErrInvalidReplayRequest", err)
	}
	if _, _, err := validateDeadLetterFilter(DeadLetterFilter{Limit: MaxDeadLetterLimit + 1}); !errors.Is(err, ErrInvalidReplayRequest) {
		t.Fatalf("oversized limit error = %v, want ErrInvalidReplayRequest", err)
	}
	if _, _, err := validateDeadLetterFilter(DeadLetterFilter{Offset: -1}); !errors.Is(err, ErrInvalidReplayRequest) {
		t.Fatalf("negative offset error = %v, want ErrInvalidReplayRequest", err)
	}
	if _, _, err := validateDeadLetterFilter(DeadLetterFilter{OrganizationID: &blank}); !errors.Is(err, ErrInvalidReplayRequest) {
		t.Fatalf("blank organization_id error = %v, want ErrInvalidReplayRequest", err)
	}

	limit, offset, err := validateDeadLetterFilter(DeadLetterFilter{})
	if err != nil || limit != DefaultDeadLetterLimit || offset != 0 {
		t.Fatalf("default filter = (%d, %d, %v), want (%d, 0, nil)", limit, offset, err, DefaultDeadLetterLimit)
	}

	cases := []ReplayRequest{
		{EventID: "", OperatorID: "op-1", Reason: "downstream recovered"},
		{EventID: "ev-1", OperatorID: " ", Reason: "downstream recovered"},
		{EventID: "ev-1", OperatorID: "op-1", Reason: ""},
		{EventID: "ev-1", OperatorID: "op-1", Reason: strings.Repeat("r", MaxReplayReasonLen+1)},
	}
	for _, tc := range cases {
		if err := validateReplayRequest(tc); !errors.Is(err, ErrInvalidReplayRequest) {
			t.Fatalf("validateReplayRequest(%+v) error = %v, want ErrInvalidReplayRequest", tc, err)
		}
	}

	store := NewStore(nil)
	if _, err := store.ListDeadLetters(context.Background(), DeadLetterFilter{}); !errors.Is(err, ErrInvalidReplayRequest) {
		t.Fatalf("ListDeadLetters(nil pool) error = %v, want ErrInvalidReplayRequest", err)
	}
	if _, err := store.ReplayDeadLetter(context.Background(), ReplayRequest{EventID: "ev-1", OperatorID: "op-1", Reason: "retry"}); !errors.Is(err, ErrInvalidReplayRequest) {
		t.Fatalf("ReplayDeadLetter(nil pool) error = %v, want ErrInvalidReplayRequest", err)
	}
}

func TestSanitizeDiagnosticErrorRedactsSecrets(t *testing.T) {
	if got := sanitizeDiagnosticError(nil); got != nil {
		t.Fatalf("sanitizeDiagnosticError(nil) = %v, want nil", *got)
	}
	empty := "   "
	if got := sanitizeDiagnosticError(&empty); got != nil {
		t.Fatalf("sanitizeDiagnosticError(empty) = %v, want nil", *got)
	}

	raw := "dial postgres://accordrail:super-secret-pass@db.internal:5432/app failed with Bearer eyJhbGciOiJIUzI1NiJ9.secret"
	got := sanitizeDiagnosticError(&raw)
	if got == nil {
		t.Fatal("sanitizeDiagnosticError() = nil, want redacted string")
	}
	if strings.Contains(*got, "super-secret-pass") || strings.Contains(*got, "eyJhbGciOiJIUzI1NiJ9.secret") {
		t.Fatalf("diagnostic error leaked credentials: %q", *got)
	}
	if !strings.Contains(*got, "[REDACTED]") {
		t.Fatalf("diagnostic error = %q, expected [REDACTED]", *got)
	}
}
