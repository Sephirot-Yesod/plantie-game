package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestLogLinesCarryTheNamesTheCollectorReads(t *testing.T) {
	line := func(googleCloud bool, write func(*slog.Logger)) map[string]any {
		var buf bytes.Buffer
		write(newLogger(&buf, slog.LevelDebug, googleCloud))
		var out map[string]any
		if err := json.Unmarshal(buf.Bytes(), &out); err != nil {
			t.Fatalf("not one JSON object per line: %q", buf.String())
		}
		return out
	}
	// Locally: slog's own names.
	local := line(false, func(l *slog.Logger) { l.Warn("careful", "device", "Plantiemoji-000042") })
	if local["level"] != "WARN" || local["msg"] != "careful" || local["device"] != "Plantiemoji-000042" {
		t.Errorf("local line = %v", local)
	}
	// On Google Cloud: severity and message, with the severity names used there.
	for level, want := range map[slog.Level]string{slog.LevelDebug: "DEBUG", slog.LevelInfo: "INFO", slog.LevelWarn: "WARNING", slog.LevelError: "ERROR"} {
		cloud := line(true, func(l *slog.Logger) {
			l.Log(t.Context(), level, "something happened", "level", "an attribute of that name")
		})
		if cloud["severity"] != want || cloud["message"] != "something happened" || cloud["msg"] != nil ||
			cloud["level"] != "an attribute of that name" {
			t.Errorf("%s on Google Cloud = %v", level, cloud)
		}
	}
	// Attributes inside a group keep their names.
	grouped := line(true, func(l *slog.Logger) { l.WithGroup("request").Info("done", "msg", "inner") })
	if inner, _ := grouped["request"].(map[string]any); inner["msg"] != "inner" {
		t.Errorf("grouped attributes were renamed: %v", grouped)
	}
}
