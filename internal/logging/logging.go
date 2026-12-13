package logging

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

// Level represents the logging threshold.
type Level int

const (
	LevelDebug Level = iota
	LevelInfo
	LevelWarn
	LevelError
	LevelSilent
)

func (l Level) String() string {
	switch l {
	case LevelDebug:
		return "DEBUG"
	case LevelInfo:
		return "INFO"
	case LevelWarn:
		return "WARN"
	case LevelError:
		return "ERROR"
	default:
		return "SILENT"
	}
}

// ErrConflictingVerbosity is returned when both --verbose and --quiet are specified.
var ErrConflictingVerbosity = errors.New("--verbose and --quiet cannot be used together")

// Options configures CLI verbosity and output suppression.
type Options struct {
	Verbose int
	Quiet   int
	Stderr  io.Writer
	Now     func() time.Time
}

// Logger writes formatted logs to stderr using:
// ISODATE [LEVEL] submodule MSG
type Logger struct {
	mu           sync.Mutex
	level        Level
	suppressAll  bool
	w            io.Writer
	now          func() time.Time
}

// New constructs a Logger from CLI verbosity counters.
// Default level is WARN. -v -> INFO, -vv -> DEBUG, -q -> ERROR, -qq -> suppress all.
func New(opts Options) (*Logger, error) {
	w := opts.Stderr
	if w == nil {
		w = io.Discard
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	suppressAll := opts.Quiet >= 2
	if opts.Verbose > 0 && opts.Quiet > 0 {
		l := &Logger{
			level:       LevelSilent,
			suppressAll: suppressAll,
			w:           io.Discard,
			now:         now,
		}
		return l, ErrConflictingVerbosity
	}

	level := LevelWarn
	switch {
	case opts.Quiet >= 2:
		level = LevelSilent
	case opts.Quiet == 1:
		level = LevelError
	case opts.Verbose >= 2:
		level = LevelDebug
	case opts.Verbose == 1:
		level = LevelInfo
	}

	if suppressAll {
		w = io.Discard
	}

	return &Logger{
		level:       level,
		suppressAll: suppressAll,
		w:           w,
		now:         now,
	}, nil
}

// SuppressAll reports whether stdout and stderr should both be suppressed (-qq).
func (l *Logger) SuppressAll() bool {
	if l == nil {
		return false
	}
	return l.suppressAll
}

// Level returns the active logging threshold.
func (l *Logger) Level() Level {
	if l == nil {
		return LevelSilent
	}
	return l.level
}

func (l *Logger) logf(level Level, submodule, format string, args ...any) {
	if l == nil || l.suppressAll || level < l.level {
		return
	}
	msg := fmt.Sprintf(format, args...)
	ts := l.now().Format(time.RFC3339)

	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = fmt.Fprintf(l.w, "%s [%s] %s %s\n", ts, level.String(), submodule, msg)
}

func (l *Logger) Debug(submodule, format string, args ...any) {
	l.logf(LevelDebug, submodule, format, args...)
}

func (l *Logger) Info(submodule, format string, args ...any) {
	l.logf(LevelInfo, submodule, format, args...)
}

func (l *Logger) Warn(submodule, format string, args ...any) {
	l.logf(LevelWarn, submodule, format, args...)
}

func (l *Logger) Error(submodule, format string, args ...any) {
	l.logf(LevelError, submodule, format, args...)
}
