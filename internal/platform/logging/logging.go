package logging

import (
	"io"
	"log/slog"
	"os"
)

// New creates a JSON logger with secret redaction writing to stdout.
func New(level string) *slog.Logger {
	return NewWithWriter(os.Stdout, level)
}

// NewWithWriter creates a JSON logger with secret redaction writing to w.
func NewWithWriter(w io.Writer, level string) *slog.Logger {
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
	opts := &slog.HandlerOptions{
		Level:       value,
		ReplaceAttr: redactAttr,
	}
	return slog.New(slog.NewJSONHandler(w, opts))
}
