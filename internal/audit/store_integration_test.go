package audit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func openIsolatedAuditPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("DATABASE_URL is not set in CI; audit PostgreSQL integration tests must not be skipped")
		}
		t.Skip("DATABASE_URL is not set; skipping audit PostgreSQL integration tests")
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
	prefix := "test_aud_"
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

func TestAppendRollbackCommitAndImmutabilityTrigger(t *testing.T) {
	pool := openIsolatedAuditPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	occurred := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	ev, err := NewEvent(
		"aud-tx-1",
		"org-alpha",
		"actor-1",
		"agreement.created",
		"agreement",
		"agr-1",
		occurred,
		map[string]any{"version": 1, "currency": "USD"},
	)
	if err != nil {
		t.Fatalf("NewEvent() error = %v", err)
	}

	// 1. Rolled-back transaction must not persist the audit event.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if _, err := store.Append(ctx, tx, ev); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("Rollback() error = %v", err)
	}
	if _, err := store.GetByID(ctx, "org-alpha", "aud-tx-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID() after rollback = %v, want ErrNotFound", err)
	}

	// 2. Committed transaction persists the audit event with recorded_at.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	persisted, err := store.Append(ctx, tx, ev)
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}
	if persisted.RecordedAt.IsZero() {
		t.Fatal("persisted RecordedAt is zero")
	}

	got, err := store.GetByID(ctx, "org-alpha", "aud-tx-1")
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if got.ID != ev.ID || got.ActorID != ev.ActorID || got.Action != ev.Action {
		t.Fatalf("GetByID() = %+v, want %+v", got, ev)
	}
	if got.Metadata["currency"] != "USD" {
		t.Fatalf("GetByID() metadata = %#v, want currency=USD", got.Metadata)
	}

	// 3. Cross-organization lookup must not return the event.
	if _, err := store.GetByID(ctx, "org-beta", "aud-tx-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetByID(other org) = %v, want ErrNotFound", err)
	}

	// 4. Duplicate ID is rejected with ErrDuplicateEvent.
	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	if _, err := store.Append(ctx, tx, ev); !errors.Is(err, ErrDuplicateEvent) {
		_ = tx.Rollback(ctx)
		t.Fatalf("Append(duplicate) error = %v, want ErrDuplicateEvent", err)
	}
	_ = tx.Rollback(ctx)

	// 5. Database-level immutability trigger blocks UPDATE and DELETE.
	if _, err := pool.Exec(ctx, `UPDATE audit_events SET action = 'tampered' WHERE id = $1`, ev.ID); err == nil {
		t.Fatal("UPDATE on audit_events succeeded, expected trigger error")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM audit_events WHERE id = $1`, ev.ID); err == nil {
		t.Fatal("DELETE on audit_events succeeded, expected trigger error")
	}
}

func TestListByOrganizationAndResourceAndIndexes(t *testing.T) {
	pool := openIsolatedAuditPool(t)
	store := NewStore(pool)
	ctx := context.Background()

	base := time.Date(2026, 5, 2, 12, 0, 0, 0, time.UTC)
	events := []Event{
		mustEvent(t, "aud-1", "org-1", "actor-a", "agreement.created", "agreement", "agr-1", base, map[string]any{"step": 1}),
		mustEvent(t, "aud-2", "org-1", "actor-b", "agreement.proposed", "agreement", "agr-1", base.Add(1*time.Minute), map[string]any{"step": 2}),
		mustEvent(t, "aud-3", "org-1", "actor-a", "evidence.uploaded", "evidence", "ev-1", base.Add(2*time.Minute), map[string]any{"step": 3}),
		mustEvent(t, "aud-4", "org-2", "actor-x", "agreement.created", "agreement", "agr-1", base.Add(3*time.Minute), map[string]any{"step": 4}),
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	for _, ev := range events {
		if _, err := store.Append(ctx, tx, ev); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("Append(%s) error = %v", ev.ID, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("Commit() error = %v", err)
	}

	org1Events, err := store.ListByOrganization(ctx, "org-1", ListFilter{})
	if err != nil {
		t.Fatalf("ListByOrganization() error = %v", err)
	}
	if len(org1Events) != 3 {
		t.Fatalf("ListByOrganization(org-1) len = %d, want 3", len(org1Events))
	}
	if org1Events[0].ID != "aud-3" || org1Events[1].ID != "aud-2" || org1Events[2].ID != "aud-1" {
		t.Fatalf("ListByOrganization order = [%s %s %s], want [aud-3 aud-2 aud-1]", org1Events[0].ID, org1Events[1].ID, org1Events[2].ID)
	}

	agrEvents, err := store.ListByResource(ctx, "org-1", "agreement", "agr-1", ListFilter{ActorID: "actor-a"})
	if err != nil {
		t.Fatalf("ListByResource() error = %v", err)
	}
	if len(agrEvents) != 1 || agrEvents[0].ID != "aud-1" {
		t.Fatalf("ListByResource(actor-a) = %+v, want [aud-1]", agrEvents)
	}

	since := base.Add(30 * time.Second)
	until := base.Add(90 * time.Second)
	windowEvents, err := store.ListByResource(ctx, "org-1", "agreement", "agr-1", ListFilter{Since: &since, Until: &until, Limit: 10})
	if err != nil {
		t.Fatalf("ListByResource(window) error = %v", err)
	}
	if len(windowEvents) != 1 || windowEvents[0].ID != "aud-2" {
		t.Fatalf("ListByResource(window) = %+v, want [aud-2]", windowEvents)
	}

	// Verify expected indexes exist for organization and resource lookups.
	var indexCount int
	err = pool.QueryRow(ctx, `
		SELECT count(*)
		FROM pg_indexes
		WHERE schemaname = current_schema()
		  AND tablename = 'audit_events'
		  AND indexname IN (
			'idx_audit_events_org_occurred',
			'idx_audit_events_org_resource_occurred',
			'idx_audit_events_org_actor_occurred'
		  )
	`).Scan(&indexCount)
	if err != nil {
		t.Fatalf("query pg_indexes error = %v", err)
	}
	if indexCount != 3 {
		t.Fatalf("audit_events index count = %d, want 3", indexCount)
	}
}

func mustEvent(t *testing.T, id, orgID, actorID, action, resType, resID string, occurred time.Time, meta map[string]any) Event {
	t.Helper()
	ev, err := NewEvent(id, orgID, actorID, action, resType, resID, occurred, meta)
	if err != nil {
		t.Fatalf("NewEvent(%s) error = %v", id, err)
	}
	return ev
}
