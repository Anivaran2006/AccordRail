package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestNewLogLevels(t *testing.T) {
	tests := []struct {
		level string
		wantDebug, wantInfo, wantWarn, wantErrors bool
	}{
		{"debug", true, true, true, true},
		{"info", false, true, true, true},
		{"warn", false, false, true, true},
		{"error", false, false, false, true},
		{"unknown", false, true, true, true},
	}
	ctx := context.Background()
	for _, tc := range tests {
		t.Run(tc.level, func(t *testing.T) {
			logger := New(tc.level)
			if got := logger.Enabled(ctx, slog.LevelDebug); got != tc.wantDebug { t.Fatalf("debug enabled = %v, want %v", got, tc.wantDebug) }
			if got := logger.Enabled(ctx, slog.LevelInfo); got != tc.wantInfo { t.Fatalf("info enabled = %v, want %v", got, tc.wantInfo) }
			if got := logger.Enabled(ctx, slog.LevelWarn); got != tc.wantWarn { t.Fatalf("warn enabled = %v, want %v", got, tc.wantWarn) }
			if got := logger.Enabled(ctx, slog.LevelError); got != tc.wantErrors { t.Fatalf("error enabled = %v, want %v", got, tc.wantErrors) }
		})
	}
}

func TestRedactSensitiveAttributesAndStrings(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{ReplaceAttr: redactAttr}))
	logger.Info("event",
		slog.String("PaSsWoRd", "hunter2"),
		slog.String("event_id", "evt-123"),
		slog.String("database_url", "postgres://user:pass@db.local/app"),
		slog.Group("nested", slog.String("API_Key", "abc123"), slog.String("worker_id", "worker-7")),
		slog.String("detail", "request Bearer abc.def and https://alice:secret@example.test/path"),
	)
	var got map[string]any
	if err := json.Unmarshal(output.Bytes(), &got); err != nil { t.Fatal(err) }
	raw := string(output.Bytes())
	for _, secret := range []string{"hunter2", "abc123", "alice:secret", "Bearer abc.def", "user:pass"} {
		if strings.Contains(raw, secret) { t.Errorf("log output leaked %q: %s", secret, raw) }
	}
	for _, benign := range []string{"evt-123", "worker-7", "[REDACTED]"} {
		if !strings.Contains(raw, benign) { t.Errorf("log output missing %q: %s", benign, raw) }
	}
}

func TestSanitizeString(t *testing.T) {
	got := SanitizeString("dsn=postgres://u:p@db password=abc Bearer xyz.123")
	for _, secret := range []string{"u:p", "password=abc", "Bearer xyz.123"} {
		if strings.Contains(got, secret) { t.Errorf("SanitizeString leaked %q in %q", secret, got) }
	}
}
