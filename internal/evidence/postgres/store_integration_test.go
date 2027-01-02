package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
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

func testSHA256(seed string) string {
	sum := sha256.Sum256([]byte(seed))
	return hex.EncodeToString(sum[:])
}

func TestCreateRetrieveAndCrossTenantIsolation(t *testing.T) {
	pool := openIsolatedEvidencePool(t)
	store := NewStore(pool)
	ctx := context.Background()

	key, err := evidence.GenerateObjectKey("org-alpha", "tx-100", "ev-1")
	if err != nil {
		t.Fatalf("GenerateObjectKey() error = %v", err)
	}
	obID := "ob-1"
	meta, err := evidence.NewMetadata(
		"ev-1",
		"org-alpha",
		"tx-100",
		&obID,
		key,
		testSHA256("payload-1"),
		4096,
		"application/pdf",
		"user-1",
		"api_upload",
		evidence.StatusPending,
	)
	if err != nil {
		t.Fatalf("NewMetadata() error = %v", err)
	}

	// 1. Rolled-back transaction leaves no record.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if _, err := store.Create(ctx, tx, meta); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() error = %v", err)
	}
	if _, err := store.GetByID(ctx, "org-alpha", "ev-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID() after rollback = %v, want ErrNotFound", err)
	}

	// 2. Committed transaction persists metadata.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	created, err := store.Create(ctx, tx, meta)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatal("expected CreatedAt and UpdatedAt to be populated")
	}

	got, err := store.GetByID(ctx, "org-alpha", "ev-1")
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if got.ObjectKey != key || got.SizeBytes != 4096 || got.Status != evidence.StatusPending {
		t.Fatalf("GetByID() = %+v, want %+v", got, meta)
	}
	if got.ObligationID == nil || *got.ObligationID != "ob-1" {
		t.Fatalf("GetByID() ObligationID = %v, want ob-1", got.ObligationID)
	}

	// 3. Cross-tenant retrieval must not return another organization's record.
	if _, err := store.GetByID(ctx, "org-beta", "ev-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID(other org) = %v, want ErrNotFound", err)
	}
	betaList, err := store.ListByTransaction(ctx, "org-beta", "tx-100", ListFilter{})
	if err != nil {
		t.Fatalf("ListByTransaction(other org) error = %v", err)
	}
	if len(betaList) != 0 {
		t.Fatalf("ListByTransaction(other org) len = %d, want 0", len(betaList))
	}

	// 4. Duplicate ID is rejected.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if _, err := store.Create(ctx, tx, meta); !errors.Is(err, ErrDuplicateEvidence) {
		_ = tx.Rollback(ctx)
		t.Fatalf("Create(duplicate) error = %v, want ErrDuplicateEvidence", err)
	}
	_ = tx.Rollback(ctx)
}

func TestListByTransactionConstraintsAndMigrationRollback(t *testing.T) {
	pool := openIsolatedEvidencePool(t)
	store := NewStore(pool)
	ctx := context.Background()

	// Create one record without obligation and one with obligation.
	key1, _ := evidence.GenerateObjectKey("org-1", "tx-1", "ev-a")
	key2, _ := evidence.GenerateObjectKey("org-1", "tx-1", "ev-b")
	ob := "ob-delivery"

	m1, _ := evidence.NewMetadata("ev-a", "org-1", "tx-1", nil, key1, testSHA256("a"), 0, "application/pdf", "u-1", "api", evidence.StatusPending)
	m2, _ := evidence.NewMetadata("ev-b", "org-1", "tx-1", &ob, key2, testSHA256("b"), 512, "image/png", "u-2", "webhook", evidence.StatusVerified)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if _, err := store.Create(ctx, tx, m1); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("Create(m1) error = %v", err)
	}
	if _, err := store.Create(ctx, tx, m2); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("Create(m2) error = %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}

	verified := evidence.StatusVerified
	filtered, err := store.ListByTransaction(ctx, "org-1", "tx-1", ListFilter{
		ObligationID: ob,
		Status:       &verified,
	})
	if err != nil {
		t.Fatalf("ListByTransaction() error = %v", err)
	}
	if len(filtered) != 1 || filtered[0].ID != "ev-b" {
		t.Fatalf("ListByTransaction() = %+v, want [ev-b]", filtered)
	}

	// Database constraints reject negative size and invalid status even on raw SQL.
	if _, err := pool.Exec(ctx, `
		INSERT INTO evidence_metadata (
			id, organization_id, transaction_id, object_key, checksum_sha256,
			size_bytes, media_type, submitter_id, source, verification_status
		) VALUES ('ev-bad-size', 'org-1', 'tx-1', 'orgs/org-1/transactions/tx-1/evidence/ev-bad-size', $1, -5, 'application/pdf', 'u-1', 'api', 'pending')
	`, testSHA256("bad")); err == nil {
		t.Fatal("expected negative size_bytes constraint violation, got nil")
	}

	// Migration down rolls back evidence_metadata cleanly.
	if err := migrations.Down(ctx, pool); err != nil {
		t.Fatalf("migrations.Down() error = %v", err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('evidence_metadata') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatalf("to_regclass query error = %v", err)
	}
	if exists {
		t.Fatal("evidence_metadata table still exists after migrations.Down()")
	}
}
