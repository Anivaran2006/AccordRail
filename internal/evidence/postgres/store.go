// Package postgres provides tenant-scoped PostgreSQL persistence for evidence metadata.
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/evidence"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// DefaultListLimit is used when ListFilter.Limit is zero.
	DefaultListLimit = 50
	// MaxListLimit is the maximum page size accepted by list queries.
	MaxListLimit = 200
)

var (
	// ErrNotFound indicates the evidence metadata record does not exist for the organization.
	ErrNotFound = errors.New("evidence store: not found")
	// ErrDuplicateEvidence indicates an evidence record with the same ID or object_key already exists.
	ErrDuplicateEvidence = errors.New("evidence store: duplicate evidence identifier or object key")
	// ErrInvalidArgument indicates a missing pool, nil transaction, blank identifier, or invalid filter.
	ErrInvalidArgument = errors.New("evidence store: invalid argument")
)

// ListFilter constrains organization- and transaction-scoped evidence queries.
type ListFilter struct {
	ObligationID string
	Status       *evidence.VerificationStatus
	Limit        int
}

// Store persists and retrieves tenant-scoped evidence metadata in PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Create inserts a new evidence metadata record inside the caller's transaction.
func (s *Store) Create(ctx context.Context, tx pgx.Tx, meta evidence.Metadata) (evidence.Metadata, error) {
	if tx == nil {
		return evidence.Metadata{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	normalized, err := evidence.NewMetadata(
		meta.ID,
		meta.OrganizationID,
		meta.TransactionID,
		meta.ObligationID,
		meta.ObjectKey,
		meta.ChecksumSHA256,
		meta.SizeBytes,
		meta.MediaType,
		meta.SubmitterID,
		meta.Source,
		meta.Status,
	)
	if err != nil {
		return evidence.Metadata{}, err
	}

	const insertSQL = `
		INSERT INTO evidence_metadata (
			id,
			organization_id,
			transaction_id,
			obligation_id,
			object_key,
			checksum_sha256,
			size_bytes,
			media_type,
			submitter_id,
			source,
			verification_status
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		RETURNING created_at, updated_at
	`

	var createdAt, updatedAt time.Time
	err = tx.QueryRow(
		ctx,
		insertSQL,
		normalized.ID,
		normalized.OrganizationID,
		normalized.TransactionID,
		normalized.ObligationID,
		normalized.ObjectKey,
		normalized.ChecksumSHA256,
		normalized.SizeBytes,
		normalized.MediaType,
		normalized.SubmitterID,
		normalized.Source,
		string(normalized.Status),
	).Scan(&createdAt, &updatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return evidence.Metadata{}, fmt.Errorf("%w: %s", ErrDuplicateEvidence, normalized.ID)
		}
		return evidence.Metadata{}, fmt.Errorf("create evidence metadata %q: %w", normalized.ID, err)
	}

	normalized.CreatedAt = createdAt.UTC()
	normalized.UpdatedAt = updatedAt.UTC()
	return normalized, nil
}

// GetByID retrieves an evidence metadata record scoped strictly to organizationID.
func (s *Store) GetByID(ctx context.Context, organizationID, evidenceID string) (evidence.Metadata, error) {
	if s.pool == nil {
		return evidence.Metadata{}, fmt.Errorf("%w: pool is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(organizationID) == "" {
		return evidence.Metadata{}, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(evidenceID) == "" {
		return evidence.Metadata{}, fmt.Errorf("%w: evidence_id is required", ErrInvalidArgument)
	}

	const querySQL = `
		SELECT
			id,
			organization_id,
			transaction_id,
			obligation_id,
			object_key,
			checksum_sha256,
			size_bytes,
			media_type,
			submitter_id,
			source,
			verification_status,
			created_at,
			updated_at
		FROM evidence_metadata
		WHERE organization_id = $1
		  AND id = $2
	`

	meta, err := scanMetadata(s.pool.QueryRow(ctx, querySQL, organizationID, evidenceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence.Metadata{}, ErrNotFound
	}
	if err != nil {
		return evidence.Metadata{}, fmt.Errorf("get evidence metadata %q: %w", evidenceID, err)
	}
	return meta, nil
}

// ListByTransaction lists evidence metadata for a transaction scoped strictly
// to organizationID, ordered by created_at DESC, id DESC.
func (s *Store) ListByTransaction(ctx context.Context, organizationID, transactionID string, filter ListFilter) ([]evidence.Metadata, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("%w: pool is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(organizationID) == "" {
		return nil, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(transactionID) == "" {
		return nil, fmt.Errorf("%w: transaction_id is required", ErrInvalidArgument)
	}
	limit, err := validateListFilter(filter)
	if err != nil {
		return nil, err
	}

	args := []any{organizationID, transactionID}
	var where strings.Builder
	where.WriteString("WHERE organization_id = $1 AND transaction_id = $2")

	if strings.TrimSpace(filter.ObligationID) != "" {
		args = append(args, filter.ObligationID)
		fmt.Fprintf(&where, " AND obligation_id = $%d", len(args))
	}
	if filter.Status != nil {
		args = append(args, string(*filter.Status))
		fmt.Fprintf(&where, " AND verification_status = $%d", len(args))
	}

	querySQL := fmt.Sprintf(`
		SELECT
			id,
			organization_id,
			transaction_id,
			obligation_id,
			object_key,
			checksum_sha256,
			size_bytes,
			media_type,
			submitter_id,
			source,
			verification_status,
			created_at,
			updated_at
		FROM evidence_metadata
		%s
		ORDER BY created_at DESC, id DESC
		LIMIT $%d
	`, where.String(), len(args)+1)
	args = append(args, limit)

	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, fmt.Errorf("list evidence metadata for transaction %q: %w", transactionID, err)
	}
	defer rows.Close()

	var results []evidence.Metadata
	for rows.Next() {
		meta, err := scanMetadata(rows)
		if err != nil {
			return nil, fmt.Errorf("scan evidence metadata: %w", err)
		}
		results = append(results, meta)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate evidence metadata: %w", err)
	}
	return results, nil
}

func validateListFilter(filter ListFilter) (int, error) {
	if filter.Limit < 0 || filter.Limit > MaxListLimit {
		return 0, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidArgument, MaxListLimit)
	}
	if filter.Status != nil && !filter.Status.IsValid() {
		return 0, fmt.Errorf("%w: %w: %q", ErrInvalidArgument, evidence.ErrInvalidStatus, *filter.Status)
	}
	if filter.Limit == 0 {
		return DefaultListLimit, nil
	}
	return filter.Limit, nil
}

func scanMetadata(row pgx.Row) (evidence.Metadata, error) {
	var meta evidence.Metadata
	var statusRaw string
	var createdAt, updatedAt time.Time
	if err := row.Scan(
		&meta.ID,
		&meta.OrganizationID,
		&meta.TransactionID,
		&meta.ObligationID,
		&meta.ObjectKey,
		&meta.ChecksumSHA256,
		&meta.SizeBytes,
		&meta.MediaType,
		&meta.SubmitterID,
		&meta.Source,
		&statusRaw,
		&createdAt,
		&updatedAt,
	); err != nil {
		return evidence.Metadata{}, err
	}
	status, err := evidence.ParseVerificationStatus(statusRaw)
	if err != nil {
		return evidence.Metadata{}, err
	}
	meta.Status = status
	meta.CreatedAt = createdAt.UTC()
	meta.UpdatedAt = updatedAt.UTC()
	return meta, nil
}
