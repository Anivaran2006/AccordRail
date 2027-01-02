// Package idempotency provides canonical request fingerprinting and
// PostgreSQL-backed durable idempotency-key coordination scoped by verified
// organization, authenticated actor/client, and operation identity.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// DefaultTTL bounds how long completed idempotency records are retained.
	DefaultTTL = 24 * time.Hour
	// MaxKeyLength caps client-supplied idempotency keys.
	MaxKeyLength = 255
)

var (
	// ErrInvalidScope indicates missing or oversized scope fields.
	ErrInvalidScope = errors.New("invalid idempotency scope")
	// ErrKeyConflict indicates an idempotency key was reused with a different request fingerprint.
	ErrKeyConflict = errors.New("idempotency key reused with a different request")
	// ErrInProgress indicates another request with the same scope and key is still executing.
	ErrInProgress = errors.New("idempotency key is currently in progress")
)

// Status represents the outcome of reserving an idempotency key.
type Status string

const (
	StatusAcquired   Status = "acquired"
	StatusReplay     Status = "replay"
	StatusConflict   Status = "conflict"
	StatusInProgress Status = "in_progress"
)

// Scope uniquely identifies an idempotent operation. OrganizationID and ActorID
// must come from verified authentication context, never untrusted headers.
type Scope struct {
	OrganizationID string
	ActorID        string
	Operation      string
	Key            string
}

// Validate checks that all scope components are non-empty and bounded.
func (s Scope) Validate() error {
	if strings.TrimSpace(s.OrganizationID) == "" {
		return fmt.Errorf("%w: organization_id is required", ErrInvalidScope)
	}
	if strings.TrimSpace(s.ActorID) == "" {
		return fmt.Errorf("%w: actor_id is required", ErrInvalidScope)
	}
	if strings.TrimSpace(s.Operation) == "" {
		return fmt.Errorf("%w: operation is required", ErrInvalidScope)
	}
	key := strings.TrimSpace(s.Key)
	if key == "" || len(key) > MaxKeyLength {
		return fmt.Errorf("%w: key must be between 1 and %d bytes", ErrInvalidScope, MaxKeyLength)
	}
	return nil
}

// Response captures the completed HTTP outcome stored atomically with the mutation.
type Response struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

// Result is returned by BeginTx.
type Result struct {
	Status   Status
	Response *Response
}

// CanonicalizeJSON normalizes valid JSON by sorting object keys recursively
// and stripping insignificant whitespace. Non-JSON bytes are returned unchanged.
func CanonicalizeJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	out, err := marshalCanonical(v)
	if err != nil {
		return raw
	}
	return out
}

func marshalCanonical(v any) ([]byte, error) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := json.Marshal(k)
			if err != nil {
				return nil, err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			vb, err := marshalCanonical(x[k])
			if err != nil {
				return nil, err
			}
			buf.Write(vb)
		}
		buf.WriteByte('}')
		return buf.Bytes(), nil
	case []any:
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, elem := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			eb, err := marshalCanonical(elem)
			if err != nil {
				return nil, err
			}
			buf.Write(eb)
		}
		buf.WriteByte(']')
		return buf.Bytes(), nil
	default:
		return json.Marshal(x)
	}
}

// Fingerprint computes a SHA-256 hex digest over HTTP method, normalized
// operation name, and canonicalized request body.
func Fingerprint(method, operation string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(strings.ToUpper(strings.TrimSpace(method))))
	h.Write([]byte{'\n'})
	h.Write([]byte(strings.TrimSpace(operation)))
	h.Write([]byte{'\n'})
	h.Write(CanonicalizeJSON(body))
	return hex.EncodeToString(h.Sum(nil))
}

// Store coordinates durable idempotency records inside PostgreSQL transactions.
type Store struct {
	TTL time.Duration
	Now func() time.Time
}

// NewStore constructs a Store with bounded expiry.
func NewStore(ttl time.Duration) *Store {
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Store{
		TTL: ttl,
		Now: time.Now,
	}
}

// BeginTx attempts to acquire scope inside tx. It returns:
//   - StatusAcquired when the caller may execute the business mutation and call CompleteTx.
//   - StatusReplay with the stored Response when an identical completed record exists.
//   - StatusConflict when the key was already used with a different fingerprint.
//   - StatusInProgress when a non-expired identical request is still executing.
//
// Expired records are reclaimed atomically inside tx.
func (s *Store) BeginTx(ctx context.Context, tx pgx.Tx, scope Scope, fingerprint string) (Result, error) {
	if err := scope.Validate(); err != nil {
		return Result{}, err
	}
	now := s.Now().UTC()
	expiresAt := now.Add(s.TTL)

	tag, err := tx.Exec(ctx, `
		INSERT INTO idempotency_keys (
			organization_id, actor_id, operation, idempotency_key,
			request_fingerprint, status, created_at, updated_at, expires_at
		) VALUES ($1, $2, $3, $4, $5, 'in_progress', $6, $6, $7)
		ON CONFLICT (organization_id, actor_id, operation, idempotency_key) DO NOTHING
	`, scope.OrganizationID, scope.ActorID, scope.Operation, scope.Key, fingerprint, now, expiresAt)
	if err != nil {
		return Result{}, err
	}
	if tag.RowsAffected() == 1 {
		return Result{Status: StatusAcquired}, nil
	}

	var (
		existingFP  string
		status      string
		respStatus  *int
		respCT      *string
		respBody    []byte
		existingExp time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT request_fingerprint, status, response_status, response_content_type, response_body, expires_at
		FROM idempotency_keys
		WHERE organization_id = $1 AND actor_id = $2 AND operation = $3 AND idempotency_key = $4
		FOR UPDATE
	`, scope.OrganizationID, scope.ActorID, scope.Operation, scope.Key).Scan(
		&existingFP, &status, &respStatus, &respCT, &respBody, &existingExp,
	)
	if err != nil {
		return Result{}, err
	}

	if !existingExp.After(now) {
		_, err = tx.Exec(ctx, `
			UPDATE idempotency_keys
			SET request_fingerprint = $5, status = 'in_progress',
			    response_status = NULL, response_content_type = NULL, response_body = NULL,
			    updated_at = $6, expires_at = $7
			WHERE organization_id = $1 AND actor_id = $2 AND operation = $3 AND idempotency_key = $4
		`, scope.OrganizationID, scope.ActorID, scope.Operation, scope.Key, fingerprint, now, expiresAt)
		if err != nil {
			return Result{}, err
		}
		return Result{Status: StatusAcquired}, nil
	}

	if existingFP != fingerprint {
		return Result{Status: StatusConflict}, ErrKeyConflict
	}
	if status == "completed" {
		resp := &Response{Body: respBody}
		if respStatus != nil {
			resp.StatusCode = *respStatus
		}
		if respCT != nil {
			resp.ContentType = *respCT
		}
		return Result{Status: StatusReplay, Response: resp}, nil
	}
	return Result{Status: StatusInProgress}, ErrInProgress
}

// CompleteTx records the final HTTP response inside the same transaction as the
// business mutation so both commit or roll back atomically.
func (s *Store) CompleteTx(ctx context.Context, tx pgx.Tx, scope Scope, resp Response) error {
	if err := scope.Validate(); err != nil {
		return err
	}
	now := s.Now().UTC()
	_, err := tx.Exec(ctx, `
		UPDATE idempotency_keys
		SET status = 'completed',
		    response_status = $5,
		    response_content_type = $6,
		    response_body = $7,
		    updated_at = $8
		WHERE organization_id = $1 AND actor_id = $2 AND operation = $3 AND idempotency_key = $4
	`, scope.OrganizationID, scope.ActorID, scope.Operation, scope.Key,
		resp.StatusCode, resp.ContentType, resp.Body, now)
	return err
}

// DeleteExpired removes expired idempotency records in a bounded batch.
func (s *Store) DeleteExpired(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE expires_at <= $1`, now.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
