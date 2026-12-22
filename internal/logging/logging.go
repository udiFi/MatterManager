// Package logging provides leveled logging with an in-memory ring buffer that
// the web UI can stream via SSE.
package logging

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

type Level int

const (
	LevelError Level = iota
	LevelWarn
	LevelInfo
	LevelDebug
)

func ParseLevel(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "error":
		return LevelError
	case "warn", "warning":
		return LevelWarn
	case "debug":
		return LevelDebug
	default:
		return LevelInfo
	}
}

func (l Level) String() string {
	switch l {
	case LevelError:
		return "ERROR"
	case LevelWarn:
		return "WARN"
	case LevelDebug:
		return "DEBUG"
	default:
		return "INFO"
	}
}

type Entry struct {
	TS      time.Time `json:"ts"`
	Level   string    `json:"level"`
	Scope   string    `json:"scope"`
	Message string    `json:"message"`
}

type Sink struct {
	mu    sync.RWMutex
	level Level
	ring  []Entry
	max   int
	subs  map[int]chan Entry
	next  int
}

func NewSink(level Level) *Sink {
	return &Sink{level: level, max: 500, subs: map[int]chan Entry{}}
}

func (s *Sink) SetLevel(level Level) {
	s.mu.Lock()
	s.level = level
	s.mu.Unlock()
}

func (s *Sink) Level() Level {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.level
}

func (s *Sink) write(level Level, scope, msg string) {
	if level > s.Level() {
		return
	}
	entry := Entry{TS: time.Now(), Level: level.String(), Scope: scope, Message: msg}
	line := fmt.Sprintf("%s %-5s [%s] %s", entry.TS.Format("2006-01-02T15:04:05.000Z07:00"), entry.Level, scope, msg)
	if level == LevelError {
		fmt.Fprintln(os.Stderr, line)
	} else {
		fmt.Fprintln(os.Stdout, line)
	}

	s.mu.Lock()
	s.ring = append(s.ring, entry)
	if len(s.ring) > s.max {
		s.ring = s.ring[len(s.ring)-s.max:]
	}
	for _, ch := range s.subs {
		select {
		case ch <- entry:
		default:
		}
	}
	s.mu.Unlock()
}

// Recent returns the last n entries (newest last).
func (s *Sink) Recent(n int) []Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if n <= 0 || n > len(s.ring) {
		n = len(s.ring)
	}
	out := make([]Entry, n)
	copy(out, s.ring[len(s.ring)-n:])
	return out
}

func (s *Sink) Subscribe() (<-chan Entry, func()) {
	s.mu.Lock()
	id := s.next
	s.next++
	ch := make(chan Entry, 64)
	s.subs[id] = ch
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		if existing, ok := s.subs[id]; ok {
			delete(s.subs, id)
			close(existing)
		}
		s.mu.Unlock()
	}
}

type Logger struct {
	sink  *Sink
	scope string
}

func New(sink *Sink, scope string) *Logger { return &Logger{sink: sink, scope: scope} }

func (l *Logger) With(scope string) *Logger {
	return &Logger{sink: l.sink, scope: l.scope + ":" + scope}
}

func (l *Logger) Errorf(format string, args ...any) {
	l.sink.write(LevelError, l.scope, fmt.Sprintf(format, args...))
}
func (l *Logger) Warnf(format string, args ...any) {
	l.sink.write(LevelWarn, l.scope, fmt.Sprintf(format, args...))
}
func (l *Logger) Infof(format string, args ...any) {
	l.sink.write(LevelInfo, l.scope, fmt.Sprintf(format, args...))
}
func (l *Logger) Debugf(format string, args ...any) {
	l.sink.write(LevelDebug, l.scope, fmt.Sprintf(format, args...))
}
