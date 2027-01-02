package migrations

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIntegrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("DATABASE_URL is not set in CI; PostgreSQL migration integration tests must not be skipped")
		}
		t.Skip("DATABASE_URL is not set; skipping PostgreSQL migration integration tests")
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

func openIsolatedMigrationPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	basePool := openIntegrationPool(t)
	dsn := os.Getenv("DATABASE_URL")

	sanitized := strings.NewReplacer("/", "_", " ", "_", "-", "_").Replace(strings.ToLower(t.Name()))
	suffix := fmt.Sprintf("_%d", time.Now().UnixNano())
	prefix := "test_mig_"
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
	// Registered after openIntegrationPool's basePool.Close so LIFO cleanup drops schema first.
	t.Cleanup(func() {
		scopedPool.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cleanupCancel()
		_, _ = basePool.Exec(cleanupCtx, "DROP SCHEMA IF EXISTS "+ident+" CASCADE")
	})

	if err := scopedPool.Ping(ctx); err != nil {
		t.Fatalf("scopedPool.Ping() error = %v", err)
	}
	return scopedPool
}

func objectExists(ctx context.Context, t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists); err != nil {
		t.Fatalf("to_regclass(%q) error = %v", name, err)
	}
	return exists
}

func ledgerVersions(ctx context.Context, t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT version FROM accordrail_schema_migrations ORDER BY version ASC`)
	if err != nil {
		t.Fatalf("query migration ledger: %v", err)
	}
	defer rows.Close()

	var versions []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan migration version: %v", err)
		}
		versions = append(versions, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate migration ledger: %v", err)
	}
	return versions
}

func TestUpAndDownEmbeddedMigrationsCommit(t *testing.T) {
	t.Parallel()
	pool := openIsolatedMigrationPool(t)
	ctx := context.Background()

	if err := Up(ctx, pool); err != nil {
		t.Fatalf("Up() error = %v", err)
	}
	versions, err := listUpMigrations(files)
	if err != nil {
		t.Fatal(err)
	}
	if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, versions) {
		t.Fatalf("ledger after Up = %v, want %v", got, versions)
	}
	for _, obj := range []string{"outbox_events", "idx_outbox_events_claimable", "idx_outbox_events_stale_lease"} {
		if !objectExists(ctx, t, pool, obj) {
			t.Fatalf("expected %s to exist after Up()", obj)
		}
	}

	// Re-running Up() is idempotent.
	if err := Up(ctx, pool); err != nil {
		t.Fatalf("second Up() error = %v", err)
	}
	if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, versions) {
		t.Fatalf("ledger after second Up = %v, want %v", got, versions)
	}

	rollbackToOutbox(t, pool, versions)
	// The remaining two migrations create the metadata and outbox tables.
	if err := Down(ctx, pool); err != nil {
		t.Fatalf("outbox Down() error = %v", err)
	}
	if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, versions[:1]) {
		t.Fatalf("ledger after outbox Down = %v, want %v", got, versions[:1])
	}
	for _, obj := range []string{"outbox_events", "idx_outbox_events_claimable", "idx_outbox_events_stale_lease"} {
		if objectExists(ctx, t, pool, obj) {
			t.Fatalf("expected %s to be absent after outbox Down()", obj)
		}
	}
	if err := Down(ctx, pool); err != nil {
		t.Fatalf("metadata Down() error = %v", err)
	}
	if got := ledgerVersions(ctx, t, pool); len(got) != 0 {
		t.Fatalf("ledger after final Down = %v, want empty", got)
	}
}

// Leave the transactional outbox at the head so its rollback and failpoints
// are exercised even as new embedded migrations are added.
func rollbackToOutbox(t *testing.T, pool *pgxpool.Pool, versions []string) {
	t.Helper()
	if len(versions) < 2 || versions[0] != "0001_platform_metadata.up.sql" || versions[1] != "0002_transactional_outbox.up.sql" {
		t.Fatalf("missing metadata or outbox migration at start of ledger: %v", versions)
	}
	ctx := context.Background()
	for i := len(versions) - 1; i >= 2; i-- {
		if err := Down(ctx, pool); err != nil {
			t.Fatalf("Down(%s): %v", versions[i], err)
		}
		if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, versions[:i]) {
			t.Fatalf("ledger after rolling back %s = %v, want %v", versions[i], got, versions[:i])
		}
	}
}

func TestUpRollsBackAfterExecBeforeLedger(t *testing.T) {
	t.Parallel()
	pool := openIsolatedMigrationPool(t)
	ctx := context.Background()

	fsys := fstest.MapFS{
		"0001_probe.up.sql":   {Data: []byte("CREATE TABLE probe_after_exec (id integer PRIMARY KEY);")},
		"0001_probe.down.sql": {Data: []byte("DROP TABLE IF EXISTS probe_after_exec;")},
	}

	sentinel := errors.New("failpoint after migration exec")
	err := up(ctx, pool, fsys, func(stage migrationStage, version string) error {
		if stage == migrationAfterExec && version == "0001_probe.up.sql" {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("up() error = %v, want %v", err, sentinel)
	}
	if objectExists(ctx, t, pool, "probe_after_exec") {
		t.Fatal("expected probe_after_exec DDL to be rolled back")
	}
	if got := ledgerVersions(ctx, t, pool); len(got) != 0 {
		t.Fatalf("expected empty ledger after rollback, got %v", got)
	}
}

func TestUpRollsBackAfterLedgerBeforeCommit(t *testing.T) {
	t.Parallel()
	pool := openIsolatedMigrationPool(t)
	ctx := context.Background()

	fsys := fstest.MapFS{
		"0001_probe.up.sql":   {Data: []byte("CREATE TABLE probe_after_ledger (id integer PRIMARY KEY);")},
		"0001_probe.down.sql": {Data: []byte("DROP TABLE IF EXISTS probe_after_ledger;")},
	}

	sentinel := errors.New("failpoint after ledger insert")
	err := up(ctx, pool, fsys, func(stage migrationStage, version string) error {
		if stage == migrationAfterLedger && version == "0001_probe.up.sql" {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("up() error = %v, want %v", err, sentinel)
	}
	if objectExists(ctx, t, pool, "probe_after_ledger") {
		t.Fatal("expected probe_after_ledger DDL to be rolled back")
	}
	if got := ledgerVersions(ctx, t, pool); len(got) != 0 {
		t.Fatalf("expected empty ledger after rollback, got %v", got)
	}
}

func TestUpRealSQLFailurePreservesPriorMigration(t *testing.T) {
	t.Parallel()
	pool := openIsolatedMigrationPool(t)
	ctx := context.Background()

	fsys := fstest.MapFS{
		"0001_ok.up.sql":    {Data: []byte("CREATE TABLE probe_ok (id integer PRIMARY KEY);")},
		"0001_ok.down.sql":  {Data: []byte("DROP TABLE IF EXISTS probe_ok;")},
		"0002_bad.up.sql":   {Data: []byte("CREATE TABLE probe_rolled_back (id integer PRIMARY KEY); SELECT 1 / 0;")},
		"0002_bad.down.sql": {Data: []byte("DROP TABLE IF EXISTS probe_rolled_back;")},
	}

	if err := up(ctx, pool, fsys, nil); err == nil {
		t.Fatal("expected up() error for failing SQL in 0002_bad.up.sql")
	}
	if !objectExists(ctx, t, pool, "probe_ok") {
		t.Fatal("expected prior committed migration table probe_ok to remain")
	}
	if objectExists(ctx, t, pool, "probe_rolled_back") {
		t.Fatal("expected probe_rolled_back from failing migration to be rolled back")
	}
	want := []string{"0001_ok.up.sql"}
	if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, want) {
		t.Fatalf("ledger after partial failure = %v, want %v", got, want)
	}
}

func TestDownRollsBackAfterExecBeforeLedgerDelete(t *testing.T) {
	t.Parallel()
	pool := openIsolatedMigrationPool(t)
	ctx := context.Background()

	if err := Up(ctx, pool); err != nil {
		t.Fatalf("Up() error = %v", err)
	}

	rollbackToOutbox(t, pool, ledgerVersions(ctx, t, pool))
	sentinel := errors.New("failpoint after down exec")
	err := down(ctx, pool, files, func(stage migrationStage, version string) error {
		if stage == migrationAfterExec && version == "0002_transactional_outbox.up.sql" {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("down() error = %v, want %v", err, sentinel)
	}
	for _, obj := range []string{"outbox_events", "idx_outbox_events_claimable", "idx_outbox_events_stale_lease"} {
		if !objectExists(ctx, t, pool, obj) {
			t.Fatalf("expected %s to remain after rolled-back Down()", obj)
		}
	}
	want := []string{"0001_platform_metadata.up.sql", "0002_transactional_outbox.up.sql"}
	if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, want) {
		t.Fatalf("ledger after rolled-back Down() = %v, want %v", got, want)
	}
}

func TestDownRollsBackAfterLedgerDeleteBeforeCommit(t *testing.T) {
	t.Parallel()
	pool := openIsolatedMigrationPool(t)
	ctx := context.Background()

	if err := Up(ctx, pool); err != nil {
		t.Fatalf("Up() error = %v", err)
	}

	rollbackToOutbox(t, pool, ledgerVersions(ctx, t, pool))
	sentinel := errors.New("failpoint after ledger delete")
	err := down(ctx, pool, files, func(stage migrationStage, version string) error {
		if stage == migrationAfterLedger && version == "0002_transactional_outbox.up.sql" {
			return sentinel
		}
		return nil
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("down() error = %v, want %v", err, sentinel)
	}
	for _, obj := range []string{"outbox_events", "idx_outbox_events_claimable", "idx_outbox_events_stale_lease"} {
		if !objectExists(ctx, t, pool, obj) {
			t.Fatalf("expected %s to remain after rolled-back Down()", obj)
		}
	}
	want := []string{"0001_platform_metadata.up.sql", "0002_transactional_outbox.up.sql"}
	if got := ledgerVersions(ctx, t, pool); !slices.Equal(got, want) {
		t.Fatalf("ledger after rolled-back Down() = %v, want %v", got, want)
	}
}
