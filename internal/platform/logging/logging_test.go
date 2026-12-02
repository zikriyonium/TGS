package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/zikriyonium/TGS/internal/platform/apperr"
)

func newLogger(t *testing.T, level string) (*slog.Logger, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	l, err := New(&buf, level, "json", "tgs-test")
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return l, &buf
}

func decode(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("log line is not valid JSON: %q: %v", buf.String(), err)
	}
	return m
}

func TestJSONOutputIncludesServiceAndFields(t *testing.T) {
	l, buf := newLogger(t, "info")
	l.Info("hello", "k", "v")

	m := decode(t, buf)
	if m["msg"] != "hello" || m["service"] != "tgs-test" || m["k"] != "v" || m["level"] != "INFO" {
		t.Fatalf("unexpected log record: %v", m)
	}
}

func TestLevelFiltering(t *testing.T) {
	l, buf := newLogger(t, "warn")
	l.Info("dropped")
	if buf.Len() != 0 {
		t.Fatalf("info record should be filtered at warn level, got %q", buf.String())
	}
	l.Warn("kept")
	if buf.Len() == 0 {
		t.Fatal("warn record should be written at warn level")
	}
}

func TestRequestIDFromContext(t *testing.T) {
	l, buf := newLogger(t, "info")

	l.InfoContext(WithRequestID(context.Background(), "req-1"), "with id")
	if m := decode(t, buf); m["request_id"] != "req-1" {
		t.Fatalf("request_id = %v, want req-1", m["request_id"])
	}

	buf.Reset()
	l.InfoContext(context.Background(), "without id")
	if m := decode(t, buf); m["request_id"] != nil {
		t.Fatalf("request_id should be absent, got %v", m["request_id"])
	}
}

func TestRedaction(t *testing.T) {
	l, buf := newLogger(t, "info")
	l.Info("login", "password", "hunter2", "Token", "tok-123", "user", "ops")

	out := buf.String()
	if strings.Contains(out, "hunter2") || strings.Contains(out, "tok-123") {
		t.Fatalf("sensitive value leaked into log: %s", out)
	}
	m := decode(t, buf)
	if m["password"] != "[REDACTED]" || m["Token"] != "[REDACTED]" || m["user"] != "ops" {
		t.Fatalf("unexpected redaction result: %v", m)
	}
}

func TestInvalidLevelAndFormat(t *testing.T) {
	var buf bytes.Buffer

	if _, err := New(&buf, "loud", "json", "svc"); err == nil || apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("invalid level error = %v", err)
	}
	if _, err := New(&buf, "info", "xml", "svc"); err == nil || apperr.KindOf(err) != apperr.KindInvalid {
		t.Fatalf("invalid format error = %v", err)
	}
}

func TestParseLevel(t *testing.T) {
	tests := []struct {
		in   string
		want slog.Level
	}{
		{"debug", slog.LevelDebug},
		{"INFO", slog.LevelInfo},
		{" warn ", slog.LevelWarn},
		{"error", slog.LevelError},
	}
	for _, tt := range tests {
		got, err := ParseLevel(tt.in)
		if err != nil || got != tt.want {
			t.Errorf("ParseLevel(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
		}
	}
}
