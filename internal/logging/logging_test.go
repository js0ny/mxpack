package logging

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLoggerLevelsAndFormat(t *testing.T) {
	fixed := time.Date(2026, 12, 12, 23, 30, 0, 0, time.UTC)

	var buf bytes.Buffer
	l, err := New(Options{Stderr: &buf, Now: func() time.Time { return fixed }})
	if err != nil {
		t.Fatalf("New() unexpected error: %v", err)
	}

	l.Debug("sync.plan", "debug msg")
	l.Info("sync.plan", "info msg")
	l.Warn("matrix.client", "rate limited: %dms", 2000)
	l.Error("matrix.client", "failed")

	got := buf.String()
	wantLines := []string{
		"2026-12-12T23:30:00Z [WARN] matrix.client rate limited: 2000ms",
		"2026-12-12T23:30:00Z [ERROR] matrix.client failed",
	}
	if got != strings.Join(wantLines, "\n")+"\n" {
		t.Fatalf("unexpected log output:\ngot:\n%s\nwant:\n%s", got, strings.Join(wantLines, "\n")+"\n")
	}
}

func TestLoggerVerbosityAndQuiet(t *testing.T) {
	fixed := time.Date(2026, 12, 12, 23, 30, 0, 0, time.UTC)

	// -vv enables DEBUG
	var buf bytes.Buffer
	l, err := New(Options{Verbose: 2, Stderr: &buf, Now: func() time.Time { return fixed }})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	l.Debug("cli", "hello")
	if !strings.Contains(buf.String(), "[DEBUG] cli hello") {
		t.Fatalf("expected debug message, got %q", buf.String())
	}

	// -qq suppresses everything
	buf.Reset()
	l, err = New(Options{Quiet: 2, Stderr: &buf, Now: func() time.Time { return fixed }})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !l.SuppressAll() {
		t.Fatalf("expected SuppressAll() to be true")
	}
	l.Error("cli", "hidden")
	if buf.Len() != 0 {
		t.Fatalf("expected empty stderr on -qq, got %q", buf.String())
	}

	// -v + -q conflict
	l, err = New(Options{Verbose: 1, Quiet: 1, Stderr: &buf})
	if !errors.Is(err, ErrConflictingVerbosity) {
		t.Fatalf("expected ErrConflictingVerbosity, got %v", err)
	}
	if l.SuppressAll() {
		t.Fatalf("expected SuppressAll() false when quiet=1")
	}

	// -v + -qq conflict with suppression
	l, err = New(Options{Verbose: 1, Quiet: 2, Stderr: &buf})
	if !errors.Is(err, ErrConflictingVerbosity) {
		t.Fatalf("expected ErrConflictingVerbosity, got %v", err)
	}
	if !l.SuppressAll() {
		t.Fatalf("expected SuppressAll() true when quiet=2")
	}
}
