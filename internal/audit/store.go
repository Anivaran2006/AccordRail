package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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

// ListFilter constrains organization- and resource-scoped audit queries.
type ListFilter struct {
	ActorID string
	Action  string
	Since   *time.Time
	Until   *time.Time
	Limit   int
}

// Store provides append-only PostgreSQL persistence and organization-scoped
// queries for audit events.
//
// Store intentionally exposes no update or delete methods: audit records are
// immutable at both the application boundary and the database trigger level.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a Store backed by the provided PostgreSQL connection pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Append persists an audit event inside the caller's PostgreSQL transaction.
//
// Transaction-boundary expectation:
// Callers performing a business state mutation (for example creating an
// agreement, transitioning status, or recording evidence) must open a
// transaction, perform the domain write, enqueue any outbox events, and call
// Append using that same pgx.Tx before committing. If the transaction rolls
// back, the audit record is rolled back atomically with the business change.
func (s *Store) Append(ctx context.Context, tx pgx.Tx, event Event) (Event, error) {
	if tx == nil {
		return Event{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	normalizedMeta, rawMeta, err := event.validateAndEncodeMetadata()
	if err != nil {
		return Event{}, err
	}

	occurredUTC := event.OccurredAt.UTC()
	const insertSQL = `
		INSERT INTO audit_events (
			id,
			organization_id,
			actor_id,
			action,
			resource_type,
			resource_id,
			occurred_at,
			metadata
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)
		RETURNING recorded_at
	`

	var recordedAt time.Time
	err = tx.QueryRow(
		ctx,
		insertSQL,
		event.ID,
		event.OrganizationID,
		event.ActorID,
		event.Action,
		event.ResourceType,
		event.ResourceID,
		occurredUTC,
		string(rawMeta),
	).Scan(&recordedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Event{}, fmt.Errorf("%w: %s", ErrDuplicateEvent, event.ID)
		}
		return Event{}, fmt.Errorf("append audit event %q: %w", event.ID, err)
	}

	return Event{
		ID:             event.ID,
		OrganizationID: event.OrganizationID,
		ActorID:        event.ActorID,
		Action:         event.Action,
		ResourceType:   event.ResourceType,
		ResourceID:     event.ResourceID,
		OccurredAt:     occurredUTC,
		RecordedAt:     recordedAt.UTC(),
		Metadata:       normalizedMeta,
	}, nil
}

// GetByID fetches a single audit event scoped to organizationID.
func (s *Store) GetByID(ctx context.Context, organizationID, eventID string) (Event, error) {
	if s.pool == nil {
		return Event{}, fmt.Errorf("%w: pool is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(organizationID) == "" {
		return Event{}, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(eventID) == "" {
		return Event{}, fmt.Errorf("%w: event_id is required", ErrInvalidArgument)
	}

	const querySQL = `
		SELECT
			id,
			organization_id,
			actor_id,
			action,
			resource_type,
			resource_id,
			occurred_at,
			recorded_at,
			metadata
		FROM audit_events
		WHERE organization_id = $1
		  AND id = $2
	`

	row := s.pool.QueryRow(ctx, querySQL, organizationID, eventID)
	ev, err := scanAuditEvent(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return Event{}, fmt.Errorf("get audit event %q: %w", eventID, err)
	}
	return ev, nil
}

// ListByOrganization returns audit events for organizationID ordered by
// occurred_at DESC, id DESC.
func (s *Store) ListByOrganization(ctx context.Context, organizationID string, filter ListFilter) ([]Event, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("%w: pool is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(organizationID) == "" {
		return nil, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	limit, err := validateListFilter(filter)
	if err != nil {
		return nil, err
	}

	args := []any{organizationID}
	var where strings.Builder
	where.WriteString("WHERE organization_id = $1")
	args = appendFilterClauses(&where, args, filter)

	querySQL := fmt.Sprintf(`
		SELECT
			id,
			organization_id,
			actor_id,
			action,
			resource_type,
			resource_id,
			occurred_at,
			recorded_at,
			metadata
		FROM audit_events
		%s
		ORDER BY occurred_at DESC, id DESC
		LIMIT $%d
	`, where.String(), len(args)+1)
	args = append(args, limit)

	return s.queryEvents(ctx, querySQL, args...)
}

// ListByResource returns audit events for a specific resource within
// organizationID, ordered by occurred_at DESC, id DESC.
func (s *Store) ListByResource(ctx context.Context, organizationID, resourceType, resourceID string, filter ListFilter) ([]Event, error) {
	if s.pool == nil {
		return nil, fmt.Errorf("%w: pool is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(organizationID) == "" {
		return nil, fmt.Errorf("%w: organization_id is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(resourceType) == "" {
		return nil, fmt.Errorf("%w: resource_type is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(resourceID) == "" {
		return nil, fmt.Errorf("%w: resource_id is required", ErrInvalidArgument)
	}
	limit, err := validateListFilter(filter)
	if err != nil {
		return nil, err
	}

	args := []any{organizationID, resourceType, resourceID}
	var where strings.Builder
	where.WriteString("WHERE organization_id = $1 AND resource_type = $2 AND resource_id = $3")
	args = appendFilterClauses(&where, args, filter)

	querySQL := fmt.Sprintf(`
		SELECT
			id,
			organization_id,
			actor_id,
			action,
			resource_type,
			resource_id,
			occurred_at,
			recorded_at,
			metadata
		FROM audit_events
		%s
		ORDER BY occurred_at DESC, id DESC
		LIMIT $%d
	`, where.String(), len(args)+1)
	args = append(args, limit)

	return s.queryEvents(ctx, querySQL, args...)
}

func validateListFilter(filter ListFilter) (int, error) {
	if filter.Limit < 0 || filter.Limit > MaxListLimit {
		return 0, fmt.Errorf("%w: limit must be between 1 and %d", ErrInvalidArgument, MaxListLimit)
	}
	if filter.Since != nil && filter.Until != nil && filter.Since.After(*filter.Until) {
		return 0, fmt.Errorf("%w: since cannot be after until", ErrInvalidArgument)
	}
	if filter.Limit == 0 {
		return DefaultListLimit, nil
	}
	return filter.Limit, nil
}

func appendFilterClauses(where *strings.Builder, args []any, filter ListFilter) []any {
	if strings.TrimSpace(filter.ActorID) != "" {
		args = append(args, filter.ActorID)
		fmt.Fprintf(where, " AND actor_id = $%d", len(args))
	}
	if strings.TrimSpace(filter.Action) != "" {
		args = append(args, filter.Action)
		fmt.Fprintf(where, " AND action = $%d", len(args))
	}
	if filter.Since != nil {
		args = append(args, filter.Since.UTC())
		fmt.Fprintf(where, " AND occurred_at >= $%d", len(args))
	}
	if filter.Until != nil {
		args = append(args, filter.Until.UTC())
		fmt.Fprintf(where, " AND occurred_at <= $%d", len(args))
	}
	return args
}

func (s *Store) queryEvents(ctx context.Context, querySQL string, args ...any) ([]Event, error) {
	rows, err := s.pool.Query(ctx, querySQL, args...)
	if err != nil {
		return nil, fmt.Errorf("query audit events: %w", err)
	}
	defer rows.Close()

	var events []Event
	for rows.Next() {
		ev, err := scanAuditEvent(rows)
		if err != nil {
			return nil, fmt.Errorf("scan audit event: %w", err)
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit events: %w", err)
	}
	return events, nil
}

func scanAuditEvent(row pgx.Row) (Event, error) {
	var ev Event
	var occurredAt, recordedAt time.Time
	var rawMeta []byte
	if err := row.Scan(
		&ev.ID,
		&ev.OrganizationID,
		&ev.ActorID,
		&ev.Action,
		&ev.ResourceType,
		&ev.ResourceID,
		&occurredAt,
		&recordedAt,
		&rawMeta,
	); err != nil {
		return Event{}, err
	}
	ev.OccurredAt = occurredAt.UTC()
	ev.RecordedAt = recordedAt.UTC()

	dec := json.NewDecoder(bytes.NewReader(rawMeta))
	dec.UseNumber()
	if err := dec.Decode(&ev.Metadata); err != nil {
		return Event{}, fmt.Errorf("decode audit metadata for %q: %w", ev.ID, err)
	}
	if ev.Metadata == nil {
		ev.Metadata = map[string]any{}
	}
	return ev, nil
}
