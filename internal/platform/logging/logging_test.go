package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNewLogLevels(t *testing.T) {
	tests := []struct {
		level      string
		wantDebug  bool
		wantInfo   bool
		wantWarn   bool
		wantErrors bool
	}{
		{level: "debug", wantDebug: true, wantInfo: true, wantWarn: true, wantErrors: true},
		{level: "info", wantDebug: false, wantInfo: true, wantWarn: true, wantErrors: true},
		{level: "warn", wantDebug: false, wantInfo: false, wantWarn: true, wantErrors: true},
		{level: "error", wantDebug: false, wantInfo: false, wantWarn: false, wantErrors: true},
		{level: "unknown", wantDebug: false, wantInfo: true, wantWarn: true, wantErrors: true},
	}

	ctx := context.Background()
	for _, tc := range tests {
		t.Run(tc.level, func(t *testing.T) {
			logger := New(tc.level)
			if got := logger.Enabled(ctx, slog.LevelDebug); got != tc.wantDebug {
				t.Fatalf("debug enabled = %v, want %v", got, tc.wantDebug)
			}
			if got := logger.Enabled(ctx, slog.LevelInfo); got != tc.wantInfo {
				t.Fatalf("info enabled = %v, want %v", got, tc.wantInfo)
			}
			if got := logger.Enabled(ctx, slog.LevelWarn); got != tc.wantWarn {
				t.Fatalf("warn enabled = %v, want %v", got, tc.wantWarn)
			}
			if got := logger.Enabled(ctx, slog.LevelError); got != tc.wantErrors {
				t.Fatalf("error enabled = %v, want %v", got, tc.wantErrors)
			}
		})
	}
}

func TestLoggerRedactsSecretsAndNestedGroups(t *testing.T) {
	var buf bytes.Buffer
	logger := NewWithWriter(&buf, "info")

	logger.Info("connect postgres://admin:dbpass@db.internal:5432/app",
		"password", "p1",
		"passwd", "p2",
		"secret", "s1",
		"token", "t1",
		"api_key", "ak1",
		"apikey", "ak2",
		"Authorization", "Bearer eyJhbGciOiJIUzI1NiJ9.secret",
		"Cookie", "sid=cookie-val",
		"Set-Cookie", "sid=set-cookie-val",
		"database_url", "postgres://u:pw@host/db",
		"dsn", "postgres://u2:pw2@host/db",
		"s3_secret_access_key", "minio-super-secret",
		"access_token", "at_123",
		"refresh_token", "rt_456",
		"event_id", "evt_001",
		"status", "processed",
		"duration_ms", 17,
		"worker_id", "w-1",
		"environment", "development",
		"token_count", 42,
		"err", errors.New("upstream failed: Basic dXNlcjpwYXNz\napi_key=k_secret\ns3_secret_access_key=minio_inline_secret"),
		slog.Group("outer",
			"client_secret", "cs_999",
			slog.Group("inner",
				"S3-Secret-Access-Key", "nested-minio-secret",
				"API.Key", "nested-api-key",
				"worker.id", "worker-7",
				"note", "token=abc123\nline2",
			),
		),
	)

	raw := buf.String()
	for _, secret := range []string{
		"dbpass", "p1", "p2", "s1", "t1", "ak1", "ak2",
		"eyJhbGciOiJIUzI1NiJ9", "cookie-val", "set-cookie-val",
		"pw@host", "pw2@host", "minio-super-secret", "at_123", "rt_456",
		"dXNlcjpwYXNz", "k_secret", "minio_inline_secret",
		"cs_999", "nested-minio-secret", "abc123",
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("log output leaked secret %q: %s", secret, raw)
		}
	}

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("decode JSON log entry: %v\nraw: %s", err, raw)
	}
	for _, key := range []string{
		"password", "passwd", "secret", "token", "api_key", "apikey",
		"Authorization", "Cookie", "Set-Cookie", "database_url", "dsn",
		"s3_secret_access_key", "access_token", "refresh_token",
	} {
		if got := entry[key]; got != Redacted {
			t.Fatalf("%s = %v, want %s", key, got, Redacted)
		}
	}
	// Non-sensitive operational fields must stay completely unmodified.
	if got := entry["event_id"]; got != "evt_001" {
		t.Fatalf("event_id = %v, want evt_001", got)
	}
	if got := entry["status"]; got != "processed" {
		t.Fatalf("status = %v, want processed", got)
	}
	if got := entry["duration_ms"]; got != float64(17) {
		t.Fatalf("duration_ms = %v, want 17", got)
	}
	if got := entry["worker_id"]; got != "w-1" {
		t.Fatalf("worker_id = %v, want w-1", got)
	}
	if got := entry["environment"]; got != "development" {
		t.Fatalf("environment = %v, want development", got)
	}
	if got := entry["token_count"]; got != float64(42) {
		t.Fatalf("token_count = %v, want 42 (non-secret lookalike must not be redacted)", got)
	}
	if errStr, ok := entry["err"].(string); !ok || strings.ContainsAny(errStr, "\n\r") {
		t.Fatalf("err = %#v, want single-line redacted string", entry["err"])
	}
	outerGroup, ok := entry["outer"].(map[string]any)
	if !ok {
		t.Fatalf("outer group missing or wrong type: %#v", entry["outer"])
	}
	if outerGroup["client_secret"] != Redacted {
		t.Fatalf("outer.client_secret = %v, want %s", outerGroup["client_secret"], Redacted)
	}
	innerGroup, ok := outerGroup["inner"].(map[string]any)
	if !ok {
		t.Fatalf("outer.inner group missing or wrong type: %#v", outerGroup["inner"])
	}
	if innerGroup["S3-Secret-Access-Key"] != Redacted {
		t.Fatalf("outer.inner.S3-Secret-Access-Key = %v, want %s", innerGroup["S3-Secret-Access-Key"], Redacted)
	}
	if innerGroup["API.Key"] != Redacted || innerGroup["worker.id"] != "worker-7" {
		t.Fatalf("unexpected dotted attributes: %#v", innerGroup)
	}
	if note, ok := innerGroup["note"].(string); !ok || strings.ContainsAny(note, "\n\r") || !strings.Contains(note, Redacted) {
		t.Fatalf("outer.inner.note = %#v, want single-line redacted string", innerGroup["note"])
	}
}

func TestSanitizeSpacedCredentials(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`worker_id = w-1 password = "two words" API.Key : abc123 Bearer xyz.123`,
			`worker_id = w-1 password = "[REDACTED]" API.Key : [REDACTED] Bearer [REDACTED]`},
		{`{"password" : "one \"two\" three", "status": "ok"}`,
			`{"password" : "[REDACTED]", "status": "ok"}`},
		{`token='Bearer' worker.id=abc`, `token='[REDACTED]' worker.id=abc`},
		{`secret = 'unterminated value`, `secret = '[REDACTED]`},
	} {
		if got := Sanitize(tc.raw, 0); got != tc.want {
			t.Errorf("Sanitize(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestSanitizeBoundsAndUTF8(t *testing.T) {
	if got := Sanitize("   \n\t  ", 10); got != "" {
		t.Fatalf("Sanitize(whitespace) = %q, want empty", got)
	}
	// Multi-byte runes must never be split when truncating.
	input := strings.Repeat("é", 12) // 2 bytes per rune -> 24 bytes
	got := Sanitize(input, 10)
	if len(got) > 10 {
		t.Fatalf("Sanitize len = %d, want <= 10 (%q)", len(got), got)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("Sanitize produced invalid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "...") {
		t.Fatalf("Sanitize expected ellipsis suffix, got %q", got)
	}
	short := Sanitize("éé", 2)
	if len(short) > 2 || !utf8.ValidString(short) {
		t.Fatalf("Sanitize short truncate invalid: %q", short)
	}
	// Generic scheme with credentials should also be redacted.
	dsn := Sanitize("dial redis://default:s3cr3t@cache:6379/0", 0)
	if strings.Contains(dsn, "s3cr3t") || !strings.Contains(dsn, "redis://"+Redacted+"@cache:6379/0") {
		t.Fatalf("Sanitize(redis dsn) = %q", dsn)
	}
}
