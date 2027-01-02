// Package inbox provides a PostgreSQL-backed transactional consumer inbox for
// deduplicating at-least-once event deliveries.
//
// Consumers record a deduplication marker inside the same PostgreSQL
// transaction as their local database mutations so both commit or roll back
// atomically. The inbox does not make remote HTTP, webhook, or third-party
// provider side effects atomic or exactly-once.
package inbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/Raizeo/AccordRail/internal/events"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// MaxIdentifierLength caps consumer_id, event_id, and event_type lengths.
	MaxIdentifierLength = 255

	// DefaultRetention is the default deduplication retention window when
	// Entry.Retention is zero.
	DefaultRetention = 30 * 24 * time.Hour

	// MinRetention ensures expires_at is strictly greater than processed_at at
	// PostgreSQL microsecond timestamp resolution.
	MinRetention = time.Second

	// DefaultPruneLimit bounds the number of expired rows removed per PruneExpired call.
	DefaultPruneLimit = 1000
)

// Status indicates whether an event delivery was accepted for first processing
// or recognized as a duplicate.
type Status string

const (
	// StatusAccepted indicates the (consumer_id, event_id) marker was inserted
	// by this transaction and the consumer should apply its local side effects.
	StatusAccepted Status = "accepted"

	// StatusDuplicate indicates the (consumer_id, event_id) marker already
	// existed and the consumer should skip re-applying its local side effects.
	StatusDuplicate Status = "duplicate"
)

// Entry describes the deduplication metadata for a single consumer/event pair.
// Event payloads are intentionally excluded so duplicate handling cannot leak
// sensitive or commercial payload data.
type Entry struct {
	ConsumerID     string
	EventID        string
	EventType      string
	OrganizationID *string
	Retention      time.Duration
}

// Validate checks that identifiers, optional organization_id, and retention are
// well-formed and within bounds.
func (e Entry) Validate() error {
	if err := validateIdentifier("consumer_id", e.ConsumerID); err != nil {
		return err
	}
	if err := validateIdentifier("event_id", e.EventID); err != nil {
		return err
	}
	if e.EventType != "" {
		if err := validateIdentifier("event_type", e.EventType); err != nil {
			return err
		}
	}
	if e.OrganizationID != nil {
		if !isUUID(*e.OrganizationID) {
			return fmt.Errorf("%w: organization_id must be a valid UUID", ErrInvalidEntry)
		}
	}
	if e.Retention != 0 && e.Retention < MinRetention {
		return fmt.Errorf("%w: retention must be at least %s", ErrInvalidEntry, MinRetention)
	}
	return nil
}

// Result describes the outcome of recording an inbox entry. It intentionally
// omits any event payload data.
type Result struct {
	Status         Status
	ConsumerID     string
	EventID        string
	EventType      string
	OrganizationID *string
	ProcessedAt    time.Time
	ExpiresAt      time.Time
}

// IsDuplicate reports whether this delivery was already recorded for the consumer.
func (r Result) IsDuplicate() bool {
	return r.Status == StatusDuplicate
}

// Store performs transactional consumer inbox deduplication and bounded pruning
// against PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by the provided PostgreSQL connection pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Record attempts to insert a deduplication marker for (entry.ConsumerID, entry.EventID)
// within the caller-owned transaction tx.
//
// On first processing, Record returns Result{Status: StatusAccepted, ...}.
// On duplicate delivery (including concurrent deliveries after the first
// transaction commits), Record returns Result{Status: StatusDuplicate, ...}
// with the original ProcessedAt and ExpiresAt timestamps and no payload data.
//
// If tx is rolled back, the deduplication marker is also rolled back.
func (s *Store) Record(ctx context.Context, tx pgx.Tx, entry Entry) (Result, error) {
	if tx == nil {
		return Result{}, ErrNilTransaction
	}
	if err := entry.Validate(); err != nil {
		return Result{}, err
	}

	retention := entry.Retention
	if retention == 0 {
		retention = DefaultRetention
	}
	retentionMicros := int64(retention / time.Microsecond)

	var orgID *string
	if entry.OrganizationID != nil {
		normalized := strings.ToLower(*entry.OrganizationID)
		orgID = &normalized
	}

	const insertSQL = `
		INSERT INTO consumer_inbox (
			consumer_id,
			event_id,
			event_type,
			organization_id,
			processed_at,
			expires_at
		)
		VALUES (
			$1,
			$2,
			NULLIF($3, ''),
			$4::uuid,
			now(),
			now() + ($5::bigint * interval '1 microsecond')
		)
		ON CONFLICT (consumer_id, event_id) DO NOTHING
		RETURNING consumer_id, event_id, COALESCE(event_type, ''), organization_id::text, processed_at, expires_at
	`

	const selectSQL = `
		SELECT consumer_id, event_id, COALESCE(event_type, ''), organization_id::text, processed_at, expires_at
		FROM consumer_inbox
		WHERE consumer_id = $1 AND event_id = $2
	`

	// Retry once if an expired row is pruned between INSERT and SELECT under READ COMMITTED.
	for attempt := 0; attempt < 2; attempt++ {
		var res Result
		err := tx.QueryRow(
			ctx,
			insertSQL,
			entry.ConsumerID,
			entry.EventID,
			entry.EventType,
			orgID,
			retentionMicros,
		).Scan(
			&res.ConsumerID,
			&res.EventID,
			&res.EventType,
			&res.OrganizationID,
			&res.ProcessedAt,
			&res.ExpiresAt,
		)
		if err == nil {
			res.Status = StatusAccepted
			res.ProcessedAt = res.ProcessedAt.UTC()
			res.ExpiresAt = res.ExpiresAt.UTC()
			return res, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Result{}, fmt.Errorf("inbox record insert: %w", err)
		}

		err = tx.QueryRow(ctx, selectSQL, entry.ConsumerID, entry.EventID).Scan(
			&res.ConsumerID,
			&res.EventID,
			&res.EventType,
			&res.OrganizationID,
			&res.ProcessedAt,
			&res.ExpiresAt,
		)
		if err == nil {
			res.Status = StatusDuplicate
			res.ProcessedAt = res.ProcessedAt.UTC()
			res.ExpiresAt = res.ExpiresAt.UTC()
			return res, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return Result{}, fmt.Errorf("inbox record lookup: %w", err)
		}
	}

	return Result{}, errors.New("inbox record failed after concurrent deletion")
}

// RecordEnvelope records a deduplication marker for an events.Envelope within
// the caller-owned transaction tx, without persisting the envelope payload.
func (s *Store) RecordEnvelope(
	ctx context.Context,
	tx pgx.Tx,
	consumerID string,
	env events.Envelope,
	retention time.Duration,
) (Result, error) {
	if err := env.Validate(); err != nil {
		return Result{}, fmt.Errorf("%w: %v", ErrInvalidEntry, err)
	}
	return s.Record(ctx, tx, Entry{
		ConsumerID:     consumerID,
		EventID:        env.EventID,
		EventType:      env.EventType,
		OrganizationID: env.OrganizationID,
		Retention:      retention,
	})
}

// PruneExpired deletes up to limit expired inbox markers whose retention
// window has elapsed. Callers should only prune after the event source's
// redelivery window has closed, as pruning allows a subsequent redelivery of
// the same event_id to be treated as new.
func (s *Store) PruneExpired(ctx context.Context, limit int) (int64, error) {
	if s.pool == nil {
		return 0, errors.New("inbox prune requires a non-nil pool")
	}
	if limit <= 0 {
		limit = DefaultPruneLimit
	}

	const pruneSQL = `
		DELETE FROM consumer_inbox
		WHERE ctid IN (
			SELECT ctid
			FROM consumer_inbox
			WHERE expires_at <= now()
			ORDER BY expires_at ASC
			LIMIT $1
		)
	`
	tag, err := s.pool.Exec(ctx, pruneSQL, limit)
	if err != nil {
		return 0, fmt.Errorf("inbox prune expired: %w", err)
	}
	return tag.RowsAffected(), nil
}

func validateIdentifier(name, value string) error {
	if value == "" {
		return fmt.Errorf("%w: %s is required", ErrInvalidEntry, name)
	}
	if len(value) > MaxIdentifierLength {
		return fmt.Errorf("%w: %s exceeds %d bytes", ErrInvalidEntry, name, MaxIdentifierLength)
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return fmt.Errorf("%w: %s must not contain whitespace or control characters", ErrInvalidEntry, name)
		}
	}
	return nil
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}
