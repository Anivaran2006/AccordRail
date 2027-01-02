package evidence

import (
	"context"
	"errors"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeScanStore struct {
	mu       sync.Mutex
	jobs     []ScanJob
	recorded []RecordScanRequest
	results  map[string]ScanMetadata
	states   map[string]LifecycleState
	claimErr error
	recErr   error
}

func newFakeScanStore(jobs ...ScanJob) *fakeScanStore {
	states := make(map[string]LifecycleState, len(jobs))
	for _, j := range jobs {
		states[j.EvidenceID] = StateQuarantined
	}
	return &fakeScanStore{
		jobs:    jobs,
		results: make(map[string]ScanMetadata),
		states:  states,
	}
}

func (f *fakeScanStore) ClaimScanBatch(_ context.Context, workerID string, _ time.Duration, batchSize int) ([]ScanJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claimErr != nil {
		return nil, f.claimErr
	}
	var out []ScanJob
	remaining := f.jobs[:0]
	for _, j := range f.jobs {
		if len(out) < batchSize && j.Status == ScanJobPending {
			w := workerID
			j.Status = ScanJobProcessing
			j.Attempts++
			j.LockedBy = &w
			out = append(out, j)
			continue
		}
		remaining = append(remaining, j)
	}
	f.jobs = remaining
	return out, nil
}

func (f *fakeScanStore) RecordScanOutcome(_ context.Context, req RecordScanRequest) (RecordScanResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.recErr != nil {
		return RecordScanResult{}, f.recErr
	}
	f.recorded = append(f.recorded, req)
	key := req.Job.EvidenceID + "|" + req.Metadata.IdempotencyKey
	if existing, ok := f.results[key]; ok {
		if !existing.EqualResult(req.Metadata) {
			return RecordScanResult{}, ErrScanCallbackConflict
		}
		return RecordScanResult{State: f.states[req.Job.EvidenceID], JobStatus: req.NextJobStatus, Applied: false}, nil
	}
	next, err := NextState(f.states[req.Job.EvidenceID], req.Metadata.Outcome, req.Exhausted, req.Policy)
	if err != nil {
		return RecordScanResult{}, err
	}
	f.results[key] = req.Metadata
	f.states[req.Job.EvidenceID] = next
	return RecordScanResult{State: next, JobStatus: req.NextJobStatus, Applied: true}, nil
}

func testScanJob(id, evidenceID string, attempts, maxAttempts int) ScanJob {
	worker := "w-1"
	return ScanJob{
		ID:             id,
		EvidenceID:     evidenceID,
		OrganizationID: "org-1",
		Object: ObjectRef{
			Bucket:      "accordrail-evidence",
			Key:         "org-1/" + evidenceID,
			ContentType: "application/pdf",
			SizeBytes:   128,
			SHA256:      strings.Repeat("a", 64),
		},
		Status:      ScanJobProcessing,
		Attempts:    attempts,
		MaxAttempts: maxAttempts,
		LockedBy:    &worker,
	}
}

func TestUnconfiguredScannerFailsClosed(t *testing.T) {
	fixed := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	store := newFakeScanStore(testScanJob("job-1", "ev-1", 1, 3))
	cfg := DefaultWorkerConfig()
	cfg.Now = func() time.Time { return fixed }

	// Nil scanner MUST default to UnconfiguredScanner (fail-closed).
	w, err := NewWorker(store, nil, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() unexpected err: %v", err)
	}

	res, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("ProcessJob() unexpected err: %v", err)
	}
	if res.State != StateQuarantined {
		t.Fatalf("state = %q, want quarantined", res.State)
	}
	if res.JobStatus != ScanJobDeadLetter {
		t.Fatalf("job status = %q, want dead_letter (no infinite local retry loop)", res.JobStatus)
	}
	meta := store.recorded[0].Metadata
	if meta.Outcome != OutcomeIndeterminate || meta.DiagnosticCode != DiagnosticScannerNotConfigured ||
		meta.ScannerName != "unconfigured" || meta.ScannerVersion != "none" || !meta.ScannedAt.Equal(fixed) {
		t.Fatalf("unexpected unconfigured metadata: %+v", meta)
	}
}

func TestWorkerTimeoutRetriesAndExhaustion(t *testing.T) {
	fixed := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	slowScanner := ScannerFunc(func(ctx context.Context, _ ScanRequest) (ScanResponse, error) {
		<-ctx.Done()
		return ScanResponse{}, ctx.Err()
	})

	store := newFakeScanStore(testScanJob("job-t", "ev-t", 1, 3))
	cfg := DefaultWorkerConfig()
	cfg.LeaseDuration = 200 * time.Millisecond
	cfg.ScanTimeout = 30 * time.Millisecond
	cfg.ShutdownGrace = 100 * time.Millisecond
	cfg.Now = func() time.Time { return fixed }

	w, err := NewWorker(store, slowScanner, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}

	// Attempt 1 of 3 -> retryable failed, stays quarantined.
	res1, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("ProcessJob attempt 1 err: %v", err)
	}
	if res1.State != StateQuarantined || res1.JobStatus != ScanJobFailed {
		t.Fatalf("attempt 1 got state=%s job=%s, want quarantined/failed", res1.State, res1.JobStatus)
	}
	if store.recorded[0].Metadata.Outcome != OutcomeTimeout {
		t.Fatalf("outcome = %q, want timeout", store.recorded[0].Metadata.Outcome)
	}
	if !store.recorded[0].NextAttemptAt.After(fixed) {
		t.Fatalf("expected future retry backoff, got %v", store.recorded[0].NextAttemptAt)
	}

	// Attempt 3 of 3 -> dead_letter, stays quarantined under default policy.
	exhaustedJob := testScanJob("job-t", "ev-t", 3, 3)
	res3, err := w.ProcessJob(context.Background(), exhaustedJob)
	if err != nil {
		t.Fatalf("ProcessJob attempt 3 err: %v", err)
	}
	if res3.State != StateQuarantined || res3.JobStatus != ScanJobDeadLetter {
		t.Fatalf("attempt 3 got state=%s job=%s, want quarantined/dead_letter", res3.State, res3.JobStatus)
	}
}

func TestWorkerTransientUnavailableAndRejectOnExhausted(t *testing.T) {
	store := newFakeScanStore(testScanJob("job-u", "ev-u", 3, 3))
	unavailable := ScannerFunc(func(_ context.Context, _ ScanRequest) (ScanResponse, error) {
		return ScanResponse{ScannerName: "av", ScannerVersion: "2.0"}, ErrScannerUnavailable
	})

	cfg := DefaultWorkerConfig()
	cfg.Policy = Policy{RejectInfected: true, RejectUnsupported: true, RejectOnExhausted: true}
	w, err := NewWorker(store, unavailable, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}

	res, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("ProcessJob() err: %v", err)
	}
	if res.State != StateRejected || res.JobStatus != ScanJobDeadLetter {
		t.Fatalf("got state=%s job=%s, want rejected/dead_letter", res.State, res.JobStatus)
	}
	if store.recorded[0].Metadata.DiagnosticCode != DiagnosticScannerUnavailable {
		t.Fatalf("diagnostic code = %q, want %q", store.recorded[0].Metadata.DiagnosticCode, DiagnosticScannerUnavailable)
	}
}

func TestWorkerCleanAndInfectedAndStreamClosing(t *testing.T) {
	var closed atomic.Bool
	streamBody := "opaque stream bytes"

	cleanScanner := ScannerFunc(func(_ context.Context, req ScanRequest) (ScanResponse, error) {
		if req.Reader == nil {
			t.Fatal("expected stream reader from OpenStream")
		}
		data, _ := io.ReadAll(req.Reader)
		if string(data) != streamBody {
			t.Fatalf("unexpected stream data: %q", string(data))
		}
		return ScanResponse{
			Outcome:        OutcomeClean,
			ScannerName:    "test-av",
			ScannerVersion: "1.0.0",
			DiagnosticCode: DiagnosticClean,
		}, nil
	})

	store := newFakeScanStore(testScanJob("job-c", "ev-c", 1, 3))
	cfg := DefaultWorkerConfig()
	cfg.OpenStream = func(_ context.Context, _ ObjectRef) (io.ReadCloser, error) {
		return &closingReader{r: strings.NewReader(streamBody), onClose: func() { closed.Store(true) }}, nil
	}

	w, err := NewWorker(store, cleanScanner, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}
	res, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("ProcessJob() err: %v", err)
	}
	if res.State != StateAvailable || res.JobStatus != ScanJobCompleted {
		t.Fatalf("got state=%s job=%s, want available/completed", res.State, res.JobStatus)
	}
	if !closed.Load() {
		t.Fatal("expected OpenStream reader to be closed")
	}

	// Repeat exact callback (with unpinned wall clock) -> idempotent no-op.
	resDup, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("duplicate ProcessJob() err: %v", err)
	}
	if resDup.Applied || resDup.State != StateAvailable {
		t.Fatalf("duplicate got applied=%v state=%s, want false/available", resDup.Applied, resDup.State)
	}

	// Conflicting outcome on the same idempotency key MUST still fail with ErrScanCallbackConflict.
	infectedScanner := ScannerFunc(func(_ context.Context, _ ScanRequest) (ScanResponse, error) {
		return ScanResponse{
			Outcome:        OutcomeInfected,
			ScannerName:    "test-av",
			ScannerVersion: "1.0.0",
			DiagnosticCode: DiagnosticMalwareDetected,
		}, nil
	})
	conflictWorker, err := NewWorker(store, infectedScanner, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker(conflictWorker) err: %v", err)
	}
	if _, err := conflictWorker.ProcessJob(context.Background(), store.jobs[0]); !errors.Is(err, ErrScanCallbackConflict) {
		t.Fatalf("conflicting callback err = %v, want ErrScanCallbackConflict", err)
	}
	store.mu.Lock()
	stateAfterConflict := store.states["ev-c"]
	store.mu.Unlock()
	if stateAfterConflict != StateAvailable {
		t.Fatalf("state after conflict = %q, want available", stateAfterConflict)
	}
}

func TestWorkerBoundsConcurrency(t *testing.T) {
	const totalJobs = 6
	const maxConc = 2

	jobs := make([]ScanJob, totalJobs)
	for i := range totalJobs {
		j := testScanJob("job-"+string(rune('a'+i)), "ev-"+string(rune('a'+i)), 0, 3)
		j.Status = ScanJobPending
		j.LockedBy = nil
		jobs[i] = j
	}
	store := newFakeScanStore(jobs...)

	var active, peak atomic.Int32
	scanner := ScannerFunc(func(_ context.Context, _ ScanRequest) (ScanResponse, error) {
		cur := active.Add(1)
		for {
			p := peak.Load()
			if cur <= p || peak.CompareAndSwap(p, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		active.Add(-1)
		return ScanResponse{Outcome: OutcomeClean, ScannerName: "test-av", ScannerVersion: "1.0"}, nil
	})

	cfg := DefaultWorkerConfig()
	cfg.BatchSize = 6
	cfg.MaxConcurrency = maxConc
	cfg.PollInterval = 10 * time.Millisecond
	cfg.LeaseDuration = 2 * time.Second
	cfg.ScanTimeout = 500 * time.Millisecond
	cfg.ShutdownGrace = 1 * time.Second

	w, err := NewWorker(store, scanner, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.Run(ctx)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		count := len(store.results)
		store.mu.Unlock()
		if count == totalJobs {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done

	if peak.Load() > maxConc {
		t.Fatalf("peak concurrency = %d, want <= %d", peak.Load(), maxConc)
	}
	store.mu.Lock()
	got := len(store.results)
	store.mu.Unlock()
	if got != totalJobs {
		t.Fatalf("processed %d jobs, want %d", got, totalJobs)
	}
}

func TestWorkerRejectsUnknownOutcomeFailClosed(t *testing.T) {
	store := newFakeScanStore(testScanJob("job-x", "ev-x", 1, 3))
	weird := ScannerFunc(func(_ context.Context, _ ScanRequest) (ScanResponse, error) {
		return ScanResponse{Outcome: ScanOutcome("probably-fine"), ScannerName: "weird", ScannerVersion: "0.1"}, nil
	})
	w, err := NewWorker(store, weird, nil, DefaultWorkerConfig())
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}
	res, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("ProcessJob() err: %v", err)
	}
	if res.State != StateQuarantined || res.JobStatus != ScanJobDeadLetter {
		t.Fatalf("unknown outcome got state=%s job=%s, want quarantined/dead_letter", res.State, res.JobStatus)
	}
	if store.recorded[0].Metadata.Outcome != OutcomeIndeterminate {
		t.Fatalf("outcome = %q, want indeterminate", store.recorded[0].Metadata.Outcome)
	}
}

func TestNewWorkerValidation(t *testing.T) {
	store := newFakeScanStore()
	cfg := DefaultWorkerConfig()
	if _, err := NewWorker(nil, nil, nil, cfg); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for nil store, got %v", err)
	}
	cfg.ScanTimeout = cfg.LeaseDuration
	if _, err := NewWorker(store, nil, nil, cfg); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when ScanTimeout >= LeaseDuration, got %v", err)
	}
	cfg = DefaultWorkerConfig()
	cfg.ShutdownGrace = cfg.LeaseDuration
	if _, err := NewWorker(store, nil, nil, cfg); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument when ShutdownGrace >= LeaseDuration, got %v", err)
	}
}

func TestRetryPolicyNextDelay(t *testing.T) {
	p := RetryPolicy{BaseDelay: 1 * time.Second, MaxDelay: 5 * time.Second, MaxAttempts: 5}
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 1 * time.Second},
		{1, 1 * time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 5 * time.Second},
		{100, 5 * time.Second},
	}
	for _, tc := range cases {
		if got := p.NextDelay(tc.attempt); got != tc.want {
			t.Errorf("NextDelay(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestWorkerConcurrentDuplicateCallbacksIdempotent(t *testing.T) {
	const goroutines = 12
	fixed := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	job := testScanJob("job-dup", "ev-dup", 1, 3)
	store := newFakeScanStore(job)
	scanner := ScannerFunc(func(_ context.Context, _ ScanRequest) (ScanResponse, error) {
		return ScanResponse{
			Outcome:        OutcomeClean,
			ScannerName:    "test-av",
			ScannerVersion: "1.0.0",
			ScannedAt:      fixed,
			DiagnosticCode: DiagnosticClean,
		}, nil
	})
	cfg := DefaultWorkerConfig()
	cfg.Now = func() time.Time { return fixed }

	w, err := NewWorker(store, scanner, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}

	var wg sync.WaitGroup
	var appliedCount atomic.Int32
	errs := make(chan error, goroutines)
	start := make(chan struct{})

	for range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := w.ProcessJob(context.Background(), job)
			if err != nil {
				errs <- err
				return
			}
			if res.State != StateAvailable {
				errs <- errors.New("expected available state")
				return
			}
			if res.Applied {
				appliedCount.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent duplicate callback failed: %v", err)
	}
	if appliedCount.Load() != 1 {
		t.Fatalf("appliedCount = %d, want 1", appliedCount.Load())
	}
}

func TestWorkerGracefulShutdownNoGoroutineLeak(t *testing.T) {
	before := runtime.NumGoroutine()

	jobs := make([]ScanJob, 4)
	for i := range jobs {
		j := testScanJob("job-sd-"+string(rune('a'+i)), "ev-sd-"+string(rune('a'+i)), 0, 3)
		j.Status = ScanJobPending
		j.LockedBy = nil
		jobs[i] = j
	}
	store := newFakeScanStore(jobs...)

	started := make(chan struct{}, len(jobs))
	scanner := ScannerFunc(func(ctx context.Context, _ ScanRequest) (ScanResponse, error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return ScanResponse{}, ctx.Err()
		case <-time.After(50 * time.Millisecond):
			return ScanResponse{
				Outcome:        OutcomeError,
				ScannerName:    "test-av",
				ScannerVersion: "1.0.0",
				DiagnosticCode: DiagnosticScannerUnavailable,
				Retryable:      true,
			}, ErrScannerUnavailable
		}
	})

	cfg := DefaultWorkerConfig()
	cfg.BatchSize = 4
	cfg.MaxConcurrency = 2
	cfg.PollInterval = 10 * time.Millisecond
	cfg.LeaseDuration = 2 * time.Second
	cfg.ScanTimeout = 500 * time.Millisecond
	cfg.ShutdownGrace = 200 * time.Millisecond

	w, err := NewWorker(store, scanner, nil, cfg)
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = w.Run(ctx)
	}()

	// Wait until at least one scan is actively in flight, then cancel mid-flight.
	select {
	case <-started:
	case <-time.After(1 * time.Second):
		cancel()
		t.Fatal("timed out waiting for scan job to start")
	}
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Worker.Run did not exit cleanly after context cancellation")
	}

	// Allow runtime scheduler a brief window to reap exiting goroutines.
	deadline := time.Now().Add(500 * time.Millisecond)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutine leak detected: before=%d after=%d", before, after)
	}
}

func TestWorkerSanitizesSecretsAndRawPayloadDiagnostics(t *testing.T) {
	store := newFakeScanStore(testScanJob("job-sec", "ev-sec", 1, 3))
	leaky := ScannerFunc(func(_ context.Context, _ ScanRequest) (ScanResponse, error) {
		return ScanResponse{
			Outcome:           OutcomeError,
			ScannerName:       "clamav\x00adapter",
			ScannerVersion:    "1.4\n2",
			DiagnosticCode:    DiagnosticScannerError,
			DiagnosticMessage: "raw=%PDF-1.7\x00 s3_secret_access_key=topsecret Authorization: Bearer jwt.tok.val postgres://u:dbpass@host/db token=abc123\n" + strings.Repeat("X", 800),
			Retryable:         false,
		}, nil
	})
	w, err := NewWorker(store, leaky, nil, DefaultWorkerConfig())
	if err != nil {
		t.Fatalf("NewWorker() err: %v", err)
	}
	res, err := w.ProcessJob(context.Background(), store.jobs[0])
	if err != nil {
		t.Fatalf("ProcessJob() err: %v", err)
	}
	if res.State != StateQuarantined || res.JobStatus != ScanJobDeadLetter {
		t.Fatalf("got state=%s job=%s, want quarantined/dead_letter", res.State, res.JobStatus)
	}
	meta := store.recorded[0].Metadata
	for _, secret := range []string{"topsecret", "jwt.tok.val", "dbpass", "abc123"} {
		if strings.Contains(meta.DiagnosticMessage, secret) {
			t.Fatalf("secret %q leaked into recorded metadata: %q", secret, meta.DiagnosticMessage)
		}
	}
	if strings.ContainsAny(meta.ScannerName+meta.ScannerVersion+meta.DiagnosticMessage, "\x00\r\n") {
		t.Fatalf("control/newline bytes leaked into recorded metadata: %+v", meta)
	}
	if len(meta.DiagnosticMessage) > maxDiagnosticMessageLen {
		t.Fatalf("DiagnosticMessage exceeded bound: len=%d max=%d", len(meta.DiagnosticMessage), maxDiagnosticMessageLen)
	}
}

type closingReader struct {
	r       io.Reader
	onClose func()
}

func (c *closingReader) Read(p []byte) (int, error) { return c.r.Read(p) }
func (c *closingReader) Close() error               { c.onClose(); return nil }
