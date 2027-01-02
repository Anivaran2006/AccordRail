package evidence

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

// ObjectRef identifies a stored evidence object for a scanner adapter without
// exposing storage credentials, endpoints, tokens, or presigned URLs.
type ObjectRef struct {
	Bucket      string
	Key         string
	VersionID   string
	ContentType string
	SizeBytes   int64
	SHA256      string
}

// ScanRequest supplies a provider-neutral scan input. Callers may provide an
// object reference, a stream Reader opened by a storage adapter, or both.
// Neither form exposes storage credentials to the scanner.
type ScanRequest struct {
	ScanID         string
	EvidenceID     string
	OrganizationID string
	Object         ObjectRef
	Reader         io.Reader
}

// ScanResponse is the normalized result returned by a Scanner implementation.
// DiagnosticMessage must contain only safe, non-sensitive summary text (no
// file contents and no credentials).
type ScanResponse struct {
	Outcome           ScanOutcome
	ScannerName       string
	ScannerVersion    string
	ScannedAt         time.Time
	DiagnosticCode    string
	DiagnosticMessage string
	// Retryable hints whether an OutcomeError or OutcomeIndeterminate failure
	// is transient and eligible for bounded retry. Ignored for OutcomeClean,
	// OutcomeInfected, and OutcomeUnsupported.
	Retryable bool
}

// Scanner is the provider-neutral malware-scanning boundary.
// Implementations must NOT receive storage credentials and must fail closed
// when unable to definitively establish that content is clean.
type Scanner interface {
	Scan(ctx context.Context, req ScanRequest) (ScanResponse, error)
}

// ScannerFunc adapts a function to the Scanner interface.
type ScannerFunc func(ctx context.Context, req ScanRequest) (ScanResponse, error)

// Scan invokes the underlying function.
func (f ScannerFunc) Scan(ctx context.Context, req ScanRequest) (ScanResponse, error) {
	return f(ctx, req)
}

// StreamOpener opens a read-only stream for an evidence object behind the
// storage adapter boundary so scanners never handle storage credentials.
type StreamOpener func(ctx context.Context, ref ObjectRef) (io.ReadCloser, error)

// UnconfiguredScanner is the fail-closed default scanner used when no malware
// scanning provider is configured (such as local development). It always
// returns OutcomeIndeterminate with DiagnosticScannerNotConfigured and never
// marks evidence as clean.
type UnconfiguredScanner struct {
	// Now overrides the UTC clock source in tests.
	Now func() time.Time
}

const (
	unconfiguredScannerName    = "unconfigured"
	unconfiguredScannerVersion = "none"
	unconfiguredMessage        = "malware scanner is not configured; artifact remains quarantined (fail-closed)"
)

// Scan implements Scanner by returning a non-retryable indeterminate result
// and ErrScannerUnconfigured.
func (s UnconfiguredScanner) Scan(_ context.Context, _ ScanRequest) (ScanResponse, error) {
	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	return ScanResponse{
		Outcome:           OutcomeIndeterminate,
		ScannerName:       unconfiguredScannerName,
		ScannerVersion:    unconfiguredScannerVersion,
		ScannedAt:         now,
		DiagnosticCode:    DiagnosticScannerNotConfigured,
		DiagnosticMessage: unconfiguredMessage,
		Retryable:         false,
	}, ErrScannerUnconfigured
}

// ClassifyScanError converts a scanner invocation error into a safe,
// fail-closed ScanOutcome, diagnostic code, sanitized message, and
// retryability flag. It never maps any error to OutcomeClean.
func ClassifyScanError(err error) (outcome ScanOutcome, code, message string, retryable bool) {
	if err == nil {
		return OutcomeIndeterminate, DiagnosticIndeterminate, "scanner returned empty error", false
	}
	safeMsg := logging.Sanitize(err.Error(), maxDiagnosticMessageLen)
	switch {
	case errors.Is(err, ErrScannerUnconfigured):
		return OutcomeIndeterminate, DiagnosticScannerNotConfigured, unconfiguredMessage, false
	case errors.Is(err, context.DeadlineExceeded):
		return OutcomeTimeout, DiagnosticScannerTimeout, safeMsg, true
	case errors.Is(err, ErrScannerUnavailable):
		return OutcomeError, DiagnosticScannerUnavailable, safeMsg, true
	default:
		return OutcomeError, DiagnosticScannerError, safeMsg, true
	}
}

func isRetryableOutcome(resp ScanResponse) bool {
	switch resp.Outcome {
	case OutcomeClean, OutcomeInfected, OutcomeUnsupported:
		return false
	case OutcomeTimeout:
		return true
	case OutcomeError:
		return resp.Retryable
	case OutcomeIndeterminate:
		if strings.TrimSpace(resp.DiagnosticCode) == DiagnosticScannerNotConfigured {
			return false
		}
		return resp.Retryable
	default:
		return false
	}
}
