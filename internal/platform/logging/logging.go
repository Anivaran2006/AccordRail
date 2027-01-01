package logging

import (
	"log/slog"
	"os"
	"regexp"
	"strings"
)

var (
	urlCredentialsPattern = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s/@:]+:[^\s/@]+@`)
	secretKVPattern = regexp.MustCompile(`(?i)\b(password|passwd|secret|token|api[_-]?key|apikey|authorization|cookie|set-cookie|database[_-]?url|dsn|s3_secret_access_key|access_token|refresh_token|client_secret)\s*[:=]\s*("[^"]*"|'[^']*'|[^\s,;]+)`)
	bearerPattern = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)
)

// SanitizeString redacts credentials and common secret values embedded in text.
func SanitizeString(value string) string {
	value = urlCredentialsPattern.ReplaceAllString(value, "$1[REDACTED]@")
	value = secretKVPattern.ReplaceAllString(value, "$1=[REDACTED]")
	return bearerPattern.ReplaceAllString(value, "Bearer [REDACTED]")
}

func sensitiveKey(key string) bool {
	normalized := strings.NewReplacer("_", "", "-", "", ".", "").Replace(strings.ToLower(key))
	switch normalized {
	case "password", "passwd", "secret", "token", "apikey", "authorization",
		"cookie", "setcookie", "databaseurl", "dsn", "s3secretaccesskey",
		"accesstoken", "refreshtoken", "clientsecret":
		return true
	default:
		return false
	}
}

func redactAttr(_ []string, attr slog.Attr) slog.Attr {
	if sensitiveKey(attr.Key) {
		return slog.String(attr.Key, "[REDACTED]")
	}
	if attr.Value.Kind() == slog.KindGroup {
		group := attr.Value.Group()
		for i := range group {
			group[i] = redactAttr(nil, group[i])
		}
		attr.Value = slog.GroupValue(group...)
		return attr
	}
	if attr.Value.Kind() == slog.KindString {
		attr.Value = slog.StringValue(SanitizeString(attr.Value.String()))
	}
	return attr
}

// New creates a JSON logger with a validated level and centralized secret redaction.
func New(level string) *slog.Logger {
	var value slog.Level
	switch level {
	case "debug":
		value = slog.LevelDebug
	case "warn":
		value = slog.LevelWarn
	case "error":
		value = slog.LevelError
	default:
		value = slog.LevelInfo
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: value,
		ReplaceAttr: redactAttr,
	}))
}
