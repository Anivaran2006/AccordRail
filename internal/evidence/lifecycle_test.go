package evidence

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestNextStateMatrix(t *testing.T) {
	defaultPol := DefaultPolicy()
	rejectExhaustedPol := Policy{
		RejectInfected:    true,
		RejectUnsupported: true,
		RejectOnExhausted: true,
	}
	holdAllPol := Policy{}

	tests := []struct {
		name      string
		from      LifecycleState
		outcome   ScanOutcome
		exhausted bool
		policy    Policy
		want      LifecycleState
		wantErr   error
	}{
		// From quarantined: ONLY explicit clean transitions to available.
		{name: "quarantined clean -> available", from: StateQuarantined, outcome: OutcomeClean, policy: defaultPol, want: StateAvailable},
		{name: "quarantined infected -> rejected", from: StateQuarantined, outcome: OutcomeInfected, policy: defaultPol, want: StateRejected},
		{name: "quarantined infected hold policy -> quarantined", from: StateQuarantined, outcome: OutcomeInfected, policy: holdAllPol, want: StateQuarantined},
		{name: "quarantined unsupported -> rejected", from: StateQuarantined, outcome: OutcomeUnsupported, policy: defaultPol, want: StateRejected},
		{name: "quarantined unsupported hold policy -> quarantined", from: StateQuarantined, outcome: OutcomeUnsupported, policy: holdAllPol, want: StateQuarantined},
		{name: "quarantined timeout -> quarantined", from: StateQuarantined, outcome: OutcomeTimeout, policy: defaultPol, want: StateQuarantined},
		{name: "quarantined timeout exhausted default -> quarantined", from: StateQuarantined, outcome: OutcomeTimeout, exhausted: true, policy: defaultPol, want: StateQuarantined},
		{name: "quarantined timeout exhausted reject policy -> rejected", from: StateQuarantined, outcome: OutcomeTimeout, exhausted: true, policy: rejectExhaustedPol, want: StateRejected},
		{name: "quarantined error -> quarantined", from: StateQuarantined, outcome: OutcomeError, policy: defaultPol, want: StateQuarantined},
		{name: "quarantined error exhausted reject policy -> rejected", from: StateQuarantined, outcome: OutcomeError, exhausted: true, policy: rejectExhaustedPol, want: StateRejected},
		{name: "quarantined indeterminate -> quarantined", from: StateQuarantined, outcome: OutcomeIndeterminate, policy: defaultPol, want: StateQuarantined},
		{name: "quarantined indeterminate exhausted reject policy -> rejected", from: StateQuarantined, outcome: OutcomeIndeterminate, exhausted: true, policy: rejectExhaustedPol, want: StateRejected},

		// From available: idempotent clean replay ok; any conflicting outcome rejected.
		{name: "available clean replay -> available", from: StateAvailable, outcome: OutcomeClean, policy: defaultPol, want: StateAvailable},
		{name: "available infected -> conflict", from: StateAvailable, outcome: OutcomeInfected, policy: defaultPol, wantErr: ErrInvalidTransition},
		{name: "available timeout -> conflict", from: StateAvailable, outcome: OutcomeTimeout, policy: defaultPol, wantErr: ErrInvalidTransition},
		{name: "available error -> conflict", from: StateAvailable, outcome: OutcomeError, policy: defaultPol, wantErr: ErrInvalidTransition},
		{name: "available unsupported -> conflict", from: StateAvailable, outcome: OutcomeUnsupported, policy: defaultPol, wantErr: ErrInvalidTransition},
		{name: "available indeterminate -> conflict", from: StateAvailable, outcome: OutcomeIndeterminate, policy: defaultPol, wantErr: ErrInvalidTransition},

		// From rejected: terminal.
		{name: "rejected clean -> conflict", from: StateRejected, outcome: OutcomeClean, policy: defaultPol, wantErr: ErrInvalidTransition},
		{name: "rejected infected -> conflict", from: StateRejected, outcome: OutcomeInfected, policy: defaultPol, wantErr: ErrInvalidTransition},

		// Invalid enum values fail closed.
		{name: "invalid state", from: LifecycleState("bogus"), outcome: OutcomeClean, policy: defaultPol, wantErr: ErrInvalidLifecycleState},
		{name: "empty outcome", from: StateQuarantined, outcome: ScanOutcome(""), policy: defaultPol, wantErr: ErrInvalidScanOutcome},
		{name: "unknown outcome string", from: StateQuarantined, outcome: ScanOutcome("maybe"), policy: defaultPol, wantErr: ErrInvalidScanOutcome},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextState(tc.from, tc.outcome, tc.exhausted, tc.policy)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("NextState() err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("NextState() unexpected err: %v", err)
			}
			if got != tc.want {
				t.Fatalf("NextState() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseScanOutcomeStrict(t *testing.T) {
	for _, valid := range []string{"clean", " INFECTED ", "Unsupported", "timeout", "error", "indeterminate"} {
		got, err := ParseScanOutcome(valid)
		if err != nil {
			t.Fatalf("ParseScanOutcome(%q) unexpected err: %v", valid, err)
		}
		if !got.Valid() {
			t.Fatalf("ParseScanOutcome(%q) returned invalid outcome %q", valid, got)
		}
	}
	for _, bad := range []string{"", "unknown", "ok", "passed", "safe"} {
		if _, err := ParseScanOutcome(bad); !errors.Is(err, ErrInvalidScanOutcome) {
			t.Fatalf("ParseScanOutcome(%q) err = %v, want ErrInvalidScanOutcome", bad, err)
		}
	}
}

func TestCheckDownloadAllowed(t *testing.T) {
	tests := []struct {
		name    string
		state   LifecycleState
		outcome ScanOutcome
		wantErr []error
	}{
		{name: "available and clean allowed", state: StateAvailable, outcome: OutcomeClean},
		{name: "quarantined denied", state: StateQuarantined, outcome: "", wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceQuarantined}},
		{name: "quarantined timeout denied", state: StateQuarantined, outcome: OutcomeTimeout, wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceQuarantined}},
		{name: "quarantined clean mismatch denied", state: StateQuarantined, outcome: OutcomeClean, wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceQuarantined}},
		{name: "rejected infected denied", state: StateRejected, outcome: OutcomeInfected, wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceRejected}},
		{name: "available without clean outcome denied", state: StateAvailable, outcome: OutcomeIndeterminate, wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceQuarantined}},
		{name: "available empty outcome denied", state: StateAvailable, outcome: "", wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceQuarantined}},
		{name: "unknown state denied fail-closed", state: LifecycleState("weird"), outcome: OutcomeClean, wantErr: []error{ErrDownloadNotAuthorized, ErrEvidenceQuarantined}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckDownloadAllowed(tc.state, tc.outcome)
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("CheckDownloadAllowed() unexpected err: %v", err)
				}
				return
			}
			for _, want := range tc.wantErr {
				if !errors.Is(err, want) {
					t.Fatalf("CheckDownloadAllowed() err = %v, want match for %v", err, want)
				}
			}
		})
	}
}

func TestScanMetadataNormalizeSanitizeAndValidate(t *testing.T) {
	nonUTC := time.Date(2027, 1, 2, 12, 0, 0, 123456789, time.FixedZone("IST", 5*3600+1800))
	raw := ScanMetadata{
		ScanID:            "  job-1  ",
		IdempotencyKey:    "  job:job-1:attempt:1  ",
		ScannerName:       " clamav-adapter ",
		ScannerVersion:    " 1.4.2 ",
		ScannedAt:         nonUTC,
		Outcome:           OutcomeError,
		Attempt:           1,
		DiagnosticCode:    "",
		DiagnosticMessage: "failed postgres://user:s3cr3t@db:5432/app Authorization: Bearer abc.def.ghi token=xyz\n" + strings.Repeat("é", 600),
	}

	got, err := raw.NormalizeAndValidate()
	if err != nil {
		t.Fatalf("NormalizeAndValidate() unexpected err: %v", err)
	}
	wantTime := nonUTC.UTC().Truncate(time.Microsecond)
	if got.ScannedAt.Location() != time.UTC || !got.ScannedAt.Equal(wantTime) || got.ScannedAt.Nanosecond() != 123456000 {
		t.Fatalf("ScannedAt not normalized to UTC microsecond precision: got %v, want %v", got.ScannedAt, wantTime)
	}
	if got.DiagnosticCode != DiagnosticScannerError {
		t.Fatalf("DiagnosticCode = %q, want %q", got.DiagnosticCode, DiagnosticScannerError)
	}
	if strings.Contains(got.DiagnosticMessage, "s3cr3t") ||
		strings.Contains(got.DiagnosticMessage, "abc.def.ghi") ||
		strings.Contains(got.DiagnosticMessage, "xyz") {
		t.Fatalf("DiagnosticMessage leaked credentials: %q", got.DiagnosticMessage)
	}
	if strings.ContainsAny(got.DiagnosticMessage, "\n\r") {
		t.Fatalf("DiagnosticMessage must be single-line: %q", got.DiagnosticMessage)
	}
	if len(got.DiagnosticMessage) > maxDiagnosticMessageLen || !utf8.ValidString(got.DiagnosticMessage) {
		t.Fatalf("DiagnosticMessage invalid bounds/UTF-8: len=%d valid=%v", len(got.DiagnosticMessage), utf8.ValidString(got.DiagnosticMessage))
	}

	// NUL and control characters from raw payloads must be stripped alongside secrets.
	rawPayload := ScanMetadata{
		ScanID:            "job-2",
		IdempotencyKey:    "job:job-2:attempt:1",
		ScannerName:       "av\x00scanner",
		ScannerVersion:    "1.0\x07",
		ScannedAt:         nonUTC,
		Outcome:           OutcomeError,
		Attempt:           1,
		DiagnosticCode:    DiagnosticScannerError,
		DiagnosticMessage: "%PDF-1.7\x00\x1b[31m s3_secret_access_key=supersecret api_key=ak_live_12345 password=pw999\r\nline2",
	}
	sanitized, err := rawPayload.NormalizeAndValidate()
	if err != nil {
		t.Fatalf("NormalizeAndValidate(rawPayload) unexpected err: %v", err)
	}
	if strings.ContainsAny(sanitized.ScannerName+sanitized.ScannerVersion+sanitized.DiagnosticMessage, "\x00\x07\x1b\r\n") {
		t.Fatalf("control chars leaked into metadata: %+v", sanitized)
	}
	for _, secret := range []string{"supersecret", "ak_live_12345", "pw999"} {
		if strings.Contains(sanitized.DiagnosticMessage, secret) {
			t.Fatalf("secret %q leaked in DiagnosticMessage: %q", secret, sanitized.DiagnosticMessage)
		}
	}

	if !got.EqualResult(got) {
		t.Fatal("EqualResult() should be reflexive")
	}
	sameSemantic := got
	sameSemantic.ScannedAt = got.ScannedAt.Add(2 * time.Second)
	if !got.EqualResult(sameSemantic) {
		t.Fatal("EqualResult() should ignore ScannedAt drift when semantic fields match")
	}
	mismatchCases := []struct {
		name string
		mut  func(*ScanMetadata)
	}{
		{"idempotency key", func(m *ScanMetadata) { m.IdempotencyKey = "job:job-1:attempt:2" }},
		{"scanner name", func(m *ScanMetadata) { m.ScannerName = "other-av" }},
		{"scanner version", func(m *ScanMetadata) { m.ScannerVersion = "1.4.3" }},
		{"outcome", func(m *ScanMetadata) { m.Outcome = OutcomeClean }},
		{"attempt", func(m *ScanMetadata) { m.Attempt = 2 }},
		{"diagnostic code", func(m *ScanMetadata) { m.DiagnosticCode = DiagnosticClean }},
		{"diagnostic message", func(m *ScanMetadata) { m.DiagnosticMessage = "different detail" }},
	}
	for _, tc := range mismatchCases {
		t.Run("equal_result_mismatch_"+tc.name, func(t *testing.T) {
			modified := got
			tc.mut(&modified)
			if got.EqualResult(modified) {
				t.Fatalf("EqualResult() should detect %s mismatch", tc.name)
			}
		})
	}

	// Reject invalid metadata inputs.
	badCases := []struct {
		name string
		mut  func(*ScanMetadata)
		want error
	}{
		{"missing idempotency key", func(m *ScanMetadata) { m.IdempotencyKey = " " }, ErrInvalidScanMetadata},
		{"missing scanner name", func(m *ScanMetadata) { m.ScannerName = "" }, ErrInvalidScanMetadata},
		{"missing scanner version", func(m *ScanMetadata) { m.ScannerVersion = "" }, ErrInvalidScanMetadata},
		{"zero timestamp", func(m *ScanMetadata) { m.ScannedAt = time.Time{} }, ErrInvalidScanMetadata},
		{"attempt zero", func(m *ScanMetadata) { m.Attempt = 0 }, ErrInvalidScanMetadata},
		{"bad diagnostic code", func(m *ScanMetadata) { m.DiagnosticCode = "BAD CODE!" }, ErrInvalidScanMetadata},
		{"invalid outcome", func(m *ScanMetadata) { m.Outcome = ScanOutcome("safe") }, ErrInvalidScanOutcome},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			m := raw
			tc.mut(&m)
			if _, err := m.NormalizeAndValidate(); !errors.Is(err, tc.want) {
				t.Fatalf("NormalizeAndValidate() err = %v, want %v", err, tc.want)
			}
		})
	}
}
