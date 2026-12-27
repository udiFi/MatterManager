// Package state implements the flat topic/value store shared by collectors,
// filters, the web UI and the Matter bridge.
package state

import (
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

const historyLimit = 240

// nowMillis is the clock used for timestamps; tests replace it with a
// deterministic counter.
var nowMillis = func() int64 { return time.Now().UnixMilli() }

type Entry struct {
	Value  any    `json:"value"`
	TS     int64  `json:"ts"`
	Source string `json:"source,omitempty"`
}

type Sample struct {
	TS    int64   `json:"ts"`
	Value float64 `json:"value"`
}

type Change struct {
	Topic  string `json:"topic"`
	Value  any    `json:"value"`
	Prev   any    `json:"prev,omitempty"`
	TS     int64  `json:"ts"`
	Source string `json:"source,omitempty"`
}

type Store struct {
	mu        sync.RWMutex
	compactMu sync.Mutex
	values    map[string]Entry
	history   map[string][]Sample
	subs      map[int]chan Change
	nextID    int
	updated   int64
	limit     int
	maxAge    time.Duration
	persist   *persister
}

func New() *Store {
	return newStore(historyLimit, 0)
}

func newStore(limit int, maxAge time.Duration) *Store {
	if limit <= 0 {
		limit = historyLimit
	}
	return &Store{
		values:  map[string]Entry{},
		history: map[string][]Sample{},
		subs:    map[int]chan Change{},
		limit:   limit,
		maxAge:  maxAge,
	}
}

// Match reports whether a topic matches a dot-separated pattern where "*"
// matches one segment and "**" matches the rest.
func Match(pattern, topic string) bool {
	if pattern == "*" || pattern == "**" {
		return true
	}
	if !strings.Contains(pattern, "*") {
		return pattern == topic
	}
	p := strings.Split(pattern, ".")
	t := strings.Split(topic, ".")
	i := 0
	for j := 0; j < len(t); j++ {
		if i >= len(p) {
			return false
		}
		if p[i] == "**" {
			return true
		}
		if p[i] != "*" && p[i] != t[j] {
			return false
		}
		i++
	}
	return i == len(p)
}

// Set stores a value; returns true when the value actually changed.
func (s *Store) Set(topic string, value any, source string) bool {
	now := nowMillis()

	s.mu.RLock()
	prev, existed := s.values[topic]
	s.mu.RUnlock()
	if existed && reflect.DeepEqual(prev.Value, value) {
		return false
	}

	entry := Entry{Value: value, TS: now, Source: source}
	f, numeric := toFloat(value)
	needCompact := false
	s.mu.Lock()
	s.values[topic] = entry
	s.updated = now
	if numeric {
		series := append(s.history[topic], Sample{TS: now, Value: f})
		s.history[topic] = s.trimSeriesLocked(series, now)
	}
	change := Change{Topic: topic, Value: value, Prev: prev.Value, TS: now, Source: source}
	for _, ch := range s.subs {
		select {
		case ch <- change:
		default:
		}
	}
	if s.persist != nil {
		// Append under the store lock so the on-disk order matches the
		// in-memory order of concurrent writers.
		if line, err := marshalRecord(historyRecord{TS: now, Topic: topic, Value: value, Source: source, Sample: numeric}); err == nil {
			if compact, err := s.persist.append(line); err == nil && compact {
				needCompact = true
			}
		}
	}
	s.mu.Unlock()
	if needCompact {
		s.compact()
	}
	return true
}

// trimSeriesLocked drops samples older than maxAge and keeps at most limit
// samples. Callers must hold s.mu for writing or reading.
func (s *Store) trimSeriesLocked(series []Sample, now int64) []Sample {
	trimmed := false
	if s.maxAge > 0 && len(series) > 0 {
		cutoff := now - s.maxAge.Milliseconds()
		drop := 0
		for drop < len(series) && series[drop].TS < cutoff {
			drop++
		}
		if drop > 0 {
			series = series[drop:]
			trimmed = true
		}
	}
	if len(series) > s.limit {
		series = series[len(series)-s.limit:]
		trimmed = true
	}
	if trimmed {
		out := make([]Sample, len(series))
		copy(out, series)
		return out
	}
	return series
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	case bool:
		if n {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func (s *Store) Get(topic string) (any, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.values[topic]
	return e.Value, ok
}

func (s *Store) Entry(topic string) (Entry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.values[topic]
	return e, ok
}

func (s *Store) Snapshot() map[string]Entry {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]Entry, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out
}

func (s *Store) Topics(pattern string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.values))
	for k := range s.values {
		if Match(pattern, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (s *Store) Series(topic string) []Sample {
	s.mu.RLock()
	defer s.mu.RUnlock()
	series := s.history[topic]
	out := make([]Sample, len(series))
	copy(out, series)
	return out
}

func (s *Store) UpdatedAt() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.updated
}

func (s *Store) Subscribe(buffer int) (<-chan Change, func()) {
	if buffer <= 0 {
		buffer = 512
	}
	s.mu.Lock()
	id := s.nextID
	s.nextID++
	ch := make(chan Change, buffer)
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
