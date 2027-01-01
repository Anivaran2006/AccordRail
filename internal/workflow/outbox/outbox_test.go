package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestRetryPolicyNextDelay(t *testing.T) {
	p := RetryPolicy{
		BaseDelay:   1 * time.Second,
		MaxDelay:    10 * time.Second,
		MaxAttempts: 5,
	}

	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 1 * time.Second},
		{1, 1 * time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 8 * time.Second},
		{5, 10 * time.Second},
		{100, 10 * time.Second},
	}

	for _, tc := range cases {
		if got := p.NextDelay(tc.attempt); got != tc.want {
			t.Errorf("NextDelay(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}

	odd := RetryPolicy{
		BaseDelay:   1 * time.Second,
		MaxDelay:    5 * time.Second,
		MaxAttempts: 5,
	}
	oddCases := []struct {
		attempt int
		want    time.Duration
	}{
		{1, 1 * time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 5 * time.Second},
		{10, 5 * time.Second},
	}
	for _, tc := range oddCases {
		if got := odd.NextDelay(tc.attempt); got != tc.want {
			t.Errorf("odd.NextDelay(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestStatusAfterFailure(t *testing.T) {
	if got := StatusAfterFailure(1, 3); got != StatusFailed {
		t.Errorf("StatusAfterFailure(1, 3) = %q, want %q", got, StatusFailed)
	}
	if got := StatusAfterFailure(2, 3); got != StatusFailed {
		t.Errorf("StatusAfterFailure(2, 3) = %q, want %q", got, StatusFailed)
	}
	if got := StatusAfterFailure(3, 3); got != StatusDeadLetter {
		t.Errorf("StatusAfterFailure(3, 3) = %q, want %q", got, StatusDeadLetter)
	}
	if got := StatusAfterFailure(5, 3); got != StatusDeadLetter {
		t.Errorf("StatusAfterFailure(5, 3) = %q, want %q", got, StatusDeadLetter)
	}
}

func TestSanitizeError(t *testing.T) {
	raw := errors.New("connect failed: postgres://user:s3cr3t@db.internal:5432/app\nAuthorization: Bearer abc.def.ghi token=xyz123")
	got := sanitizeError(raw)

	if strings.Contains(got, "s3cr3t") || strings.Contains(got, "abc.def.ghi") || strings.Contains(got, "xyz123") {
		t.Fatalf("sanitizeError leaked secret: %q", got)
	}
	if strings.ContainsAny(got, "\n\r") {
		t.Fatalf("sanitizeError should return single-line message: %q", got)
	}

	long := errors.New(strings.Repeat("a", maxLastErrorLen+200))
	truncated := sanitizeError(long)
	if len(truncated) > maxLastErrorLen {
		t.Fatalf("sanitizeError length = %d, want <= %d", len(truncated), maxLastErrorLen)
	}
	if !strings.HasSuffix(truncated, "...") {
		t.Fatalf("expected truncated error to end with ellipsis, got %q", truncated[len(truncated)-10:])
	}

	utf8Long := errors.New(strings.Repeat("é", maxLastErrorLen))
	utf8Truncated := sanitizeError(utf8Long)
	if len(utf8Truncated) > maxLastErrorLen || !utf8.ValidString(utf8Truncated) || !strings.HasSuffix(utf8Truncated, "...") {
		t.Fatalf("sanitizeError UTF-8 truncation invalid: len=%d valid=%v", len(utf8Truncated), utf8.ValidString(utf8Truncated))
	}
}

func TestValidateNewEvent(t *testing.T) {
	valid := NewEvent{
		EventType:      "invoice.created",
		AggregateType:  "invoice",
		AggregateID:    "inv_123",
		IdempotencyKey: "idem_123",
		Payload:        json.RawMessage(`{"amount":100}`),
	}
	if err := validateNewEvent(valid); err != nil {
		t.Fatalf("expected valid event, got %v", err)
	}

	badPayload := valid
	badPayload.Payload = json.RawMessage(`["not", "an", "object"]`)
	if err := validateNewEvent(badPayload); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("expected ErrInvalidEvent for array payload, got %v", err)
	}

	emptyKey := valid
	emptyKey.IdempotencyKey = "   "
	if err := validateNewEvent(emptyKey); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("expected ErrInvalidEvent for empty idempotency key, got %v", err)
	}

	emptyOrg := ""
	badOrg := valid
	badOrg.OrganizationID = &emptyOrg
	if err := validateNewEvent(badOrg); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("expected ErrInvalidEvent for empty org pointer, got %v", err)
	}
}

func TestRegistryRegisterAndLookup(t *testing.T) {
	r := NewRegistry()
	called := false
	h := HandlerFunc(func(ctx context.Context, event Event) error {
		called = true
		return nil
	})

	if err := r.Register("test.event", h); err != nil {
		t.Fatalf("Register() error = %v", err)
	}
	if err := r.Register("test.event", h); err == nil {
		t.Fatal("expected duplicate Register() to return error")
	}
	got, ok := r.Lookup("test.event")
	if !ok || got == nil {
		t.Fatal("Lookup() did not return registered handler")
	}
	if err := got.Handle(context.Background(), Event{EventType: "test.event"}); err != nil {
		t.Fatalf("Handle() error = %v", err)
	}
	if !called {
		t.Fatal("expected handler to be invoked")
	}
}

func TestNewWorkerValidatesLeaseInvariants(t *testing.T) {
	store := &Store{}
	cfg := DefaultConfig()
	cfg.HandlerTimeout = cfg.LeaseDuration
	if _, err := NewWorker(store, NewRegistry(), nil, cfg); err == nil {
		t.Fatal("expected error when HandlerTimeout >= LeaseDuration")
	}

	cfg = DefaultConfig()
	cfg.ShutdownGrace = cfg.LeaseDuration
	if _, err := NewWorker(store, NewRegistry(), nil, cfg); err == nil {
		t.Fatal("expected error when ShutdownGrace >= LeaseDuration")
	}
}
