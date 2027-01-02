// Package postgres persists immutable, idempotent reconciliation run
// submissions in PostgreSQL while reusing internal/reconciliation unchanged.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/reconciliation"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StoredRun is a persisted, immutable reconciliation run together with its
// idempotency metadata and exact reconciliation.ReconciliationRun result.
type StoredRun struct {
	ID                 string
	OrganizationID     *string
	Operation          string
	IdempotencyKey     string
	RequestFingerprint string
	InitiatedBy        string
	Run                reconciliation.ReconciliationRun
	CreatedAt          time.Time
}

// Store persists and loads reconciliation runs backed by PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by the provided PostgreSQL connection pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Submit normalizes sub, evaluates it with reconciliation.Reconcile, and
// atomically creates or returns the persisted run keyed by
// (organization_id, operation, idempotency_key).
//
// It returns (run, true, nil) on first insertion, (existing, false, nil) on an
// equivalent retry, and ErrIdempotencyConflict when the same scope and key are
// reused with a different normalized input fingerprint or rule-set version.
// Submit never approves settlements or overwrites existing runs.
func (s *Store) Submit(ctx context.Context, sub Submission) (StoredRun, bool, error) {
	return s.submit(ctx, sub, nil)
}

func (s *Store) submit(ctx context.Context, sub Submission, afterRunInsert func() error) (StoredRun, bool, error) {
	norm, err := NormalizeSubmission(sub)
	if err != nil {
		return StoredRun{}, false, err
	}

	// Evaluate pure rules before opening a database transaction so invalid
	// submissions never touch PostgreSQL or hold locks.
	run, err := reconciliation.Reconcile(norm.Input)
	if err != nil {
		return StoredRun{}, false, err
	}
	norm.Input = run.Input

	fingerprint, err := FingerprintSubmission(norm)
	if err != nil {
		return StoredRun{}, false, err
	}
	inputSnapshot, err := json.Marshal(run.Input)
	if err != nil {
		return StoredRun{}, false, fmt.Errorf("marshal reconciliation input snapshot: %w", err)
	}

	var invoiceID *string
	if run.Input.InvoiceID != "" {
		v := run.Input.InvoiceID
		invoiceID = &v
	}

	const insertRunSQL = `
		INSERT INTO reconciliation_runs (
			organization_id,
			operation,
			idempotency_key,
			request_fingerprint,
			initiated_by,
			transaction_id,
			agreement_version_id,
			invoice_id,
			rule_set_version,
			evaluated_at,
			unit,
			status,
			input_snapshot
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb)
		ON CONFLICT ON CONSTRAINT uq_reconciliation_runs_idempotency DO NOTHING
		RETURNING id, created_at
	`

	const insertDiscrepancySQL = `
		INSERT INTO reconciliation_discrepancies (
			run_id,
			ordinal,
			category,
			expected,
			actual,
			difference,
			unit_or_currency,
			explanation
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
	`

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return StoredRun{}, false, fmt.Errorf("begin reconciliation submit transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// Retry once if a conflicting row is concurrently deleted between INSERT and
	// SELECT under READ COMMITTED.
	for attempt := 0; attempt < 2; attempt++ {
		var id string
		var createdAt time.Time
		err = tx.QueryRow(
			ctx,
			insertRunSQL,
			norm.OrganizationID,
			norm.Operation,
			norm.IdempotencyKey,
			fingerprint,
			norm.InitiatedBy,
			run.Input.TransactionID,
			run.Input.AgreementVersionID,
			invoiceID,
			run.Input.RuleSetVersion,
			run.Input.EvaluatedAt,
			run.Input.Unit,
			string(run.Status),
			string(inputSnapshot),
		).Scan(&id, &createdAt)
		if err == nil {
			if afterRunInsert != nil {
				if err := afterRunInsert(); err != nil {
					return StoredRun{}, false, err
				}
			}
			for ordinal, d := range run.Discrepancies {
				var diff *string
				if d.Difference != "" {
					v := d.Difference
					diff = &v
				}
				if _, err := tx.Exec(
					ctx,
					insertDiscrepancySQL,
					id,
					ordinal,
					string(d.Category),
					d.Expected,
					d.Actual,
					diff,
					d.UnitOrCurrency,
					d.Explanation,
				); err != nil {
					return StoredRun{}, false, fmt.Errorf("insert reconciliation discrepancy %d: %w", ordinal, err)
				}
			}
			if err := tx.Commit(ctx); err != nil {
				return StoredRun{}, false, fmt.Errorf("commit reconciliation run: %w", err)
			}
			return StoredRun{
				ID:                 id,
				OrganizationID:     norm.OrganizationID,
				Operation:          norm.Operation,
				IdempotencyKey:     norm.IdempotencyKey,
				RequestFingerprint: fingerprint,
				InitiatedBy:        norm.InitiatedBy,
				Run:                run,
				CreatedAt:          createdAt.UTC(),
			}, true, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return StoredRun{}, false, fmt.Errorf("insert reconciliation run: %w", err)
		}

		existing, err := loadRunByIdempotency(ctx, tx, norm.OrganizationID, norm.Operation, norm.IdempotencyKey)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return StoredRun{}, false, err
		}
		if existing.RequestFingerprint != fingerprint {
			return StoredRun{}, false, ErrIdempotencyConflict
		}
		discrepancies, err := loadDiscrepancies(ctx, tx, existing.ID)
		if err != nil {
			return StoredRun{}, false, err
		}
		existing.Run.Discrepancies = discrepancies
		if err := tx.Commit(ctx); err != nil {
			return StoredRun{}, false, fmt.Errorf("commit reconciliation replay read: %w", err)
		}
		return existing, false, nil
	}

	return StoredRun{}, false, errors.New("reconciliation submit conflicted with concurrent deletion")
}

// GetByID loads a persisted reconciliation run strictly scoped to organizationID.
// It returns ErrNotFound when the run does not exist or belongs to another
// organization.
func (s *Store) GetByID(ctx context.Context, organizationID *string, id string) (StoredRun, error) {
	var normOrg *string
	if organizationID != nil {
		org := strings.TrimSpace(*organizationID)
		if !isUUID(org) {
			return StoredRun{}, fmt.Errorf("%w: organization_id must be a valid UUID", ErrInvalidSubmission)
		}
		org = strings.ToLower(org)
		normOrg = &org
	}
	id = strings.TrimSpace(id)
	if !isUUID(id) {
		return StoredRun{}, ErrNotFound
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return StoredRun{}, fmt.Errorf("begin get reconciliation run: %w", err)
	}
	defer tx.Rollback(ctx)

	const selectByIDSQL = `
		SELECT
			id, organization_id, operation, idempotency_key, request_fingerprint,
			initiated_by, status, input_snapshot, created_at
		FROM reconciliation_runs
		WHERE organization_id IS NOT DISTINCT FROM $1
		  AND id = $2
	`
	existing, err := scanStoredRun(tx.QueryRow(ctx, selectByIDSQL, normOrg, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredRun{}, ErrNotFound
	}
	if err != nil {
		return StoredRun{}, fmt.Errorf("load reconciliation run %s: %w", id, err)
	}
	discrepancies, err := loadDiscrepancies(ctx, tx, existing.ID)
	if err != nil {
		return StoredRun{}, err
	}
	existing.Run.Discrepancies = discrepancies
	if err := tx.Commit(ctx); err != nil {
		return StoredRun{}, fmt.Errorf("commit get reconciliation run: %w", err)
	}
	return existing, nil
}

func loadRunByIdempotency(ctx context.Context, tx pgx.Tx, orgID *string, operation, idempotencyKey string) (StoredRun, error) {
	const sql = `
		SELECT
			id, organization_id, operation, idempotency_key, request_fingerprint,
			initiated_by, status, input_snapshot, created_at
		FROM reconciliation_runs
		WHERE organization_id IS NOT DISTINCT FROM $1
		  AND operation = $2
		  AND idempotency_key = $3
	`
	existing, err := scanStoredRun(tx.QueryRow(ctx, sql, orgID, operation, idempotencyKey))
	if err != nil {
		return StoredRun{}, err
	}
	return existing, nil
}

func scanStoredRun(row pgx.Row) (StoredRun, error) {
	var rec StoredRun
	var status string
	var snapshot json.RawMessage
	if err := row.Scan(
		&rec.ID,
		&rec.OrganizationID,
		&rec.Operation,
		&rec.IdempotencyKey,
		&rec.RequestFingerprint,
		&rec.InitiatedBy,
		&status,
		&snapshot,
		&rec.CreatedAt,
	); err != nil {
		return StoredRun{}, err
	}
	var input reconciliation.ReconciliationInput
	if err := json.Unmarshal(snapshot, &input); err != nil {
		return StoredRun{}, fmt.Errorf("decode reconciliation input snapshot: %w", err)
	}
	input.EvaluatedAt = input.EvaluatedAt.UTC().Round(0)
	rec.Run = reconciliation.ReconciliationRun{
		Input:         input,
		Status:        reconciliation.Status(status),
		Discrepancies: []reconciliation.Discrepancy{},
	}
	rec.CreatedAt = rec.CreatedAt.UTC()
	return rec, nil
}

func loadDiscrepancies(ctx context.Context, tx pgx.Tx, runID string) ([]reconciliation.Discrepancy, error) {
	const sql = `
		SELECT category, expected, actual, difference, unit_or_currency, explanation
		FROM reconciliation_discrepancies
		WHERE run_id = $1
		ORDER BY ordinal ASC
	`
	rows, err := tx.Query(ctx, sql, runID)
	if err != nil {
		return nil, fmt.Errorf("query reconciliation discrepancies: %w", err)
	}
	defer rows.Close()

	out := []reconciliation.Discrepancy{}
	for rows.Next() {
		var d reconciliation.Discrepancy
		var category string
		var diff *string
		if err := rows.Scan(
			&category,
			&d.Expected,
			&d.Actual,
			&diff,
			&d.UnitOrCurrency,
			&d.Explanation,
		); err != nil {
			return nil, fmt.Errorf("scan reconciliation discrepancy: %w", err)
		}
		d.Category = reconciliation.Category(category)
		if diff != nil {
			d.Difference = *diff
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reconciliation discrepancies: %w", err)
	}
	return out, nil
}
