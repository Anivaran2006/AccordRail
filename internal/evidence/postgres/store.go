// Package postgres persists evidence quarantine metadata, asynchronous
// malware scan jobs, and append-only scan results in PostgreSQL.
// Binary bytes remain in S3-compatible object storage (ADR-0007).
package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/evidence"
	"github.com/Raizeo/AccordRail/internal/platform/logging"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultMaxScanAttempts = 3
	maxLastErrorLen        = 512
)

var sha256HexPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

var (
	// ErrNotFound indicates the evidence artifact does not exist or is not
	// accessible to the requesting organization (no existence leak).
	ErrNotFound = errors.New("evidence store: not found")

	// ErrInvalidArgument indicates a missing transaction or invalid input.
	ErrInvalidArgument = errors.New("evidence store: invalid argument")
)

// RegisterInput describes a validated evidence object to be registered in
// quarantine along with its initial asynchronous scan job.
type RegisterInput struct {
	ID             string
	OrganizationID string
	TransactionID  string
	Object         evidence.ObjectRef
	Filename       string
	CreatedBy      string
	MaxAttempts    int
}

// Artifact represents a persisted evidence metadata record and its current
// quarantine/scanning lifecycle state.
type Artifact struct {
	ID              string
	OrganizationID  string
	TransactionID   string
	Object          evidence.ObjectRef
	Filename        string
	LifecycleState  evidence.LifecycleState
	LastScanOutcome *evidence.ScanOutcome
	Revision        int
	CreatedBy       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	AvailableAt     *time.Time
	RejectedAt      *time.Time
	InitialJobID    string
}

// Store implements organization-scoped PostgreSQL persistence for evidence
// quarantine metadata and asynchronous scan job orchestration.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

var _ evidence.ScanJobStore = (*Store)(nil)

func validateRegisterInput(in RegisterInput) (RegisterInput, error) {
	in.ID = strings.TrimSpace(in.ID)
	in.OrganizationID = strings.TrimSpace(in.OrganizationID)
	in.TransactionID = strings.TrimSpace(in.TransactionID)
	in.Object.Bucket = strings.TrimSpace(in.Object.Bucket)
	in.Object.Key = strings.TrimSpace(in.Object.Key)
	in.Object.VersionID = strings.TrimSpace(in.Object.VersionID)
	in.Object.ContentType = strings.ToLower(strings.TrimSpace(in.Object.ContentType))
	in.Object.SHA256 = strings.ToLower(strings.TrimSpace(in.Object.SHA256))
	in.Filename = strings.TrimSpace(in.Filename)
	in.CreatedBy = strings.TrimSpace(in.CreatedBy)

	switch {
	case in.ID == "":
		return RegisterInput{}, fmt.Errorf("%w: id is required", ErrInvalidArgument)
	case in.OrganizationID == "":
		return RegisterInput{}, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	case in.Object.Bucket == "" || in.Object.Key == "":
		return RegisterInput{}, fmt.Errorf("%w: object bucket and key are required", ErrInvalidArgument)
	case in.Object.ContentType == "":
		return RegisterInput{}, fmt.Errorf("%w: object content_type is required", ErrInvalidArgument)
	case in.Object.SizeBytes <= 0:
		return RegisterInput{}, fmt.Errorf("%w: object size_bytes must be > 0", ErrInvalidArgument)
	case !sha256HexPattern.MatchString(in.Object.SHA256):
		return RegisterInput{}, fmt.Errorf("%w: object sha256 must be 64 lowercase hex characters", ErrInvalidArgument)
	case in.Filename == "":
		return RegisterInput{}, fmt.Errorf("%w: filename is required", ErrInvalidArgument)
	case in.CreatedBy == "":
		return RegisterInput{}, fmt.Errorf("%w: created_by is required", ErrInvalidArgument)
	case in.MaxAttempts < 0:
		return RegisterInput{}, fmt.Errorf("%w: max_attempts cannot be negative", ErrInvalidArgument)
	}
	if in.MaxAttempts == 0 {
		in.MaxAttempts = defaultMaxScanAttempts
	}
	return in, nil
}

// RegisterQuarantined inserts a new evidence artifact unconditionally in the
// quarantined state and enqueues its initial pending scan job atomically
// inside tx.
func (s *Store) RegisterQuarantined(ctx context.Context, tx pgx.Tx, in RegisterInput) (Artifact, error) {
	if tx == nil {
		return Artifact{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	valid, err := validateRegisterInput(in)
	if err != nil {
		return Artifact{}, err
	}

	var txID *string
	if valid.TransactionID != "" {
		txID = &valid.TransactionID
	}
	var versionID *string
	if valid.Object.VersionID != "" {
		versionID = &valid.Object.VersionID
	}

	const insertArtifactSQL = `
		INSERT INTO evidence_artifacts (
			id, organization_id, transaction_id, bucket, object_key, object_version_id,
			filename, content_type, size_bytes, sha256, lifecycle_state, created_by
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'quarantined', $11)
		RETURNING revision, created_at, updated_at
	`
	var revision int
	var createdAt, updatedAt time.Time
	if err := tx.QueryRow(
		ctx,
		insertArtifactSQL,
		valid.ID,
		valid.OrganizationID,
		txID,
		valid.Object.Bucket,
		valid.Object.Key,
		versionID,
		valid.Filename,
		valid.Object.ContentType,
		valid.Object.SizeBytes,
		valid.Object.SHA256,
		valid.CreatedBy,
	).Scan(&revision, &createdAt, &updatedAt); err != nil {
		return Artifact{}, fmt.Errorf("insert evidence artifact %q: %w", valid.ID, err)
	}

	const insertJobSQL = `
		INSERT INTO evidence_scan_jobs (evidence_id, organization_id, max_attempts)
		VALUES ($1, $2, $3)
		RETURNING id
	`
	var jobID string
	if err := tx.QueryRow(ctx, insertJobSQL, valid.ID, valid.OrganizationID, valid.MaxAttempts).Scan(&jobID); err != nil {
		return Artifact{}, fmt.Errorf("insert initial scan job for %q: %w", valid.ID, err)
	}

	return Artifact{
		ID:             valid.ID,
		OrganizationID: valid.OrganizationID,
		TransactionID:  valid.TransactionID,
		Object:         valid.Object,
		Filename:       valid.Filename,
		LifecycleState: evidence.StateQuarantined,
		Revision:       revision,
		CreatedBy:      valid.CreatedBy,
		CreatedAt:      createdAt.UTC(),
		UpdatedAt:      updatedAt.UTC(),
		InitialJobID:   jobID,
	}, nil
}

// GetByID loads an evidence artifact strictly scoped to orgID. Missing rows
// and rows belonging to other organizations both return ErrNotFound.
func (s *Store) GetByID(ctx context.Context, orgID, id string) (Artifact, error) {
	orgID = strings.TrimSpace(orgID)
	id = strings.TrimSpace(id)
	if orgID == "" {
		return Artifact{}, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	if id == "" {
		return Artifact{}, ErrNotFound
	}

	const selectSQL = `
		SELECT
			id, organization_id, transaction_id, bucket, object_key, object_version_id,
			filename, content_type, size_bytes, sha256, lifecycle_state, last_scan_outcome,
			revision, created_by, created_at, updated_at, available_at, rejected_at
		FROM evidence_artifacts
		WHERE id = $1
		  AND organization_id = $2
	`
	var a Artifact
	var txID, versionID, lastOutcome *string
	var state string
	var createdAt, updatedAt time.Time
	var availableAt, rejectedAt *time.Time

	err := s.pool.QueryRow(ctx, selectSQL, id, orgID).Scan(
		&a.ID,
		&a.OrganizationID,
		&txID,
		&a.Object.Bucket,
		&a.Object.Key,
		&versionID,
		&a.Filename,
		&a.Object.ContentType,
		&a.Object.SizeBytes,
		&a.Object.SHA256,
		&state,
		&lastOutcome,
		&a.Revision,
		&a.CreatedBy,
		&createdAt,
		&updatedAt,
		&availableAt,
		&rejectedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Artifact{}, ErrNotFound
	}
	if err != nil {
		return Artifact{}, fmt.Errorf("load evidence artifact %q: %w", id, err)
	}

	if txID != nil {
		a.TransactionID = *txID
	}
	if versionID != nil {
		a.Object.VersionID = *versionID
	}
	a.LifecycleState = evidence.LifecycleState(state)
	if lastOutcome != nil {
		o := evidence.ScanOutcome(*lastOutcome)
		a.LastScanOutcome = &o
	}
	a.CreatedAt = createdAt.UTC()
	a.UpdatedAt = updatedAt.UTC()
	if availableAt != nil {
		t := availableAt.UTC()
		a.AvailableAt = &t
	}
	if rejectedAt != nil {
		t := rejectedAt.UTC()
		a.RejectedAt = &t
	}
	return a, nil
}

// AuthorizeDownload verifies organization access and enforces the fail-closed
// download guard. Callers MUST invoke this before issuing any short-lived
// object storage access (ADR-0007).
func (s *Store) AuthorizeDownload(ctx context.Context, orgID, id string) (Artifact, error) {
	artifact, err := s.GetByID(ctx, orgID, id)
	if err != nil {
		return Artifact{}, err
	}
	var outcome evidence.ScanOutcome
	if artifact.LastScanOutcome != nil {
		outcome = *artifact.LastScanOutcome
	}
	if err := evidence.CheckDownloadAllowed(artifact.LifecycleState, outcome); err != nil {
		return Artifact{}, err
	}
	return artifact, nil
}

// ClaimScanBatch executes a bounded dead-letter sweep of expired leases,
// reclaims stale processing leases with remaining attempts, and claims due
// pending/failed scan jobs using FOR UPDATE SKIP LOCKED on PostgreSQL now().
// The transaction commits before return so scanners never hold DB locks.
func (s *Store) ClaimScanBatch(ctx context.Context, workerID string, leaseDuration time.Duration, batchSize int) ([]evidence.ScanJob, error) {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return nil, fmt.Errorf("%w: worker_id is required", ErrInvalidArgument)
	}
	if leaseDuration <= 0 {
		return nil, fmt.Errorf("%w: lease_duration must be positive", ErrInvalidArgument)
	}
	if batchSize <= 0 {
		return nil, nil
	}

	leaseSeconds := leaseDuration.Seconds()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin evidence scan claim transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// 1. Bounded sweep of expired leases that exhausted max_attempts.
	const sweepSQL = `
		WITH expired AS (
			SELECT id
			FROM evidence_scan_jobs
			WHERE status = 'processing'
			  AND locked_at <= now() - make_interval(secs => $1::double precision)
			  AND attempts >= max_attempts
			ORDER BY locked_at ASC, created_at ASC, id ASC
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE evidence_scan_jobs AS j
		SET
			status = 'dead_letter',
			locked_at = NULL,
			locked_by = NULL,
			last_error = COALESCE(NULLIF(j.last_error, ''), 'scan lease expired after reaching max attempts')
		FROM expired
		WHERE j.id = expired.id
	`
	if _, err := tx.Exec(ctx, sweepSQL, leaseSeconds, batchSize); err != nil {
		return nil, fmt.Errorf("sweep exhausted scan jobs: %w", err)
	}

	// 2. Reclaim stale processing leases with remaining attempts.
	const reclaimSQL = `
		WITH candidates AS (
			SELECT j.id
			FROM evidence_scan_jobs AS j
			WHERE j.status = 'processing'
			  AND j.locked_at <= now() - make_interval(secs => $1::double precision)
			  AND j.attempts < j.max_attempts
			ORDER BY j.locked_at ASC, j.created_at ASC, j.id ASC
			LIMIT $2
			FOR UPDATE OF j SKIP LOCKED
		),
		updated AS (
			UPDATE evidence_scan_jobs AS j
			SET
				status = 'processing',
				attempts = j.attempts + 1,
				locked_at = now(),
				locked_by = $3
			FROM candidates
			WHERE j.id = candidates.id
			RETURNING j.*
		)
		SELECT
			u.id, u.evidence_id, u.organization_id,
			a.bucket, a.object_key, a.object_version_id, a.content_type, a.size_bytes, a.sha256,
			u.status, u.attempts, u.max_attempts, u.next_attempt_at,
			u.locked_at, u.locked_by, u.last_outcome, u.last_error, u.created_at, u.completed_at
		FROM updated AS u
		JOIN evidence_artifacts AS a ON a.id = u.evidence_id
	`
	claimed, err := scanJobs(tx.Query(ctx, reclaimSQL, leaseSeconds, batchSize, workerID))
	if err != nil {
		return nil, fmt.Errorf("reclaim stale scan jobs: %w", err)
	}

	// 3. Fill remaining capacity with due pending/failed jobs.
	remaining := batchSize - len(claimed)
	if remaining > 0 {
		const claimDueSQL = `
			WITH candidates AS (
				SELECT j.id
				FROM evidence_scan_jobs AS j
				WHERE j.status IN ('pending', 'failed')
				  AND j.next_attempt_at <= now()
				  AND j.attempts < j.max_attempts
				ORDER BY j.next_attempt_at ASC, j.created_at ASC, j.id ASC
				LIMIT $1
				FOR UPDATE OF j SKIP LOCKED
			),
			updated AS (
				UPDATE evidence_scan_jobs AS j
				SET
					status = 'processing',
					attempts = j.attempts + 1,
					locked_at = now(),
					locked_by = $2
				FROM candidates
				WHERE j.id = candidates.id
				RETURNING j.*
			)
			SELECT
				u.id, u.evidence_id, u.organization_id,
				a.bucket, a.object_key, a.object_version_id, a.content_type, a.size_bytes, a.sha256,
				u.status, u.attempts, u.max_attempts, u.next_attempt_at,
				u.locked_at, u.locked_by, u.last_outcome, u.last_error, u.created_at, u.completed_at
			FROM updated AS u
			JOIN evidence_artifacts AS a ON a.id = u.evidence_id
		`
		due, err := scanJobs(tx.Query(ctx, claimDueSQL, remaining, workerID))
		if err != nil {
			return nil, fmt.Errorf("claim due scan jobs: %w", err)
		}
		claimed = append(claimed, due...)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit evidence scan claim transaction: %w", err)
	}
	return claimed, nil
}

// RecordScanOutcome persists a scan result, transitions the artifact lifecycle
// state under strict fail-closed rules, and updates the leased scan job
// atomically and idempotently in its own transaction.
func (s *Store) RecordScanOutcome(ctx context.Context, req evidence.RecordScanRequest) (evidence.RecordScanResult, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("begin record scan outcome: %w", err)
	}
	defer tx.Rollback(ctx)

	res, err := s.RecordScanOutcomeTx(ctx, tx, req)
	if err != nil {
		return evidence.RecordScanResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("commit record scan outcome: %w", err)
	}
	return res, nil
}

// RecordScanOutcomeTx persists a scan result inside caller-owned tx so outbox
// events can commit atomically with the lifecycle state transition.
//
// Repeated callbacks with the same (evidence_id, idempotency_key) and matching
// metadata are idempotent no-ops (Applied: false). Conflicting payloads with
// the same key return evidence.ErrScanCallbackConflict.
func (s *Store) RecordScanOutcomeTx(ctx context.Context, tx pgx.Tx, req evidence.RecordScanRequest) (evidence.RecordScanResult, error) {
	if tx == nil {
		return evidence.RecordScanResult{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	evidenceID := strings.TrimSpace(req.Job.EvidenceID)
	if evidenceID == "" {
		return evidence.RecordScanResult{}, fmt.Errorf("%w: evidence_id is required", ErrInvalidArgument)
	}
	meta, err := req.Metadata.NormalizeAndValidate()
	if err != nil {
		return evidence.RecordScanResult{}, err
	}
	if !req.NextJobStatus.Valid() {
		return evidence.RecordScanResult{}, fmt.Errorf("%w: invalid next job status %q", ErrInvalidArgument, req.NextJobStatus)
	}

	var jobID *string
	if id := strings.TrimSpace(req.Job.ID); id != "" {
		jobID = &id
	}

	const insertResultSQL = `
		INSERT INTO evidence_scan_results (
			evidence_id, scan_job_id, idempotency_key,
			scanner_name, scanner_version, outcome, attempt,
			scanned_at, diagnostic_code, diagnostic_message
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (evidence_id, idempotency_key) DO NOTHING
		RETURNING id
	`
	var resultID string
	err = tx.QueryRow(
		ctx,
		insertResultSQL,
		evidenceID,
		jobID,
		meta.IdempotencyKey,
		meta.ScannerName,
		meta.ScannerVersion,
		string(meta.Outcome),
		meta.Attempt,
		meta.ScannedAt.UTC(),
		meta.DiagnosticCode,
		meta.DiagnosticMessage,
	).Scan(&resultID)

	if errors.Is(err, pgx.ErrNoRows) {
		return handleDuplicateCallback(ctx, tx, evidenceID, jobID, meta)
	}
	if err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("insert scan result for %q: %w", evidenceID, err)
	}

	// Lock artifact row and validate state transition fail-closed.
	const lockArtifactSQL = `
		SELECT lifecycle_state
		FROM evidence_artifacts
		WHERE id = $1
		FOR UPDATE
	`
	var curStateStr string
	err = tx.QueryRow(ctx, lockArtifactSQL, evidenceID).Scan(&curStateStr)
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence.RecordScanResult{}, ErrNotFound
	}
	if err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("lock evidence artifact %q: %w", evidenceID, err)
	}

	curState := evidence.LifecycleState(curStateStr)
	nextState, err := evidence.NextState(curState, meta.Outcome, req.Exhausted, req.Policy)
	if err != nil {
		return evidence.RecordScanResult{}, err
	}

	const updateArtifactSQL = `
		UPDATE evidence_artifacts
		SET
			lifecycle_state = $2,
			last_scan_outcome = $3,
			revision = revision + 1,
			updated_at = now(),
			available_at = CASE WHEN $2 = 'available' THEN COALESCE(available_at, now()) ELSE NULL END,
			rejected_at = CASE WHEN $2 = 'rejected' THEN COALESCE(rejected_at, now()) ELSE NULL END
		WHERE id = $1
	`
	if _, err := tx.Exec(ctx, updateArtifactSQL, evidenceID, string(nextState), string(meta.Outcome)); err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("update evidence artifact %q state: %w", evidenceID, err)
	}

	// Update leased scan job when invoked by a worker owning a lease.
	finalJobStatus := req.NextJobStatus
	if jobID != nil && req.Job.LockedBy != nil && strings.TrimSpace(*req.Job.LockedBy) != "" {
		nextAttemptAt := req.NextAttemptAt.UTC()
		if nextAttemptAt.IsZero() {
			nextAttemptAt = time.Now().UTC()
		}
		lastErr := ""
		if meta.Outcome != evidence.OutcomeClean {
			lastErr = logging.Sanitize(meta.DiagnosticMessage, maxLastErrorLen)
		}
		const updateJobSQL = `
			UPDATE evidence_scan_jobs
			SET
				status = $4,
				next_attempt_at = $5,
				locked_at = NULL,
				locked_by = NULL,
				last_outcome = $6,
				last_error = NULLIF($7, ''),
				completed_at = CASE WHEN $4 = 'completed' THEN now() ELSE NULL END
			WHERE id = $1
			  AND status = 'processing'
			  AND locked_by = $2
			  AND attempts = $3
		`
		tag, err := tx.Exec(
			ctx,
			updateJobSQL,
			*jobID,
			*req.Job.LockedBy,
			req.Job.Attempts,
			string(req.NextJobStatus),
			nextAttemptAt,
			string(meta.Outcome),
			lastErr,
		)
		if err != nil {
			return evidence.RecordScanResult{}, fmt.Errorf("update scan job %s: %w", *jobID, err)
		}
		if tag.RowsAffected() == 0 {
			return evidence.RecordScanResult{}, evidence.ErrLeaseLost
		}
	}

	return evidence.RecordScanResult{
		State:     nextState,
		JobStatus: finalJobStatus,
		Applied:   true,
	}, nil
}

func handleDuplicateCallback(
	ctx context.Context,
	tx pgx.Tx,
	evidenceID string,
	jobID *string,
	incoming evidence.ScanMetadata,
) (evidence.RecordScanResult, error) {
	const selectExistingSQL = `
		SELECT scanner_name, scanner_version, outcome, attempt,
		       scanned_at, diagnostic_code, diagnostic_message
		FROM evidence_scan_results
		WHERE evidence_id = $1
		  AND idempotency_key = $2
	`
	var existing evidence.ScanMetadata
	var outcomeStr string
	existing.IdempotencyKey = incoming.IdempotencyKey

	err := tx.QueryRow(ctx, selectExistingSQL, evidenceID, incoming.IdempotencyKey).Scan(
		&existing.ScannerName,
		&existing.ScannerVersion,
		&outcomeStr,
		&existing.Attempt,
		&existing.ScannedAt,
		&existing.DiagnosticCode,
		&existing.DiagnosticMessage,
	)
	if err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("load existing scan result for %q: %w", evidenceID, err)
	}
	existing.Outcome = evidence.ScanOutcome(outcomeStr)
	existing.ScannedAt = existing.ScannedAt.UTC()

	if !existing.EqualResult(incoming) {
		return evidence.RecordScanResult{}, evidence.ErrScanCallbackConflict
	}

	var curState string
	if err := tx.QueryRow(ctx, `SELECT lifecycle_state FROM evidence_artifacts WHERE id = $1`, evidenceID).Scan(&curState); err != nil {
		return evidence.RecordScanResult{}, fmt.Errorf("load artifact %q state: %w", evidenceID, err)
	}

	var curJobStatus evidence.ScanJobStatus
	if jobID != nil {
		var statusStr string
		err := tx.QueryRow(ctx, `SELECT status FROM evidence_scan_jobs WHERE id = $1`, *jobID).Scan(&statusStr)
		if err == nil {
			curJobStatus = evidence.ScanJobStatus(statusStr)
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return evidence.RecordScanResult{}, fmt.Errorf("load scan job %s status: %w", *jobID, err)
		}
	}

	return evidence.RecordScanResult{
		State:     evidence.LifecycleState(curState),
		JobStatus: curJobStatus,
		Applied:   false,
	}, nil
}

// ListScanHistory returns the append-only scan evaluation history for an
// organization-scoped evidence artifact, ordered chronologically.
func (s *Store) ListScanHistory(ctx context.Context, orgID, evidenceID string) ([]evidence.ScanMetadata, error) {
	orgID = strings.TrimSpace(orgID)
	evidenceID = strings.TrimSpace(evidenceID)
	if orgID == "" {
		return nil, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	if evidenceID == "" {
		return nil, ErrNotFound
	}

	// Verify ownership first so unrelated orgs cannot probe history.
	if _, err := s.GetByID(ctx, orgID, evidenceID); err != nil {
		return nil, err
	}

	const sql = `
		SELECT
			COALESCE(scan_job_id::text, ''),
			idempotency_key,
			scanner_name,
			scanner_version,
			scanned_at,
			outcome,
			attempt,
			diagnostic_code,
			diagnostic_message
		FROM evidence_scan_results
		WHERE evidence_id = $1
		ORDER BY created_at ASC, id ASC
	`
	rows, err := s.pool.Query(ctx, sql, evidenceID)
	if err != nil {
		return nil, fmt.Errorf("query scan history for %q: %w", evidenceID, err)
	}
	defer rows.Close()

	var history []evidence.ScanMetadata
	for rows.Next() {
		var m evidence.ScanMetadata
		var outcomeStr string
		if err := rows.Scan(
			&m.ScanID,
			&m.IdempotencyKey,
			&m.ScannerName,
			&m.ScannerVersion,
			&m.ScannedAt,
			&outcomeStr,
			&m.Attempt,
			&m.DiagnosticCode,
			&m.DiagnosticMessage,
		); err != nil {
			return nil, fmt.Errorf("scan history row for %q: %w", evidenceID, err)
		}
		m.Outcome = evidence.ScanOutcome(outcomeStr)
		m.ScannedAt = m.ScannedAt.UTC()
		history = append(history, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scan history for %q: %w", evidenceID, err)
	}
	return history, nil
}

func scanJobs(rows pgx.Rows, err error) ([]evidence.ScanJob, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []evidence.ScanJob
	for rows.Next() {
		var j evidence.ScanJob
		var versionID, statusStr, lastOutcome *string
		var nextAttempt, createdAt time.Time
		var lockedAt, completedAt *time.Time
		if err := rows.Scan(
			&j.ID,
			&j.EvidenceID,
			&j.OrganizationID,
			&j.Object.Bucket,
			&j.Object.Key,
			&versionID,
			&j.Object.ContentType,
			&j.Object.SizeBytes,
			&j.Object.SHA256,
			&statusStr,
			&j.Attempts,
			&j.MaxAttempts,
			&nextAttempt,
			&lockedAt,
			&j.LockedBy,
			&lastOutcome,
			&j.LastError,
			&createdAt,
			&completedAt,
		); err != nil {
			return nil, err
		}
		if versionID != nil {
			j.Object.VersionID = *versionID
		}
		if statusStr != nil {
			j.Status = evidence.ScanJobStatus(*statusStr)
		}
		if lastOutcome != nil {
			o := evidence.ScanOutcome(*lastOutcome)
			j.LastOutcome = &o
		}
		j.NextAttemptAt = nextAttempt.UTC()
		j.CreatedAt = createdAt.UTC()
		if lockedAt != nil {
			t := lockedAt.UTC()
			j.LockedAt = &t
		}
		if completedAt != nil {
			t := completedAt.UTC()
			j.CompletedAt = &t
		}
		jobs = append(jobs, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return jobs, nil
}
