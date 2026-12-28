package main

import (
	"log/slog"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

func TestNewLoggerFormats(t *testing.T) {
	for _, format := range []string{"", "text", "json", " JSON "} {
		logger, err := newLogger(format, slog.LevelInfo)
		if err != nil {
			t.Fatalf("newLogger(%q): %v", format, err)
		}
		if logger == nil {
			t.Fatalf("newLogger(%q) returned nil", format)
		}
	}
	if _, err := newLogger("xml", slog.LevelInfo); err == nil {
		t.Fatal("newLogger accepted an invalid format")
	}
}

func TestNormalizeLogFormatSharedWithConfig(t *testing.T) {
	got, err := config.NormalizeLogFormat("json")
	if err != nil || got != "json" {
		t.Fatalf("NormalizeLogFormat(json) = %q, %v", got, err)
	}
}
