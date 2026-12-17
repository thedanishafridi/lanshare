package config

import (
	"io"
	"log/slog"
	"os"
)

// NewLogger constructs a structured slog.Logger writing to os.Stderr with pid
// and ppid attached to every log record (keeping os.Stdout clean for worker IPC).
func NewLogger(level slog.Leveler) *slog.Logger {
	return NewLoggerWithWriter(os.Stderr, level)
}

// NewLoggerWithWriter constructs a structured slog.Logger writing to w with pid
// and ppid attached to every log record.
func NewLoggerWithWriter(w io.Writer, level slog.Leveler) *slog.Logger {
	if w == nil {
		w = os.Stderr
	}
	if level == nil {
		level = slog.LevelInfo
	}
	handler := slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: level,
	})
	return slog.New(handler).With(
		slog.Int("pid", os.Getpid()),
		slog.Int("ppid", os.Getppid()),
	)
}
