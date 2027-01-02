package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultMaxConnIdleTime = 5 * time.Minute

// Options tunes PostgreSQL connection pooling and session-level timeout parameters.
// Zero values preserve existing pool/server defaults.
type Options struct {
	MaxConns                        int32
	MinConns                        int32
	MaxConnLifetime                 time.Duration
	MaxConnIdleTime                 time.Duration
	ConnectTimeout                  time.Duration
	StatementTimeout                time.Duration
	LockTimeout                     time.Duration
	IdleInTransactionSessionTimeout time.Duration
}

// Open creates and verifies a PostgreSQL connection pool with default options.
func Open(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	return OpenWithOptions(ctx, databaseURL, Options{})
}

// OpenWithOptions creates and verifies a PostgreSQL connection pool using the supplied options.
func OpenWithOptions(ctx context.Context, databaseURL string, opts Options) (*pgxpool.Pool, error) {
	cfg, err := buildPoolConfig(databaseURL, opts)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to database: %w", err)
	}
	return pool, nil
}

func buildPoolConfig(databaseURL string, opts Options) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		// Do not wrap the raw parser error because it may echo parts of DATABASE_URL.
		return nil, errors.New("parse database configuration: invalid DATABASE_URL")
	}

	if opts.MaxConns > 0 {
		cfg.MaxConns = opts.MaxConns
	}
	if opts.MinConns > 0 {
		cfg.MinConns = opts.MinConns
	}
	if opts.MaxConnLifetime > 0 {
		cfg.MaxConnLifetime = opts.MaxConnLifetime
	}
	if opts.MaxConnIdleTime > 0 {
		cfg.MaxConnIdleTime = opts.MaxConnIdleTime
	} else {
		cfg.MaxConnIdleTime = defaultMaxConnIdleTime
	}
	if opts.ConnectTimeout > 0 {
		cfg.ConnConfig.ConnectTimeout = opts.ConnectTimeout
	}

	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	setRuntimeTimeoutIfUnset(cfg.ConnConfig.RuntimeParams, "statement_timeout", opts.StatementTimeout)
	setRuntimeTimeoutIfUnset(cfg.ConnConfig.RuntimeParams, "lock_timeout", opts.LockTimeout)
	setRuntimeTimeoutIfUnset(cfg.ConnConfig.RuntimeParams, "idle_in_transaction_session_timeout", opts.IdleInTransactionSessionTimeout)

	return cfg, nil
}

func setRuntimeTimeoutIfUnset(params map[string]string, key string, d time.Duration) {
	if d <= 0 {
		return
	}
	if _, exists := params[key]; exists {
		return
	}
	params[key] = fmt.Sprintf("%dms", d.Milliseconds())
}
