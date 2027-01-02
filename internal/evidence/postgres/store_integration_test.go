package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/evidence"
	"github.com/Raizeo/AccordRail/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIsolatedEvidencePool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("DATABASE_URL is not set in CI; evidence PostgreSQL integration tests must not be skipped")
		}
		t.Skip("DATABASE_URL is not set; skipping evidence PostgreSQL integration tests")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	basePool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(basePool.Close)

	sanitized := strings.NewReplacer("/", "_", " ", "_", "-", "_").Replace(strings.ToLower(t.Name()))
	suffix := fmt.Sprintf("_%d", time.Now().UnixNano())
	prefix := "test_evi_"
	maxLen := 63 - len(prefix) - len(suffix)
	if len(sanitized) > maxLen {
		sanitized = sanitized[:maxLen]
	}
	schema := prefix + sanitized + suffix
	ident := pgx.Identifier{schema}.Sanitize()

	if _, err := basePool.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
		t.Fatalf("ParseConfig: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema

	scopedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
		t.Fatalf("NewWithConfig: %v", err)
	}
	t.Cleanup(func() {
		scopedPool.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, _ = basePool.Exec(cleanupCtx, "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
	})

	if err := migrations.Up(ctx, scopedPool); err != nil {
		t.Fatalf("migrations.Up: %v", err)
	}
	return scopedPool
}

func makeRegisterInput(id, orgID string) RegisterInput {
	return RegisterInput{
		ID:             id,
		OrganizationID: orgID,
		TransactionID:  "tx-1",
		Object: evidence.ObjectRef{
			Bucket:      "accordrail-evidence",
			Key:         orgID + "/" + id + ".pdf",
			ContentType: "application/pdf",
			SizeBytes:   512,
			SHA256:      strings.Repeat("b", 64),
		},
		Filename:    "delivery.pdf",
		CreatedBy:   "user-1",
		MaxAttempts: 3,
	}
}

func TestQuarantineLifecycleIdempotencyAndGuards(t *testing.T) {
	pool := openIsolatedEvidencePool(t)
	store := NewStore(pool)
	ctx := context.Background()

	// 1. Register defaults to quarantined.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	art, err := store.RegisterQuarantined(ctx, tx, makeRegisterInput("ev-clean", "org-a"))
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("RegisterQuarantined: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if art.LifecycleState != evidence.StateQuarantined || art.InitialJobID == "" {
		t.Fatalf("expected quarantined artifact with initial job, got %+v", art)
	}

	// Cross-org access denied with ErrNotFound.
	if _, err := store.GetByID(ctx, "org-b", "ev-clean"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org GetByID err = %v, want ErrNotFound", err)
	}
	if _, err := store.AuthorizeDownload(ctx, "org-b", "ev-clean"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org AuthorizeDownload err = %v, want ErrNotFound", err)
	}

	// Download guard blocks quarantined artifact.
	if _, err := store.AuthorizeDownload(ctx, "org-a", "ev-clean"); !errors.Is(err, evidence.ErrEvidenceQuarantined) {
		t.Fatalf("quarantined AuthorizeDownload err = %v, want ErrEvidenceQuarantined", err)
	}

	// 2. Claim scan job and record clean outcome.
	jobs, err := store.ClaimScanBatch(ctx, "worker-1", 30*time.Second, 5)
	if err != nil {
		t.Fatalf("ClaimScanBatch: %v", err)
	}
	if len(jobs) != 1 || jobs[0].EvidenceID != "ev-clean" || jobs[0].Attempts != 1 {
		t.Fatalf("unexpected claimed jobs: %+v", jobs)
	}

	scannedAt := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	cleanReq := evidence.RecordScanRequest{
		Job: jobs[0],
		Metadata: evidence.ScanMetadata{
			ScanID:            jobs[0].ID,
			IdempotencyKey:    "job:" + jobs[0].ID + ":attempt:1",
			ScannerName:       "test-av",
			ScannerVersion:    "1.0",
			ScannedAt:         scannedAt,
			Outcome:           evidence.OutcomeClean,
			Attempt:           1,
			DiagnosticCode:    evidence.DiagnosticClean,
			DiagnosticMessage: "no threats detected",
		},
		NextJobStatus: evidence.ScanJobCompleted,
		Policy:        evidence.DefaultPolicy(),
	}

	res, err := store.RecordScanOutcome(ctx, cleanReq)
	if err != nil {
		t.Fatalf("RecordScanOutcome clean: %v", err)
	}
	if !res.Applied || res.State != evidence.StateAvailable || res.JobStatus != evidence.ScanJobCompleted {
		t.Fatalf("unexpected clean result: %+v", res)
	}

	// Download now allowed for owning org.
	if _, err := store.AuthorizeDownload(ctx, "org-a", "ev-clean"); err != nil {
		t.Fatalf("AuthorizeDownload clean err = %v, want nil", err)
	}

	// Exact duplicate callback is idempotent no-op.
	dupRes, err := store.RecordScanOutcome(ctx, cleanReq)
	if err != nil {
		t.Fatalf("duplicate RecordScanOutcome err: %v", err)
	}
	if dupRes.Applied || dupRes.State != evidence.StateAvailable {
		t.Fatalf("expected idempotent no-op, got %+v", dupRes)
	}

	// Conflicting callback with same idempotency key fails.
	conflictReq := cleanReq
	conflictReq.Metadata.Outcome = evidence.OutcomeInfected
	if _, err := store.RecordScanOutcome(ctx, conflictReq); !errors.Is(err, evidence.ErrScanCallbackConflict) {
		t.Fatalf("conflict callback err = %v, want ErrScanCallbackConflict", err)
	}

	// Immutability trigger blocks UPDATE/DELETE on evidence_scan_results.
	if _, err := pool.Exec(ctx, `UPDATE evidence_scan_results SET outcome = 'infected'`); err == nil {
		t.Fatal("expected immutability trigger to reject UPDATE on evidence_scan_results")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM evidence_scan_results`); err == nil {
		t.Fatal("expected immutability trigger to reject DELETE on evidence_scan_results")
	}

	// DB check constraint prevents available without clean outcome.
	if _, err := pool.Exec(ctx, `UPDATE evidence_artifacts SET last_scan_outcome = 'infected' WHERE id = 'ev-clean'`); err == nil {
		t.Fatal("expected check constraint to block available artifact with non-clean outcome")
	}

	history, err := store.ListScanHistory(ctx, "org-a", "ev-clean")
	if err != nil {
		t.Fatalf("ListScanHistory: %v", err)
	}
	if len(history) != 1 || history[0].Outcome != evidence.OutcomeClean {
		t.Fatalf("unexpected scan history: %+v", history)
	}
}

func TestInfectedRejectionAndMigrationRoundTrip(t *testing.T) {
	pool := openIsolatedEvidencePool(t)
	store := NewStore(pool)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.RegisterQuarantined(ctx, tx, makeRegisterInput("ev-bad", "org-a")); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("RegisterQuarantined: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	jobs, err := store.ClaimScanBatch(ctx, "worker-1", 30*time.Second, 5)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ClaimScanBatch: jobs=%d err=%v", len(jobs), err)
	}

	res, err := store.RecordScanOutcome(ctx, evidence.RecordScanRequest{
		Job: jobs[0],
		Metadata: evidence.ScanMetadata{
			ScanID:            jobs[0].ID,
			IdempotencyKey:    "job:" + jobs[0].ID + ":attempt:1",
			ScannerName:       "test-av",
			ScannerVersion:    "1.0",
			ScannedAt:         time.Now().UTC(),
			Outcome:           evidence.OutcomeInfected,
			Attempt:           1,
			DiagnosticCode:    evidence.DiagnosticMalwareDetected,
			DiagnosticMessage: "signature matched",
		},
		NextJobStatus: evidence.ScanJobCompleted,
		Policy:        evidence.DefaultPolicy(),
	})
	if err != nil {
		t.Fatalf("RecordScanOutcome infected: %v", err)
	}
	if res.State != evidence.StateRejected {
		t.Fatalf("state = %q, want rejected", res.State)
	}
	if _, err := store.AuthorizeDownload(ctx, "org-a", "ev-bad"); !errors.Is(err, evidence.ErrEvidenceRejected) {
		t.Fatalf("rejected AuthorizeDownload err = %v, want ErrEvidenceRejected", err)
	}

	// Verify paired Down/Up migration round-trip.
	if err := migrations.Down(ctx, pool); err != nil {
		t.Fatalf("migrations.Down: %v", err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatalf("migrations.Up after Down: %v", err)
	}
}

func TestConcurrentDuplicateCallbacksAndRedactedDiagnostics(t *testing.T) {
	pool := openIsolatedEvidencePool(t)
	store := NewStore(pool)
	ctx := context.Background()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.RegisterQuarantined(ctx, tx, makeRegisterInput("ev-race", "org-a")); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("RegisterQuarantined: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	jobs, err := store.ClaimScanBatch(ctx, "worker-1", 30*time.Second, 5)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("ClaimScanBatch: jobs=%d err=%v", len(jobs), err)
	}

	scannedAt := time.Date(2027, 1, 2, 12, 30, 0, 0, time.UTC)
	req := evidence.RecordScanRequest{
		Job: jobs[0],
		Metadata: evidence.ScanMetadata{
			ScanID:            jobs[0].ID,
			IdempotencyKey:    "job:" + jobs[0].ID + ":attempt:1",
			ScannerName:       "test-av",
			ScannerVersion:    "1.0",
			ScannedAt:         scannedAt,
			Outcome:           evidence.OutcomeClean,
			Attempt:           1,
			DiagnosticCode:    evidence.DiagnosticClean,
			DiagnosticMessage: "ok s3_secret_access_key=never_store\x00token=tok999",
		},
		NextJobStatus: evidence.ScanJobCompleted,
		Policy:        evidence.DefaultPolicy(),
	}

	const contenders = 8
	var wg sync.WaitGroup
	var appliedCount atomic.Int32
	errs := make(chan error, contenders)
	start := make(chan struct{})

	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := store.RecordScanOutcome(ctx, req)
			if err != nil {
				errs <- err
				return
			}
			if res.State != evidence.StateAvailable {
				errs <- fmt.Errorf("got state %q, want available", res.State)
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
		t.Fatalf("concurrent RecordScanOutcome failed: %v", err)
	}
	if appliedCount.Load() != 1 {
		t.Fatalf("appliedCount = %d, want 1", appliedCount.Load())
	}

	history, err := store.ListScanHistory(ctx, "org-a", "ev-race")
	if err != nil {
		t.Fatalf("ListScanHistory: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("len(history) = %d, want 1", len(history))
	}
	for _, secret := range []string{"never_store", "tok999", "\x00"} {
		if strings.Contains(history[0].DiagnosticMessage, secret) {
			t.Fatalf("secret/control %q persisted in evidence_scan_results: %q", secret, history[0].DiagnosticMessage)
		}
	}
}
