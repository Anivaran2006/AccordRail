package evidence

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

// LifecycleState tracks the quarantine and malware-scanning state of an
// evidence artifact. It is orthogonal to commercial review status.
type LifecycleState string

const (
	// StateQuarantined is the mandatory initial state for all newly uploaded
	// or registered evidence. Downloads are denied while quarantined.
	StateQuarantined LifecycleState = "quarantined"

	// StateAvailable indicates the artifact received an explicit clean scan
	// result and may be authorized for download.
	StateAvailable LifecycleState = "available"

	// StateRejected is a terminal fail-closed state (for example, infected or
	// unsupported artifacts, or exhausted scans under a reject policy).
	// Downloads are denied while rejected.
	StateRejected LifecycleState = "rejected"
)

// Valid reports whether s is a recognized LifecycleState.
func (s LifecycleState) Valid() bool {
	switch s {
	case StateQuarantined, StateAvailable, StateRejected:
		return true
	default:
		return false
	}
}

// ScanOutcome is the normalized, provider-neutral result of a malware scan.
// Only OutcomeClean may transition an artifact to StateAvailable.
type ScanOutcome string

const (
	OutcomeClean         ScanOutcome = "clean"
	OutcomeInfected      ScanOutcome = "infected"
	OutcomeUnsupported   ScanOutcome = "unsupported"
	OutcomeTimeout       ScanOutcome = "timeout"
	OutcomeError         ScanOutcome = "error"
	OutcomeIndeterminate ScanOutcome = "indeterminate"
)

// Valid reports whether o is a recognized ScanOutcome.
func (o ScanOutcome) Valid() bool {
	switch o {
	case OutcomeClean, OutcomeInfected, OutcomeUnsupported,
		OutcomeTimeout, OutcomeError, OutcomeIndeterminate:
		return true
	default:
		return false
	}
}

// ParseScanOutcome parses a raw outcome string strictly without falling back
// to OutcomeClean. Empty or unrecognized values return ErrInvalidScanOutcome.
func ParseScanOutcome(raw string) (ScanOutcome, error) {
	o := ScanOutcome(strings.ToLower(strings.TrimSpace(raw)))
	if !o.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidScanOutcome, raw)
	}
	return o, nil
}

// Standard bounded diagnostic codes recorded in ScanMetadata.
const (
	DiagnosticClean                = "clean"
	DiagnosticMalwareDetected      = "malware_detected"
	DiagnosticUnsupportedFormat    = "unsupported_format"
	DiagnosticScannerTimeout       = "scanner_timeout"
	DiagnosticScannerUnavailable   = "scanner_unavailable"
	DiagnosticScannerError         = "scanner_error"
	DiagnosticScannerNotConfigured = "scanner_not_configured"
	DiagnosticIndeterminate        = "indeterminate"
)

const (
	maxScannerNameLen       = 128
	maxScannerVersionLen    = 64
	maxDiagnosticCodeLen    = 64
	maxDiagnosticMessageLen = 512
	maxIDLen                = 256
)

var diagnosticCodePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

var (
	// ErrInvalidArgument indicates a missing or malformed input argument.
	ErrInvalidArgument = errors.New("evidence: invalid argument")

	// ErrInvalidLifecycleState indicates an unrecognized lifecycle state.
	ErrInvalidLifecycleState = errors.New("evidence: invalid lifecycle state")

	// ErrInvalidScanOutcome indicates an unrecognized or empty scan outcome.
	ErrInvalidScanOutcome = errors.New("evidence: invalid scan outcome")

	// ErrInvalidScanMetadata indicates incomplete or unsafe scan metadata.
	ErrInvalidScanMetadata = errors.New("evidence: invalid scan metadata")

	// ErrInvalidTransition indicates a scan outcome cannot legally move an
	// evidence artifact from its current lifecycle state.
	ErrInvalidTransition = errors.New("evidence: invalid lifecycle transition")

	// ErrScanCallbackConflict indicates a repeated idempotency key arrived
	// with different scan metadata or outcome than originally recorded.
	ErrScanCallbackConflict = errors.New("evidence: scan callback idempotency conflict")

	// ErrDownloadNotAuthorized is the sentinel wrapped by all download guard
	// rejections for non-available evidence.
	ErrDownloadNotAuthorized = errors.New("evidence: download not authorized")

	// ErrEvidenceQuarantined indicates download was denied because the
	// artifact is still quarantined (or in an unknown state, fail-closed).
	ErrEvidenceQuarantined = errors.New("evidence: artifact is quarantined")

	// ErrEvidenceRejected indicates download was denied because the
	// artifact was rejected.
	ErrEvidenceRejected = errors.New("evidence: artifact is rejected")

	// ErrScannerUnavailable indicates a transient scanner outage.
	ErrScannerUnavailable = errors.New("evidence: scanner unavailable")

	// ErrScannerUnconfigured indicates no malware scanner is configured.
	ErrScannerUnconfigured = errors.New("evidence: scanner not configured")

	// ErrLeaseLost indicates a worker no longer owns the scan job lease.
	ErrLeaseLost = errors.New("evidence: scan job lease lost")
)

// DownloadDeniedError provides structured context when download authorization
// rejects an evidence artifact. It unwraps to both ErrDownloadNotAuthorized
// and the specific state sentinel (ErrEvidenceQuarantined or ErrEvidenceRejected).
type DownloadDeniedError struct {
	State  LifecycleState
	Reason string
	cause  error
}

func (e *DownloadDeniedError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("%s: state=%q: %s", ErrDownloadNotAuthorized.Error(), e.State, e.Reason)
	}
	return fmt.Sprintf("%s: state=%q", ErrDownloadNotAuthorized.Error(), e.State)
}

func (e *DownloadDeniedError) Unwrap() []error {
	return []error{ErrDownloadNotAuthorized, e.cause}
}

// TransitionError reports an illegal lifecycle state transition.
type TransitionError struct {
	From    LifecycleState
	Outcome ScanOutcome
	Reason  string
}

func (e *TransitionError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("%s: from=%q outcome=%q: %s", ErrInvalidTransition.Error(), e.From, e.Outcome, e.Reason)
	}
	return fmt.Sprintf("%s: from=%q outcome=%q", ErrInvalidTransition.Error(), e.From, e.Outcome)
}

func (e *TransitionError) Unwrap() error {
	return ErrInvalidTransition
}

// Policy defines explicit fail-closed transition rules for non-clean scan
// outcomes. No policy setting allows any outcome other than OutcomeClean to
// transition an artifact to StateAvailable.
type Policy struct {
	// RejectInfected transitions infected artifacts to StateRejected.
	// Always enforced even if unset unless explicitly handled by caller;
	// DefaultPolicy sets this to true.
	RejectInfected bool

	// RejectUnsupported transitions unsupported artifacts to StateRejected.
	// When false, unsupported artifacts remain StateQuarantined.
	RejectUnsupported bool

	// RejectOnExhausted transitions artifacts whose retryable scan job
	// exhausted MaxAttempts to StateRejected. When false (default), they
	// remain StateQuarantined pending manual review or rescan.
	RejectOnExhausted bool
}

// DefaultPolicy returns the recommended fail-closed policy:
//   - clean -> available
//   - infected -> rejected
//   - unsupported -> rejected
//   - timeout / error / indeterminate -> remain quarantined (retryable errors
//     stay quarantined even after retries are exhausted)
func DefaultPolicy() Policy {
	return Policy{
		RejectInfected:    true,
		RejectUnsupported: true,
		RejectOnExhausted: false,
	}
}

// CheckDownloadAllowed enforces the fail-closed download guard.
// Download is permitted ONLY when state is StateAvailable AND lastOutcome is
// OutcomeClean. Any other state or outcome is explicitly rejected.
func CheckDownloadAllowed(state LifecycleState, lastOutcome ScanOutcome) error {
	switch state {
	case StateAvailable:
		if lastOutcome != OutcomeClean {
			return &DownloadDeniedError{
				State:  state,
				Reason: "artifact lacks an explicit clean scan outcome",
				cause:  ErrEvidenceQuarantined,
			}
		}
		return nil
	case StateRejected:
		return &DownloadDeniedError{
			State:  state,
			Reason: "artifact was rejected by scanning policy",
			cause:  ErrEvidenceRejected,
		}
	case StateQuarantined:
		return &DownloadDeniedError{
			State:  state,
			Reason: "artifact has not passed malware scanning",
			cause:  ErrEvidenceQuarantined,
		}
	default:
		return &DownloadDeniedError{
			State:  state,
			Reason: "unknown lifecycle state denied fail-closed",
			cause:  ErrEvidenceQuarantined,
		}
	}
}

// NextState evaluates the strict fail-closed transition matrix for applying
// outcome to an artifact currently in state. exhausted indicates the scan job
// has exhausted its retry budget.
//
// Invariants:
//   - Only OutcomeClean from StateQuarantined may produce StateAvailable.
//   - StateAvailable and StateRejected are terminal for conflicting outcomes.
//   - Duplicate clean callback on StateAvailable is an idempotent no-op.
func NextState(state LifecycleState, outcome ScanOutcome, exhausted bool, policy Policy) (LifecycleState, error) {
	if !state.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidLifecycleState, state)
	}
	if !outcome.Valid() {
		return "", fmt.Errorf("%w: %q", ErrInvalidScanOutcome, outcome)
	}

	switch state {
	case StateQuarantined:
		switch outcome {
		case OutcomeClean:
			return StateAvailable, nil
		case OutcomeInfected:
			if policy.RejectInfected {
				return StateRejected, nil
			}
			return StateQuarantined, nil
		case OutcomeUnsupported:
			if policy.RejectUnsupported {
				return StateRejected, nil
			}
			return StateQuarantined, nil
		case OutcomeTimeout, OutcomeError, OutcomeIndeterminate:
			if exhausted && policy.RejectOnExhausted {
				return StateRejected, nil
			}
			return StateQuarantined, nil
		default:
			return StateQuarantined, nil
		}

	case StateAvailable:
		if outcome == OutcomeClean {
			// Idempotent replay of a clean outcome keeps the artifact available.
			return StateAvailable, nil
		}
		return "", &TransitionError{
			From:    state,
			Outcome: outcome,
			Reason:  "available artifact cannot be overwritten by a conflicting scan outcome",
		}

	case StateRejected:
		return "", &TransitionError{
			From:    state,
			Outcome: outcome,
			Reason:  "rejected artifact is terminal",
		}

	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidLifecycleState, state)
	}
}

// ScanMetadata holds attributable, sanitized metadata for a single scan
// evaluation. It MUST NEVER carry file contents or storage credentials.
type ScanMetadata struct {
	ScanID            string
	IdempotencyKey    string
	ScannerName       string
	ScannerVersion    string
	ScannedAt         time.Time
	Outcome           ScanOutcome
	Attempt           int
	DiagnosticCode    string
	DiagnosticMessage string
}

// NormalizeAndValidate trims fields, normalizes ScannedAt to UTC, sanitizes
// DiagnosticMessage (redacting credentials/tokens and truncating safely on
// UTF-8 boundaries), and validates all required metadata invariants.
func (m ScanMetadata) NormalizeAndValidate() (ScanMetadata, error) {
	out := ScanMetadata{
		ScanID:            strings.TrimSpace(m.ScanID),
		IdempotencyKey:    strings.TrimSpace(m.IdempotencyKey),
		ScannerName:       sanitizeField(m.ScannerName, maxScannerNameLen),
		ScannerVersion:    sanitizeField(m.ScannerVersion, maxScannerVersionLen),
		ScannedAt:         m.ScannedAt.UTC().Truncate(time.Microsecond),
		Outcome:           ScanOutcome(strings.ToLower(strings.TrimSpace(string(m.Outcome)))),
		Attempt:           m.Attempt,
		DiagnosticCode:    strings.ToLower(strings.TrimSpace(m.DiagnosticCode)),
		DiagnosticMessage: sanitizeField(m.DiagnosticMessage, maxDiagnosticMessageLen),
	}

	if out.IdempotencyKey == "" || len(out.IdempotencyKey) > maxIDLen {
		return ScanMetadata{}, fmt.Errorf("%w: idempotency_key must be non-empty and <= %d bytes", ErrInvalidScanMetadata, maxIDLen)
	}
	if len(out.ScanID) > maxIDLen {
		return ScanMetadata{}, fmt.Errorf("%w: scan_id must be <= %d bytes", ErrInvalidScanMetadata, maxIDLen)
	}
	if out.ScannerName == "" {
		return ScanMetadata{}, fmt.Errorf("%w: scanner_name is required", ErrInvalidScanMetadata)
	}
	if out.ScannerVersion == "" {
		return ScanMetadata{}, fmt.Errorf("%w: scanner_version is required", ErrInvalidScanMetadata)
	}
	if m.ScannedAt.IsZero() {
		return ScanMetadata{}, fmt.Errorf("%w: scanned_at timestamp is required", ErrInvalidScanMetadata)
	}
	if !out.Outcome.Valid() {
		return ScanMetadata{}, fmt.Errorf("%w: %q", ErrInvalidScanOutcome, m.Outcome)
	}
	if out.Attempt < 1 {
		return ScanMetadata{}, fmt.Errorf("%w: attempt must be >= 1", ErrInvalidScanMetadata)
	}
	if out.DiagnosticCode == "" {
		out.DiagnosticCode = defaultDiagnosticCode(out.Outcome)
	}
	if len(out.DiagnosticCode) > maxDiagnosticCodeLen || !diagnosticCodePattern.MatchString(out.DiagnosticCode) {
		return ScanMetadata{}, fmt.Errorf("%w: invalid diagnostic_code %q", ErrInvalidScanMetadata, out.DiagnosticCode)
	}
	if !utf8.ValidString(out.DiagnosticMessage) {
		return ScanMetadata{}, fmt.Errorf("%w: diagnostic_message must be valid UTF-8", ErrInvalidScanMetadata)
	}
	return out, nil
}

// EqualResult reports whether two normalized ScanMetadata records represent
// the same idempotent scan callback result. ScannedAt is intentionally
// excluded because it records the wall-clock observation instant and may
// differ across duplicate executions of the same attempt; all semantic
// fields (identity, outcome, attempt, and diagnostics) are compared strictly.
func (m ScanMetadata) EqualResult(other ScanMetadata) bool {
	return m.IdempotencyKey == other.IdempotencyKey &&
		m.ScannerName == other.ScannerName &&
		m.ScannerVersion == other.ScannerVersion &&
		m.Outcome == other.Outcome &&
		m.Attempt == other.Attempt &&
		m.DiagnosticCode == other.DiagnosticCode &&
		m.DiagnosticMessage == other.DiagnosticMessage
}

func sanitizeField(raw string, maxLen int) string {
	// Strip non-whitespace control bytes (including NUL from raw payloads)
	// before redacting secrets and truncating on a UTF-8 rune boundary.
	cleaned := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, raw)
	return logging.Sanitize(cleaned, maxLen)
}

func defaultDiagnosticCode(outcome ScanOutcome) string {
	switch outcome {
	case OutcomeClean:
		return DiagnosticClean
	case OutcomeInfected:
		return DiagnosticMalwareDetected
	case OutcomeUnsupported:
		return DiagnosticUnsupportedFormat
	case OutcomeTimeout:
		return DiagnosticScannerTimeout
	case OutcomeError:
		return DiagnosticScannerError
	default:
		return DiagnosticIndeterminate
	}
}
