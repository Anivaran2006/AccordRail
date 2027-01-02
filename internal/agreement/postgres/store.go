// Package postgres persists the Agreement aggregate and its immutable
// AgreementVersion sequence in PostgreSQL with database-level immutability
// triggers and optimistic concurrency control.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Raizeo/AccordRail/internal/agreement"
	"github.com/Raizeo/AccordRail/internal/platform/money"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	// ErrNotFound indicates the agreement does not exist or is not accessible to the organization.
	ErrNotFound = errors.New("agreement store: not found")
	// ErrConcurrencyConflict indicates the agreement revision changed before this update committed.
	ErrConcurrencyConflict = errors.New("agreement store: concurrency conflict")
	// ErrInvalidArgument indicates a missing transaction, blank identifier, or invalid revision.
	ErrInvalidArgument = errors.New("agreement store: invalid argument")
)

// Record pairs a rehydrated Agreement aggregate with its persistence metadata.
type Record struct {
	Agreement            *agreement.Agreement
	Revision             int
	CurrentVersionNumber int64
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// Store provides organization-scoped PostgreSQL persistence for agreements.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore creates a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type lineItemJSON struct {
	LineID           string  `json:"line_id"`
	Description      string  `json:"description"`
	Quantity         int64   `json:"quantity"`
	Unit             string  `json:"unit"`
	AmountMinor      string  `json:"amount_minor"`
	CurrencyCode     string  `json:"currency_code"`
	DeliveryDeadline *string `json:"delivery_deadline"`
}

func formatOptionalUTC(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

func parseOptionalUTC(raw *string) (time.Time, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return time.Time{}, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, *raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse UTC timestamp: %w", err)
	}
	return parsed.UTC(), nil
}

func encodeLineItems(items []agreement.LineItem) ([]byte, error) {
	encoded := make([]lineItemJSON, len(items))
	for i, item := range items {
		encoded[i] = lineItemJSON{
			LineID:           item.LineID(),
			Description:      item.Description(),
			Quantity:         item.Quantity(),
			Unit:             item.Unit(),
			AmountMinor:      strconv.FormatInt(item.UnitPrice().Amount(), 10),
			CurrencyCode:     item.UnitPrice().Currency().Code(),
			DeliveryDeadline: formatOptionalUTC(item.DeliveryDeadline()),
		}
	}
	data, err := json.Marshal(encoded)
	if err != nil {
		return nil, fmt.Errorf("marshal line items: %w", err)
	}
	return data, nil
}

func decodeLineItems(data []byte) ([]agreement.LineItem, error) {
	var raw []lineItemJSON
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("unmarshal line items: %w", err)
	}
	items := make([]agreement.LineItem, len(raw))
	for i, r := range raw {
		amount, err := strconv.ParseInt(r.AmountMinor, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse line item %q amount_minor: %w", r.LineID, err)
		}
		cur, err := money.ParseCurrency(r.CurrencyCode)
		if err != nil {
			return nil, fmt.Errorf("parse line item %q currency: %w", r.LineID, err)
		}
		price, err := money.New(amount, cur)
		if err != nil {
			return nil, fmt.Errorf("construct line item %q price: %w", r.LineID, err)
		}
		deadline, err := parseOptionalUTC(r.DeliveryDeadline)
		if err != nil {
			return nil, fmt.Errorf("parse line item %q delivery_deadline: %w", r.LineID, err)
		}
		item, err := agreement.NewLineItem(r.LineID, r.Description, r.Quantity, r.Unit, price, deadline)
		if err != nil {
			return nil, fmt.Errorf("rehydrate line item %q: %w", r.LineID, err)
		}
		items[i] = item
	}
	return items, nil
}

// Create inserts a new agreement and all of its versions atomically inside tx.
// Callers own the transaction so outbox events can be enqueued in the same commit.
func (s *Store) Create(ctx context.Context, tx pgx.Tx, agg *agreement.Agreement) (Record, error) {
	if tx == nil {
		return Record{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	if agg == nil {
		return Record{}, fmt.Errorf("%w: agreement is required", agreement.ErrInvalidAgreement)
	}
	versions := agg.Versions()
	if len(versions) == 0 {
		return Record{}, fmt.Errorf("%w: at least one version is required", agreement.ErrInvalidVersion)
	}
	current := versions[len(versions)-1]

	const insertAgreementSQL = `
		INSERT INTO agreements (
			id, buyer_org_id, supplier_org_id, status, current_version_number, revision
		)
		VALUES ($1, $2, $3, $4, $5, 1)
		RETURNING revision, created_at, updated_at
	`
	var revision int
	var createdAt, updatedAt time.Time
	if err := tx.QueryRow(
		ctx,
		insertAgreementSQL,
		agg.ID(),
		agg.BuyerOrganizationID(),
		agg.SupplierOrganizationID(),
		string(agg.Status()),
		current.VersionNumber(),
	).Scan(&revision, &createdAt, &updatedAt); err != nil {
		return Record{}, fmt.Errorf("insert agreement %q: %w", agg.ID(), err)
	}

	for _, v := range versions {
		if err := insertVersion(ctx, tx, agg.ID(), v); err != nil {
			return Record{}, err
		}
	}

	return Record{
		Agreement:            agg,
		Revision:             revision,
		CurrentVersionNumber: current.VersionNumber(),
		CreatedAt:            createdAt.UTC(),
		UpdatedAt:            updatedAt.UTC(),
	}, nil
}

func insertVersion(ctx context.Context, tx pgx.Tx, agreementID string, v agreement.AgreementVersion) error {
	terms := v.Terms()
	lineItemsJSON, err := encodeLineItems(terms.LineItems())
	if err != nil {
		return err
	}
	var expiresAt *time.Time
	if !v.ExpiresAt().IsZero() {
		exp := v.ExpiresAt().UTC()
		expiresAt = &exp
	}

	const insertVersionSQL = `
		INSERT INTO agreement_versions (
			agreement_id,
			version_number,
			effective_at,
			expires_at,
			currency_code,
			acceptance_criteria,
			payment_term_days,
			line_items,
			content_digest
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, NULL)
	`
	if _, err := tx.Exec(
		ctx,
		insertVersionSQL,
		agreementID,
		v.VersionNumber(),
		v.EffectiveAt().UTC(),
		expiresAt,
		terms.CurrencyCode(),
		terms.AcceptanceCriteria(),
		terms.PaymentTermDays(),
		string(lineItemsJSON),
	); err != nil {
		return fmt.Errorf("insert agreement %q version %d: %w", agreementID, v.VersionNumber(), err)
	}
	return nil
}

// GetByID loads an agreement strictly scoped to orgID (buyer or supplier).
// Missing agreements and agreements belonging to unrelated organizations both
// return ErrNotFound to avoid existence leaks.
func (s *Store) GetByID(ctx context.Context, orgID, id string) (Record, error) {
	orgID = strings.TrimSpace(orgID)
	id = strings.TrimSpace(id)
	if orgID == "" {
		return Record{}, fmt.Errorf("%w: organization ID is required", ErrInvalidArgument)
	}
	if id == "" {
		return Record{}, ErrNotFound
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return Record{}, fmt.Errorf("begin get agreement: %w", err)
	}
	defer tx.Rollback(ctx)

	const selectSQL = `
		SELECT id, buyer_org_id, supplier_org_id, status, current_version_number,
		       revision, created_at, updated_at
		FROM agreements
		WHERE id = $1
		  AND (buyer_org_id = $2 OR supplier_org_id = $2)
	`
	rec, err := loadAggregate(ctx, tx, selectSQL, id, orgID)
	if err != nil {
		return Record{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("commit get agreement: %w", err)
	}
	return rec, nil
}

// AppendVersion appends a new immutable version inside tx using optimistic
// concurrency (FOR UPDATE + expectedRevision). Returns ErrConcurrencyConflict
// when another transaction committed a newer revision first.
func (s *Store) AppendVersion(
	ctx context.Context,
	tx pgx.Tx,
	agreementID string,
	expectedRevision int,
	input agreement.VersionInput,
) (Record, error) {
	agreementID = strings.TrimSpace(agreementID)
	if tx == nil {
		return Record{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	if agreementID == "" {
		return Record{}, fmt.Errorf("%w: agreement ID is required", ErrInvalidArgument)
	}
	if expectedRevision < 1 {
		return Record{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidArgument)
	}

	rec, err := lockAggregate(ctx, tx, agreementID)
	if err != nil {
		return Record{}, err
	}
	if rec.Revision != expectedRevision {
		return Record{}, ErrConcurrencyConflict
	}

	newVersion, err := rec.Agreement.Amend(input)
	if err != nil {
		return Record{}, err
	}
	if err := insertVersion(ctx, tx, agreementID, newVersion); err != nil {
		return Record{}, err
	}

	const updateSQL = `
		UPDATE agreements
		SET current_version_number = $1,
		    revision = revision + 1,
		    updated_at = now()
		WHERE id = $2
		  AND revision = $3
		RETURNING revision, updated_at
	`
	var newRev int
	var updatedAt time.Time
	err = tx.QueryRow(ctx, updateSQL, newVersion.VersionNumber(), agreementID, expectedRevision).Scan(&newRev, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrConcurrencyConflict
	}
	if err != nil {
		return Record{}, fmt.Errorf("update agreement %q revision: %w", agreementID, err)
	}

	rec.Revision = newRev
	rec.CurrentVersionNumber = newVersion.VersionNumber()
	rec.UpdatedAt = updatedAt.UTC()
	return rec, nil
}

// UpdateStatus validates and applies a lifecycle transition inside tx using
// optimistic concurrency (FOR UPDATE + expectedRevision).
func (s *Store) UpdateStatus(
	ctx context.Context,
	tx pgx.Tx,
	agreementID string,
	expectedRevision int,
	next agreement.AgreementStatus,
) (Record, error) {
	agreementID = strings.TrimSpace(agreementID)
	if tx == nil {
		return Record{}, fmt.Errorf("%w: transaction is required", ErrInvalidArgument)
	}
	if agreementID == "" {
		return Record{}, fmt.Errorf("%w: agreement ID is required", ErrInvalidArgument)
	}
	if expectedRevision < 1 {
		return Record{}, fmt.Errorf("%w: expectedRevision must be >= 1", ErrInvalidArgument)
	}

	rec, err := lockAggregate(ctx, tx, agreementID)
	if err != nil {
		return Record{}, err
	}
	if rec.Revision != expectedRevision {
		return Record{}, ErrConcurrencyConflict
	}

	if err := rec.Agreement.TransitionTo(next); err != nil {
		return Record{}, err
	}

	const updateSQL = `
		UPDATE agreements
		SET status = $1,
		    revision = revision + 1,
		    updated_at = now()
		WHERE id = $2
		  AND revision = $3
		RETURNING revision, updated_at
	`
	var newRev int
	var updatedAt time.Time
	err = tx.QueryRow(ctx, updateSQL, string(next), agreementID, expectedRevision).Scan(&newRev, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrConcurrencyConflict
	}
	if err != nil {
		return Record{}, fmt.Errorf("update agreement %q status: %w", agreementID, err)
	}

	rec.Revision = newRev
	rec.UpdatedAt = updatedAt.UTC()
	return rec, nil
}

func lockAggregate(ctx context.Context, tx pgx.Tx, agreementID string) (Record, error) {
	const lockSQL = `
		SELECT id, buyer_org_id, supplier_org_id, status, current_version_number,
		       revision, created_at, updated_at
		FROM agreements
		WHERE id = $1
		FOR UPDATE
	`
	return loadAggregate(ctx, tx, lockSQL, agreementID)
}

func loadAggregate(ctx context.Context, tx pgx.Tx, query string, args ...any) (Record, error) {
	var id, buyerOrgID, supplierOrgID, status string
	var currentVersion int64
	var revision int
	var createdAt, updatedAt time.Time

	err := tx.QueryRow(ctx, query, args...).Scan(
		&id, &buyerOrgID, &supplierOrgID, &status, &currentVersion,
		&revision, &createdAt, &updatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("load agreement: %w", err)
	}

	const versionsSQL = `
		SELECT version_number, effective_at, expires_at, currency_code,
		       acceptance_criteria, payment_term_days, line_items
		FROM agreement_versions
		WHERE agreement_id = $1
		ORDER BY version_number ASC
	`
	rows, err := tx.Query(ctx, versionsSQL, id)
	if err != nil {
		return Record{}, fmt.Errorf("query agreement versions for %q: %w", id, err)
	}
	defer rows.Close()

	var inputs []agreement.VersionInput
	for rows.Next() {
		var versionNumber, paymentTermDays int64
		var effectiveAt time.Time
		var expiresAt *time.Time
		var currencyCode, acceptanceCriteria string
		var lineItemsRaw []byte

		if err := rows.Scan(
			&versionNumber, &effectiveAt, &expiresAt, &currencyCode,
			&acceptanceCriteria, &paymentTermDays, &lineItemsRaw,
		); err != nil {
			return Record{}, fmt.Errorf("scan agreement version for %q: %w", id, err)
		}
		if versionNumber != int64(len(inputs)+1) {
			return Record{}, fmt.Errorf("corrupt version sequence for %q: got %d, want %d", id, versionNumber, len(inputs)+1)
		}
		items, err := decodeLineItems(lineItemsRaw)
		if err != nil {
			return Record{}, err
		}
		terms, err := agreement.NewTerms(strings.TrimSpace(currencyCode), items, acceptanceCriteria, paymentTermDays)
		if err != nil {
			return Record{}, err
		}
		input := agreement.VersionInput{
			EffectiveAt: effectiveAt.UTC(),
			Terms:       terms,
		}
		if expiresAt != nil {
			input.ExpiresAt = expiresAt.UTC()
		}
		inputs = append(inputs, input)
	}
	if err := rows.Err(); err != nil {
		return Record{}, fmt.Errorf("iterate agreement versions for %q: %w", id, err)
	}

	agg, err := agreement.Rehydrate(id, buyerOrgID, supplierOrgID, agreement.AgreementStatus(status), inputs)
	if err != nil {
		return Record{}, err
	}
	return Record{
		Agreement:            agg,
		Revision:             revision,
		CurrentVersionNumber: currentVersion,
		CreatedAt:            createdAt.UTC(),
		UpdatedAt:            updatedAt.UTC(),
	}, nil
}
