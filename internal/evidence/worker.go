package evidence

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

// ScanJobStatus represents the durable lifecycle state of an asynchronous
// malware scan job.
type ScanJobStatus string

const (
	ScanJobPending    ScanJobStatus = "pending"
	ScanJobProcessing ScanJobStatus = "processing"
	ScanJobCompleted  ScanJobStatus = "completed"
	ScanJobFailed     ScanJobStatus = "failed"
	ScanJobDeadLetter ScanJobStatus = "dead_letter"
)

// Valid reports whether s is a recognized ScanJobStatus.
func (s ScanJobStatus) Valid() bool {
	switch s {
	case ScanJobPending, ScanJobProcessing, ScanJobCompleted, ScanJobFailed, ScanJobDeadLetter:
		return true
	default:
		return false
	}
}

// ScanJob represents a claimed asynchronous evidence scan job.
type ScanJob struct {
	ID             string
	EvidenceID     string
	OrganizationID string
	Object         ObjectRef
	Status         ScanJobStatus
	Attempts       int
	MaxAttempts    int
	NextAttemptAt  time.Time
	LockedAt       *time.Time
	LockedBy       *string
	LastOutcome    *ScanOutcome
	LastError      *string
	CreatedAt      time.Time
	CompletedAt    *time.Time
}

// RecordScanRequest submits a scan evaluation result and job disposition to
// persistence atomically and idempotently.
type RecordScanRequest struct {
	Job           ScanJob
	Metadata      ScanMetadata
	NextJobStatus ScanJobStatus
	NextAttemptAt time.Time
	Exhausted     bool
	Policy        Policy
}

// RecordScanResult summarizes the persisted outcome of RecordScanRequest.
type RecordScanResult struct {
	State     LifecycleState
	JobStatus ScanJobStatus
	Applied   bool
}

// ScanJobStore defines the durable queue and outcome-recording contract used
// by Worker.
type ScanJobStore interface {
	ClaimScanBatch(ctx context.Context, workerID string, leaseDuration time.Duration, batchSize int) ([]ScanJob, error)
	RecordScanOutcome(ctx context.Context, req RecordScanRequest) (RecordScanResult, error)
}

// RetryPolicy controls bounded exponential backoff for retryable scan errors.
type RetryPolicy struct {
	BaseDelay   time.Duration
	MaxDelay    time.Duration
	MaxAttempts int
}

const (
	defaultScanBaseDelay   = 1 * time.Second
	defaultScanMaxDelay    = 5 * time.Minute
	defaultScanMaxAttempts = 3
)

// DefaultRetryPolicy returns the default bounded retry policy for scan jobs.
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{
		BaseDelay:   defaultScanBaseDelay,
		MaxDelay:    defaultScanMaxDelay,
		MaxAttempts: defaultScanMaxAttempts,
	}
}

func (p RetryPolicy) normalized() RetryPolicy {
	if p.BaseDelay <= 0 {
		p.BaseDelay = defaultScanBaseDelay
	}
	if p.MaxDelay <= 0 {
		p.MaxDelay = defaultScanMaxDelay
	}
	if p.MaxDelay < p.BaseDelay {
		p.MaxDelay = p.BaseDelay
	}
	if p.MaxAttempts <= 0 {
		p.MaxAttempts = defaultScanMaxAttempts
	}
	return p
}

// NextDelay returns the overflow-safe, capped exponential backoff delay after
// the given 1-based attempt number.
func (p RetryPolicy) NextDelay(attempt int) time.Duration {
	p = p.normalized()
	if attempt <= 1 {
		return p.BaseDelay
	}
	delay := p.BaseDelay
	for i := 1; i < attempt; i++ {
		if delay > p.MaxDelay/2 {
			return p.MaxDelay
		}
		delay *= 2
	}
	if delay > p.MaxDelay {
		return p.MaxDelay
	}
	return delay
}

// WorkerConfig configures bounded concurrency, timeouts, lease durations,
// retries, and fail-closed policy for the asynchronous scan worker.
type WorkerConfig struct {
	WorkerID       string
	BatchSize      int
	MaxConcurrency int
	PollInterval   time.Duration
	LeaseDuration  time.Duration
	ScanTimeout    time.Duration
	ShutdownGrace  time.Duration
	Retry          RetryPolicy
	Policy         Policy
	OpenStream     StreamOpener
	Now            func() time.Time
}

// DefaultWorkerConfig returns safe bounded defaults for local and production
// scan workers.
func DefaultWorkerConfig() WorkerConfig {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "evidence-worker"
	}
	return WorkerConfig{
		WorkerID:       fmt.Sprintf("%s-%d", host, os.Getpid()),
		BatchSize:      8,
		MaxConcurrency: 8,
		PollInterval:   1 * time.Second,
		LeaseDuration:  60 * time.Second,
		ScanTimeout:    30 * time.Second,
		ShutdownGrace:  15 * time.Second,
		Retry:          DefaultRetryPolicy(),
		Policy:         DefaultPolicy(),
		Now:            func() time.Time { return time.Now().UTC() },
	}
}

// Worker claims quarantined evidence scan jobs, invokes a provider-neutral
// Scanner with bounded concurrency and per-scan timeouts, and records
// attributable, idempotent scan outcomes fail-closed.
type Worker struct {
	store   ScanJobStore
	scanner Scanner
	logger  *slog.Logger
	cfg     WorkerConfig
}

// NewWorker validates cfg and constructs a Worker.
// When scanner is nil, UnconfiguredScanner is used so scans always fail closed
// and never silently bypass quarantine.
func NewWorker(store ScanJobStore, scanner Scanner, logger *slog.Logger, cfg WorkerConfig) (*Worker, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: scan job store is required", ErrInvalidArgument)
	}
	if scanner == nil {
		scanner = UnconfiguredScanner{Now: cfg.Now}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if strings.TrimSpace(cfg.WorkerID) == "" {
		return nil, fmt.Errorf("%w: worker ID is required", ErrInvalidArgument)
	}
	if cfg.BatchSize <= 0 {
		return nil, fmt.Errorf("%w: batch size must be positive", ErrInvalidArgument)
	}
	if cfg.MaxConcurrency == 0 {
		cfg.MaxConcurrency = cfg.BatchSize
	}
	if cfg.MaxConcurrency < 0 {
		return nil, fmt.Errorf("%w: max concurrency must be positive", ErrInvalidArgument)
	}
	if cfg.PollInterval <= 0 {
		return nil, fmt.Errorf("%w: poll interval must be positive", ErrInvalidArgument)
	}
	if cfg.LeaseDuration <= 0 {
		return nil, fmt.Errorf("%w: lease duration must be positive", ErrInvalidArgument)
	}
	if cfg.ScanTimeout <= 0 || cfg.ScanTimeout >= cfg.LeaseDuration {
		return nil, fmt.Errorf("%w: scan timeout must be positive and strictly less than lease duration", ErrInvalidArgument)
	}
	if cfg.ShutdownGrace <= 0 || cfg.ShutdownGrace >= cfg.LeaseDuration {
		return nil, fmt.Errorf("%w: shutdown grace must be positive and strictly less than lease duration", ErrInvalidArgument)
	}
	cfg.Retry = cfg.Retry.normalized()
	if cfg.Now == nil {
		cfg.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Worker{
		store:   store,
		scanner: scanner,
		logger:  logger,
		cfg:     cfg,
	}, nil
}

// Run polls and dispatches scan jobs until ctx is canceled. It never exceeds
// MaxConcurrency active scans and waits up to ShutdownGrace for in-flight
// scans to finish before canceling them.
func (w *Worker) Run(ctx context.Context) error {
	baseCtx, cancelScans := context.WithCancel(context.Background())
	defer cancelScans()

	var wg sync.WaitGroup
	slotReleased := make(chan struct{}, w.cfg.MaxConcurrency)
	inFlight := 0

	drainSlots := func() {
		for {
			select {
			case <-slotReleased:
				inFlight--
			default:
				return
			}
		}
	}

	defer func() {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()

		timer := time.NewTimer(w.cfg.ShutdownGrace)
		defer timer.Stop()

		select {
		case <-done:
			w.logger.Info("evidence scan worker drained in-flight jobs", "worker_id", w.cfg.WorkerID)
		case <-timer.C:
			w.logger.Warn("evidence scan worker shutdown grace expired; canceling in-flight scans",
				"worker_id", w.cfg.WorkerID,
				"grace", w.cfg.ShutdownGrace.String(),
			)
			cancelScans()
			<-done
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		drainSlots()
		available := w.cfg.MaxConcurrency - inFlight
		if available <= 0 {
			select {
			case <-ctx.Done():
				return nil
			case <-slotReleased:
				inFlight--
			}
			continue
		}

		limit := w.cfg.BatchSize
		if limit > available {
			limit = available
		}

		jobs, err := w.store.ClaimScanBatch(ctx, w.cfg.WorkerID, w.cfg.LeaseDuration, limit)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			w.logger.Error("evidence scan claim failed",
				"worker_id", w.cfg.WorkerID,
				"error", logging.Sanitize(err.Error(), maxDiagnosticMessageLen),
			)
			if !sleepContext(ctx, w.cfg.PollInterval) {
				return nil
			}
			continue
		}

		if len(jobs) == 0 {
			if !sleepContext(ctx, w.cfg.PollInterval) {
				return nil
			}
			continue
		}

		for _, job := range jobs {
			inFlight++
			wg.Add(1)
			go func(j ScanJob) {
				defer func() {
					slotReleased <- struct{}{}
					wg.Done()
				}()
				_, _ = w.ProcessJob(baseCtx, j)
			}(job)
		}
	}
}

// ProcessJob executes a single claimed ScanJob under cfg.ScanTimeout and
// persists the attributable, fail-closed outcome using a bounded record
// context. It is safe for concurrent use by Worker.Run and directly callable
// in unit/integration tests.
func (w *Worker) ProcessJob(baseCtx context.Context, job ScanJob) (RecordScanResult, error) {
	scanCtx, cancel := context.WithTimeout(baseCtx, w.cfg.ScanTimeout)
	defer cancel()

	meta, retryable := w.executeScan(scanCtx, job)

	maxAttempts := job.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = w.cfg.Retry.MaxAttempts
	}

	nextJobStatus := ScanJobCompleted
	nextAttemptAt := w.cfg.Now().UTC()
	exhausted := false

	if retryable {
		if job.Attempts >= maxAttempts {
			nextJobStatus = ScanJobDeadLetter
			exhausted = true
		} else {
			nextJobStatus = ScanJobFailed
			nextAttemptAt = w.cfg.Now().UTC().Add(w.cfg.Retry.NextDelay(job.Attempts))
		}
	} else if meta.Outcome == OutcomeError || meta.Outcome == OutcomeIndeterminate || meta.Outcome == OutcomeTimeout {
		// Non-retryable failure (for example, scanner_not_configured) is
		// parked as dead_letter so it never spins and evidence remains
		// quarantined unless an explicit reject policy is configured.
		nextJobStatus = ScanJobDeadLetter
		exhausted = true
	}

	recordCtx, cancelRecord := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRecord()

	req := RecordScanRequest{
		Job:           job,
		Metadata:      meta,
		NextJobStatus: nextJobStatus,
		NextAttemptAt: nextAttemptAt,
		Exhausted:     exhausted,
		Policy:        w.cfg.Policy,
	}

	res, err := w.store.RecordScanOutcome(recordCtx, req)
	if err != nil {
		switch {
		case errors.Is(err, ErrLeaseLost):
			w.logger.Warn("evidence scan outcome skipped; lease lost",
				"job_id", job.ID,
				"evidence_id", job.EvidenceID,
				"worker_id", w.cfg.WorkerID,
				"attempt", job.Attempts,
			)
		case errors.Is(err, ErrScanCallbackConflict), errors.Is(err, ErrInvalidTransition):
			w.logger.Warn("evidence scan callback rejected",
				"job_id", job.ID,
				"evidence_id", job.EvidenceID,
				"worker_id", w.cfg.WorkerID,
				"outcome", string(meta.Outcome),
				"error", logging.Sanitize(err.Error(), maxDiagnosticMessageLen),
			)
		default:
			w.logger.Error("evidence scan outcome persistence failed",
				"job_id", job.ID,
				"evidence_id", job.EvidenceID,
				"worker_id", w.cfg.WorkerID,
				"error", logging.Sanitize(err.Error(), maxDiagnosticMessageLen),
			)
		}
		return RecordScanResult{}, err
	}

	w.logger.Info("evidence scan outcome recorded",
		"job_id", job.ID,
		"evidence_id", job.EvidenceID,
		"scanner", meta.ScannerName,
		"scanner_version", meta.ScannerVersion,
		"outcome", string(meta.Outcome),
		"lifecycle_state", string(res.State),
		"job_status", string(res.JobStatus),
		"attempt", meta.Attempt,
		"applied", res.Applied,
	)
	return res, nil
}

func (w *Worker) executeScan(ctx context.Context, job ScanJob) (ScanMetadata, bool) {
	now := w.cfg.Now().UTC()
	idempotencyKey := fmt.Sprintf("job:%s:attempt:%d", job.ID, job.Attempts)

	req := ScanRequest{
		ScanID:         job.ID,
		EvidenceID:     job.EvidenceID,
		OrganizationID: job.OrganizationID,
		Object:         job.Object,
	}

	if w.cfg.OpenStream != nil {
		reader, err := w.cfg.OpenStream(ctx, job.Object)
		if err != nil {
			outcome, code, msg, retryable := ClassifyScanError(err)
			if ctx.Err() == context.DeadlineExceeded {
				outcome, code, retryable = OutcomeTimeout, DiagnosticScannerTimeout, true
			}
			meta := ScanMetadata{
				ScanID:            job.ID,
				IdempotencyKey:    idempotencyKey,
				ScannerName:       "stream-opener",
				ScannerVersion:    "v1",
				ScannedAt:         now,
				Outcome:           outcome,
				Attempt:           job.Attempts,
				DiagnosticCode:    code,
				DiagnosticMessage: msg,
			}
			normalized, _ := meta.NormalizeAndValidate()
			return normalized, retryable
		}
		defer reader.Close()
		req.Reader = reader
	}

	resp, err := w.scanner.Scan(ctx, req)

	// Respect context deadline even if a buggy scanner returns early without
	// wrapping context.DeadlineExceeded.
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && resp.Outcome != OutcomeClean {
		name := fallbackString(resp.ScannerName, "unknown")
		ver := fallbackString(resp.ScannerVersion, "unknown")
		meta, _ := (ScanMetadata{
			ScanID:            job.ID,
			IdempotencyKey:    idempotencyKey,
			ScannerName:       name,
			ScannerVersion:    ver,
			ScannedAt:         now,
			Outcome:           OutcomeTimeout,
			Attempt:           job.Attempts,
			DiagnosticCode:    DiagnosticScannerTimeout,
			DiagnosticMessage: "scan exceeded configured timeout",
		}).NormalizeAndValidate()
		return meta, true
	}

	if err != nil {
		outcome, code, msg, retryable := ClassifyScanError(err)
		name := fallbackString(resp.ScannerName, "unknown")
		ver := fallbackString(resp.ScannerVersion, "unknown")
		if errors.Is(err, ErrScannerUnconfigured) {
			name = fallbackString(resp.ScannerName, unconfiguredScannerName)
			ver = fallbackString(resp.ScannerVersion, unconfiguredScannerVersion)
		}
		if resp.DiagnosticCode != "" {
			code = resp.DiagnosticCode
		}
		if resp.DiagnosticMessage != "" {
			msg = resp.DiagnosticMessage
		}
		scannedAt := resp.ScannedAt
		if scannedAt.IsZero() {
			scannedAt = now
		}
		meta, normErr := (ScanMetadata{
			ScanID:            job.ID,
			IdempotencyKey:    idempotencyKey,
			ScannerName:       name,
			ScannerVersion:    ver,
			ScannedAt:         scannedAt.UTC(),
			Outcome:           outcome,
			Attempt:           job.Attempts,
			DiagnosticCode:    code,
			DiagnosticMessage: msg,
		}).NormalizeAndValidate()
		if normErr != nil {
			_, fallbackCode, fallbackMsg, _ := ClassifyScanError(err)
			meta, _ = (ScanMetadata{
				ScanID:            job.ID,
				IdempotencyKey:    idempotencyKey,
				ScannerName:       "unknown",
				ScannerVersion:    "unknown",
				ScannedAt:         now,
				Outcome:           outcome,
				Attempt:           job.Attempts,
				DiagnosticCode:    fallbackCode,
				DiagnosticMessage: fallbackMsg,
			}).NormalizeAndValidate()
		}
		return meta, retryable
	}

	scannedAt := resp.ScannedAt
	if scannedAt.IsZero() {
		scannedAt = now
	}

	// Never treat an empty or unrecognized scanner outcome as clean.
	if !resp.Outcome.Valid() {
		meta, _ := (ScanMetadata{
			ScanID:            job.ID,
			IdempotencyKey:    idempotencyKey,
			ScannerName:       fallbackString(resp.ScannerName, "unknown"),
			ScannerVersion:    fallbackString(resp.ScannerVersion, "unknown"),
			ScannedAt:         scannedAt.UTC(),
			Outcome:           OutcomeIndeterminate,
			Attempt:           job.Attempts,
			DiagnosticCode:    DiagnosticIndeterminate,
			DiagnosticMessage: "scanner returned unrecognized outcome",
		}).NormalizeAndValidate()
		return meta, false
	}

	rawMeta := ScanMetadata{
		ScanID:            job.ID,
		IdempotencyKey:    idempotencyKey,
		ScannerName:       fallbackString(resp.ScannerName, "unknown"),
		ScannerVersion:    fallbackString(resp.ScannerVersion, "unknown"),
		ScannedAt:         scannedAt.UTC(),
		Outcome:           resp.Outcome,
		Attempt:           job.Attempts,
		DiagnosticCode:    resp.DiagnosticCode,
		DiagnosticMessage: resp.DiagnosticMessage,
	}
	meta, normErr := rawMeta.NormalizeAndValidate()
	if normErr != nil {
		// Fail closed if scanner returned malformed metadata.
		fallback, _ := (ScanMetadata{
			ScanID:            job.ID,
			IdempotencyKey:    idempotencyKey,
			ScannerName:       "unknown",
			ScannerVersion:    "unknown",
			ScannedAt:         now,
			Outcome:           OutcomeError,
			Attempt:           job.Attempts,
			DiagnosticCode:    DiagnosticScannerError,
			DiagnosticMessage: normErr.Error(),
		}).NormalizeAndValidate()
		return fallback, false
	}

	return meta, isRetryableOutcome(resp)
}

func fallbackString(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
