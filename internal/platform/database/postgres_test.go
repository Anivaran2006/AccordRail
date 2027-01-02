package database

import (
	"strings"
	"testing"
	"time"
)

func TestBuildPoolConfigAppliesOptionsWithoutOverwritingDSNParams(t *testing.T) {
	dsn := "postgres://user:secret-password@localhost:5432/accordrail?sslmode=disable&statement_timeout=9000"
	opts := Options{
		MaxConns:                        20,
		MinConns:                        4,
		MaxConnLifetime:                 45 * time.Minute,
		MaxConnIdleTime:                 8 * time.Minute,
		ConnectTimeout:                  3 * time.Second,
		StatementTimeout:                2 * time.Second,
		LockTimeout:                     1500 * time.Millisecond,
		IdleInTransactionSessionTimeout: 12 * time.Second,
	}

	cfg, err := buildPoolConfig(dsn, opts)
	if err != nil {
		t.Fatalf("buildPoolConfig() error = %v", err)
	}
	if cfg.MaxConns != 20 || cfg.MinConns != 4 {
		t.Fatalf("pool bounds = %d/%d, want 20/4", cfg.MaxConns, cfg.MinConns)
	}
	if cfg.MaxConnLifetime != 45*time.Minute || cfg.MaxConnIdleTime != 8*time.Minute {
		t.Fatalf("pool lifetimes = %v/%v, want 45m/8m", cfg.MaxConnLifetime, cfg.MaxConnIdleTime)
	}
	if cfg.ConnConfig.ConnectTimeout != 3*time.Second {
		t.Fatalf("ConnectTimeout = %v, want 3s", cfg.ConnConfig.ConnectTimeout)
	}
	if got := cfg.ConnConfig.RuntimeParams["statement_timeout"]; got != "9000" {
		t.Fatalf("statement_timeout = %q, want DSN value 9000 preserved", got)
	}
	if got := cfg.ConnConfig.RuntimeParams["lock_timeout"]; got != "1500ms" {
		t.Fatalf("lock_timeout = %q, want 1500ms", got)
	}
	if got := cfg.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"]; got != "12000ms" {
		t.Fatalf("idle_in_transaction_session_timeout = %q, want 12000ms", got)
	}
}

func TestBuildPoolConfigDefaultIdleTime(t *testing.T) {
	cfg, err := buildPoolConfig("postgres://user:pass@localhost:5432/accordrail?sslmode=disable", Options{})
	if err != nil {
		t.Fatalf("buildPoolConfig() error = %v", err)
	}
	if cfg.MaxConnIdleTime != defaultMaxConnIdleTime {
		t.Fatalf("MaxConnIdleTime = %v, want %v", cfg.MaxConnIdleTime, defaultMaxConnIdleTime)
	}
}

func TestBuildPoolConfigRedactsPasswordOnInvalidDSN(t *testing.T) {
	_, err := buildPoolConfig("postgres://user:super-secret-value@bad host:5432/db", Options{})
	if err == nil {
		t.Fatal("buildPoolConfig() error = nil, want error for invalid DSN")
	}
	if strings.Contains(err.Error(), "super-secret-value") {
		t.Fatalf("buildPoolConfig() error leaked password: %v", err)
	}
}
