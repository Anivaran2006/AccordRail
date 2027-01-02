package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/reconciliation"
	"github.com/Raizeo/AccordRail/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("DATABASE_URL is not set in CI; PostgreSQL reconciliation integration tests must not be skipped")
		}
		t.Skip("DATABASE_URL is not set; skipping PostgreSQL reconciliation integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New() error = %v", err)
	}
	t.Cleanup(pool.Close)

	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("pool.Ping() error = %v", err)
	}
	return pool
}

func openIsolatedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	basePool := openIntegrationPool(t)
	dsn := os.Getenv("DATABASE_URL")

	sanitized := strings.NewReplacer("/", "_", " ", "_", "-", "_").Replace(strings.ToLower(t.Name()))
	suffix := fmt.Sprintf("_%d", time.Now().UnixNano())
	prefix := "test_rec_"
	maxName := 63 - len(prefix) - len(suffix)
	if len(sanitized) > maxName {
		sanitized = sanitized[:maxName]
	}
	schema := prefix + sanitized + suffix
	ident := pgx.Identifier{schema}.Sanitize()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := basePool.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatalf("create isolated schema %s: %v", schema, err)
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
		t.Fatalf("pgxpool.ParseConfig() error = %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema

	scopedPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		_, _ = basePool.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
		t.Fatalf("pgxpool.NewWithConfig() error = %v", err)
	}
	// Registered after basePool.Close so LIFO cleanup drops schema before closing basePool.
	t.Cleanup(func() {
		scopedPool.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, _ = basePool.Exec(cleanupCtx, "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
	})

	if err := scopedPool.Ping(ctx); err != nil {
		t.Fatalf("scopedPool.Ping() error = %v", err)
	}
	if err := migrations.Up(ctx, scopedPool); err != nil {
		t.Fatalf("migrations.Up() in schema %s: %v", schema, err)
	}
	return scopedPool
}

func TestSubmitAndReplayIdempotent(t *testing.T) {
	t.Parallel()
	pool := openIsolatedPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	// Partial delivery + invoice overcharge produces 4 deterministic discrepancies.
	sub := baseSubmission()
	sub.IdempotencyKey = "idem-discrepancy"
	sub.Input.DeliveredQuantity = 9_800
	sub.Input.AcceptedQuantity = 9_750

	first, created1, err := store.Submit(ctx, sub)
	if err != nil || !created1 {
		t.Fatalf("first Submit() = (%v, %v), want created=true err=nil", created1, err)
	}
	if first.Run.Status != reconciliation.StatusDiscrepancyDetected {
		t.Fatalf("status = %q, want %q", first.Run.Status, reconciliation.StatusDiscrepancyDetected)
	}
	if len(first.Run.Discrepancies) != 4 {
		t.Fatalf("discrepancies = %d, want 4", len(first.Run.Discrepancies))
	}

	// Retry with equivalent normalized representation (GMT zone + whitespace + different actor).
	retry := sub
	retry.IdempotencyKey = "  idem-discrepancy  "
	retry.InitiatedBy = "retry-actor"
	retry.Input.EvaluatedAt = sub.Input.EvaluatedAt.In(time.FixedZone("GMT", 0))

	second, created2, err := store.Submit(ctx, retry)
	if err != nil || created2 {
		t.Fatalf("replay Submit() = (%v, %v), want created=false err=nil", created2, err)
	}
	if second.ID != first.ID || !second.CreatedAt.Equal(first.CreatedAt) || second.InitiatedBy != "user-1" {
		t.Fatalf("replay did not return original run: first=%+v second=%+v", first, second)
	}
	if !reflect.DeepEqual(second.Run, first.Run) {
		t.Fatalf("replay run mismatch:\n first: %+v\nsecond: %+v", first.Run, second.Run)
	}

	// Rerun with a new idempotency key creates a second run without overwriting the first.
	rerun := sub
	rerun.IdempotencyKey = "idem-rerun-2"
	third, created3, err := store.Submit(ctx, rerun)
	if err != nil || !created3 || third.ID == first.ID {
		t.Fatalf("rerun Submit() = (%q, %v, %v), want new row", third.ID, created3, err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_runs`).Scan(&count); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if count != 2 {
		t.Fatalf("run count = %d, want 2", count)
	}
}

func TestSubmitIdempotencyConflict(t *testing.T) {
	t.Parallel()
	pool := openIsolatedPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	sub := baseSubmission()
	sub.IdempotencyKey = "idem-conflict"
	if _, created, err := store.Submit(ctx, sub); err != nil || !created {
		t.Fatalf("seed Submit() = (%v, %v), want (true, nil)", created, err)
	}

	// Different input quantity with same key -> conflict.
	diffQty := sub
	diffQty.Input.DeliveredQuantity = 9_999
	if _, _, err := store.Submit(ctx, diffQty); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different quantity error = %v, want ErrIdempotencyConflict", err)
	}

	// Different currency -> conflict.
	diffCur := sub
	diffCur.Input.ContractUnitPrice = testAmount(diffCur.Input.ContractUnitPrice.Amount(), "EUR")
	if _, _, err := store.Submit(ctx, diffCur); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different currency error = %v, want ErrIdempotencyConflict", err)
	}

	// Different rule_set_version with identical inputs and same org/op/key -> conflict.
	// Seed a historical 'v0' run directly in this isolated schema (without altering
	// the pure engine or adding a rule registry) and resubmit under 'v1'.
	v0Sub := baseSubmission()
	v0Sub.IdempotencyKey = "idem-rule-version-conflict"
	v0Sub.Input.RuleSetVersion = "v0"
	v0Norm, err := NormalizeSubmission(v0Sub)
	if err != nil {
		t.Fatalf("NormalizeSubmission(v0) error = %v", err)
	}
	v0FP, err := FingerprintSubmission(v0Norm)
	if err != nil {
		t.Fatalf("FingerprintSubmission(v0) error = %v", err)
	}
	v0Snap, err := json.Marshal(v0Norm.Input)
	if err != nil {
		t.Fatalf("marshal v0 snapshot: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO reconciliation_runs (
			organization_id, operation, idempotency_key, request_fingerprint,
			initiated_by, transaction_id, agreement_version_id, invoice_id,
			rule_set_version, evaluated_at, unit, status, input_snapshot
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'matched', $12::jsonb)
	`,
		v0Norm.OrganizationID, v0Norm.Operation, v0Norm.IdempotencyKey, v0FP,
		v0Norm.InitiatedBy, v0Norm.Input.TransactionID, v0Norm.Input.AgreementVersionID,
		v0Norm.Input.InvoiceID, v0Norm.Input.RuleSetVersion, v0Norm.Input.EvaluatedAt,
		v0Norm.Input.Unit, string(v0Snap),
	); err != nil {
		t.Fatalf("seed v0 reconciliation run: %v", err)
	}

	v1Sub := v0Sub
	v1Sub.Input.RuleSetVersion = reconciliation.RuleSetV1
	if _, _, err := store.Submit(ctx, v1Sub); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different rule_set_version error = %v, want ErrIdempotencyConflict", err)
	}

	// NULL organization_id deduplicates separately from non-NULL orgs (and conflicts with itself).
	nullOrg := sub
	nullOrg.OrganizationID = nil
	if _, created, err := store.Submit(ctx, nullOrg); err != nil || !created {
		t.Fatalf("NULL org Submit() = (%v, %v), want (true, nil)", created, err)
	}
	nullOrgConflict := nullOrg
	nullOrgConflict.Input.AcceptedQuantity = 9_500
	if _, _, err := store.Submit(ctx, nullOrgConflict); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("NULL org conflict error = %v, want ErrIdempotencyConflict", err)
	}
}

func TestSubmitScopedByOrganizationAndOperation(t *testing.T) {
	t.Parallel()
	pool := openIsolatedPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	org1 := "11111111-1111-1111-1111-111111111111"
	org2 := "22222222-2222-2222-2222-222222222222"

	s1 := baseSubmission()
	s1.OrganizationID = &org1
	s1.IdempotencyKey = "shared-key"
	r1, created1, err := store.Submit(ctx, s1)
	if err != nil || !created1 {
		t.Fatalf("org1 Submit() = (%v, %v), want (true, nil)", created1, err)
	}

	s2 := baseSubmission()
	s2.OrganizationID = &org2
	s2.IdempotencyKey = "shared-key"
	s2.Input.DeliveredQuantity = 9_000
	r2, created2, err := store.Submit(ctx, s2)
	if err != nil || !created2 || r2.ID == r1.ID {
		t.Fatalf("org2 Submit() = (%q, %v, %v), want distinct created run", r2.ID, created2, err)
	}

	sOp := baseSubmission()
	sOp.OrganizationID = &org1
	sOp.Operation = "reconciliation.run.rerun"
	sOp.IdempotencyKey = "shared-key"
	r3, created3, err := store.Submit(ctx, sOp)
	if err != nil || !created3 || r3.ID == r1.ID {
		t.Fatalf("different operation Submit() = (%q, %v, %v), want distinct created run", r3.ID, created3, err)
	}

	// Cross-organization GetByID must return ErrNotFound.
	if _, err := store.GetByID(ctx, &org2, r1.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org GetByID() error = %v, want ErrNotFound", err)
	}
	loaded, err := store.GetByID(ctx, &org1, r1.ID)
	if err != nil || loaded.ID != r1.ID || !reflect.DeepEqual(loaded.Run, r1.Run) {
		t.Fatalf("GetByID() = (%+v, %v), want matching run", loaded, err)
	}
}

func TestSubmitConcurrentDuplicates(t *testing.T) {
	t.Parallel()
	pool := openIsolatedPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	const workers = 6
	sub := baseSubmission()
	sub.IdempotencyKey = "idem-concurrent"
	sub.Input.DeliveredQuantity = 9_800
	sub.Input.AcceptedQuantity = 9_750

	start := make(chan struct{})
	var wg sync.WaitGroup
	runs := make([]StoredRun, workers)
	created := make([]bool, workers)
	errs := make([]error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			runs[idx], created[idx], errs[idx] = store.Submit(ctx, sub)
		}(i)
	}
	close(start)
	wg.Wait()

	createdCount := 0
	var firstID string
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d Submit() error = %v", i, errs[i])
		}
		if created[i] {
			createdCount++
		}
		if firstID == "" {
			firstID = runs[i].ID
		} else if runs[i].ID != firstID {
			t.Fatalf("worker %d got run ID %s, want %s", i, runs[i].ID, firstID)
		}
		if len(runs[i].Run.Discrepancies) != 4 {
			t.Fatalf("worker %d discrepancies = %d, want 4", i, len(runs[i].Run.Discrepancies))
		}
	}
	if createdCount != 1 {
		t.Fatalf("createdCount = %d, want 1", createdCount)
	}

	var runRows, discRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_runs`).Scan(&runRows); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_discrepancies`).Scan(&discRows); err != nil {
		t.Fatalf("count discrepancies: %v", err)
	}
	if runRows != 1 || discRows != 4 {
		t.Fatalf("rows = (runs=%d, discrepancies=%d), want (1, 4)", runRows, discRows)
	}
}

func TestSubmitRollsBackOnDiscrepancyFailure(t *testing.T) {
	t.Parallel()
	pool := openIsolatedPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	sub := baseSubmission()
	sub.IdempotencyKey = "idem-rollback"
	sub.Input.DeliveredQuantity = 9_800
	sub.Input.AcceptedQuantity = 9_750

	sentinel := errors.New("injected discrepancy persistence failure")
	_, _, err := store.submit(ctx, sub, func() error { return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatalf("submit() error = %v, want %v", err, sentinel)
	}

	var runRows, discRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_runs`).Scan(&runRows); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_discrepancies`).Scan(&discRows); err != nil {
		t.Fatalf("count discrepancies: %v", err)
	}
	if runRows != 0 || discRows != 0 {
		t.Fatalf("expected atomic rollback leaving 0 rows, got runs=%d discrepancies=%d", runRows, discRows)
	}

	// Idempotency key must remain unused after rollback, so retry succeeds cleanly.
	stored, created, err := store.Submit(ctx, sub)
	if err != nil || !created || len(stored.Run.Discrepancies) != 4 {
		t.Fatalf("retry after rollback = (created=%v, disc=%d, err=%v), want (true, 4, nil)", created, len(stored.Run.Discrepancies), err)
	}
}

func TestSubmitRejectsInvalidInputWithoutPersisting(t *testing.T) {
	t.Parallel()
	pool := openIsolatedPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	badRule := baseSubmission()
	badRule.IdempotencyKey = "idem-bad-rule"
	badRule.Input.RuleSetVersion = "v2"
	if _, _, err := store.Submit(ctx, badRule); !errors.Is(err, reconciliation.ErrUnknownRuleSet) {
		t.Fatalf("unknown rule set error = %v, want ErrUnknownRuleSet", err)
	}

	negQty := baseSubmission()
	negQty.IdempotencyKey = "idem-neg"
	negQty.Input.DeliveredQuantity = -1
	if _, _, err := store.Submit(ctx, negQty); !errors.Is(err, reconciliation.ErrNegativeValue) {
		t.Fatalf("negative qty error = %v, want ErrNegativeValue", err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM reconciliation_runs`).Scan(&count); err != nil {
		t.Fatalf("count runs: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 persisted runs after invalid submissions, got %d", count)
	}
}
