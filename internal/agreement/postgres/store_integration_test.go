package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/agreement"
	"github.com/Raizeo/AccordRail/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIsolatedAgreementPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("DATABASE_URL is not set in CI; agreement PostgreSQL integration tests must not be skipped")
		}
		t.Skip("DATABASE_URL is not set; skipping agreement PostgreSQL integration tests")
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
	prefix := "test_agr_"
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

func makeTestAgreement(t *testing.T, id, buyer, supplier, currency string, amount int64, effective time.Time) *agreement.Agreement {
	t.Helper()
	item, err := agreement.NewLineItem("line-1", "Components", 10, "unit", mustMoney(t, amount, currency), effective.Add(24*time.Hour))
	if err != nil {
		t.Fatalf("NewLineItem: %v", err)
	}
	terms, err := agreement.NewTerms(currency, []agreement.LineItem{item}, "Pass QC", 30)
	if err != nil {
		t.Fatalf("NewTerms: %v", err)
	}
	agg, err := agreement.NewAgreement(id, buyer, supplier, agreement.VersionInput{
		EffectiveAt: effective,
		ExpiresAt:   effective.Add(30 * 24 * time.Hour),
		Terms:       terms,
	})
	if err != nil {
		t.Fatalf("NewAgreement: %v", err)
	}
	return agg
}

func TestCreateLoadIsolationAndImmutabilityTrigger(t *testing.T) {
	pool := openIsolatedAgreementPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	eff := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		id     string
		cur    string
		amount int64
	}{
		{"agr-jpy", "JPY", 1500},
		{"agr-usd", "USD", 25000},
		{"agr-kwd", "KWD", 12345},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		created, err := store.Create(ctx, tx, makeTestAgreement(t, tc.id, "buyer-1", "supplier-1", tc.cur, tc.amount, eff))
		if err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("Create(%s): %v", tc.id, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("Commit(%s): %v", tc.id, err)
		}
		if created.Revision != 1 || created.CurrentVersionNumber != 1 {
			t.Fatalf("unexpected revision/version: %+v", created)
		}

		// Both buyer and supplier can read; unrelated third org gets ErrNotFound.
		for _, org := range []string{"buyer-1", "supplier-1"} {
			got, err := store.GetByID(ctx, org, tc.id)
			if err != nil {
				t.Fatalf("GetByID(%s, %s): %v", org, tc.id, err)
			}
			item := got.Agreement.Versions()[0].Terms().LineItems()[0]
			if item.LineID() != "line-1" || item.Unit() != "unit" ||
				item.UnitPrice().Amount() != tc.amount ||
				item.UnitPrice().Currency().Code() != tc.cur {
				t.Fatalf("round-trip mismatch for %s: %+v", tc.id, item)
			}
		}
		if _, err := store.GetByID(ctx, "intruder-org", tc.id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("cross-org GetByID error = %v, want ErrNotFound", err)
		}
	}

	// Trigger must block UPDATE and DELETE on agreement_versions.
	if _, err := pool.Exec(ctx, `UPDATE agreement_versions SET acceptance_criteria = 'tampered' WHERE agreement_id = 'agr-usd'`); err == nil {
		t.Fatal("expected immutability trigger to reject UPDATE on agreement_versions")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM agreement_versions WHERE agreement_id = 'agr-usd'`); err == nil {
		t.Fatal("expected immutability trigger to reject DELETE on agreement_versions")
	}
}

func TestConcurrentAppendVersionOptimisticLockAndRollback(t *testing.T) {
	pool := openIsolatedAgreementPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	eff := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	// 1. Rollback leaves zero orphan rows.
	rbTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.Create(ctx, rbTx, makeTestAgreement(t, "agr-rb", "buyer-1", "supplier-1", "USD", 500, eff)); err != nil {
		_ = rbTx.Rollback(ctx)
		t.Fatalf("Create rollback: %v", err)
	}
	if err := rbTx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if _, err := store.GetByID(ctx, "buyer-1", "agr-rb"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rolled-back agreement still visible: %v", err)
	}

	// 2. Seed agreement for concurrent AppendVersion race.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.Create(ctx, tx, makeTestAgreement(t, "agr-race", "buyer-1", "supplier-1", "USD", 500, eff)); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("Create race: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit race: %v", err)
	}

	item, _ := agreement.NewLineItem("line-1", "Components", 12, "unit", mustMoney(t, 600, "USD"), time.Time{})
	terms, _ := agreement.NewTerms("USD", []agreement.LineItem{item}, "Updated QC", 45)
	amendInput := agreement.VersionInput{EffectiveAt: eff.Add(time.Hour), Terms: terms}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tTx, err := pool.Begin(ctx)
			if err != nil {
				errs[idx] = err
				return
			}
			if _, err := store.AppendVersion(ctx, tTx, "agr-race", 1, amendInput); err != nil {
				_ = tTx.Rollback(ctx)
				errs[idx] = err
				return
			}
			errs[idx] = tTx.Commit(ctx)
		}(i)
	}
	wg.Wait()

	var okCount, conflictCount int
	for _, err := range errs {
		switch {
		case err == nil:
			okCount++
		case errors.Is(err, ErrConcurrencyConflict):
			conflictCount++
		default:
			t.Fatalf("unexpected AppendVersion error: %v", err)
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("race results: ok=%d conflicts=%d, want ok=1 conflict=1 (errs=%v)", okCount, conflictCount, errs)
	}

	final, err := store.GetByID(ctx, "buyer-1", "agr-race")
	if err != nil {
		t.Fatalf("GetByID final: %v", err)
	}
	if final.Revision != 2 || final.CurrentVersionNumber != 2 || len(final.Agreement.Versions()) != 2 {
		t.Fatalf("unexpected final state: rev=%d current=%d versions=%d", final.Revision, final.CurrentVersionNumber, len(final.Agreement.Versions()))
	}
}

func TestUpdateStatusAndMigrationDownRoundTrip(t *testing.T) {
	pool := openIsolatedAgreementPool(t)
	store := NewStore(pool)
	ctx := context.Background()
	eff := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, err := store.Create(ctx, tx, makeTestAgreement(t, "agr-status", "buyer-1", "supplier-1", "USD", 100, eff)); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("Create: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin 2: %v", err)
	}
	updated, err := store.UpdateStatus(ctx, tx2, "agr-status", 1, agreement.StatusProposed)
	if err != nil {
		_ = tx2.Rollback(ctx)
		t.Fatalf("UpdateStatus: %v", err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatalf("Commit 2: %v", err)
	}
	if updated.Agreement.Status() != agreement.StatusProposed || updated.Revision != 2 {
		t.Fatalf("unexpected status/revision: %s rev=%d", updated.Agreement.Status(), updated.Revision)
	}

	// Verify Down migration rolls back cleanly.
	if err := migrations.Down(ctx, pool); err != nil {
		t.Fatalf("migrations.Down: %v", err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatalf("migrations.Up after Down: %v", err)
	}
}
