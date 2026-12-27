package state

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultMaxLogBytes is the default JSONL log size that triggers
	// compaction when no explicit limit is configured.
	defaultMaxLogBytes = 2 << 20
	minMaxLogBytes     = 4 << 10
	maxSamplesCeiling  = 100000
)

// PersistOptions configures the append-only JSONL history log used by
// OpenHistory. Zero values select defaults (240 samples per topic, no age
// limit, 2 MiB log size before compaction).
type PersistOptions struct {
	Path       string
	MaxSamples int
	MaxAge     time.Duration
	MaxBytes   int64
}

// historyRecord is one line of the JSONL log. Sample records feed the numeric
// series (and the latest value); plain value records only restore the latest
// value of non-numeric topics.
type historyRecord struct {
	TS     int64  `json:"ts"`
	Topic  string `json:"topic"`
	Value  any    `json:"value"`
	Source string `json:"source,omitempty"`
	Sample bool   `json:"sample,omitempty"`
}

func marshalRecord(rec historyRecord) ([]byte, error) {
	line, err := json.Marshal(rec)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

type persister struct {
	path      string
	maxBytes  int64
	mu        sync.Mutex
	file      *os.File
	size      int64
	threshold int64
}

func newPersister(path string, maxBytes int64) *persister {
	if maxBytes <= 0 {
		maxBytes = defaultMaxLogBytes
	}
	if maxBytes < minMaxLogBytes {
		maxBytes = minMaxLogBytes
	}
	return &persister{path: path, maxBytes: maxBytes, threshold: maxBytes}
}

// append writes one complete line and reports whether the log grew past the
// current compaction threshold.
func (p *persister) append(line []byte) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file == nil {
		if err := os.MkdirAll(filepath.Dir(p.path), 0o755); err != nil {
			return false, err
		}
		f, err := os.OpenFile(p.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return false, err
		}
		p.file = f
	}
	n, err := p.file.Write(line)
	p.size += int64(n)
	if err != nil {
		return false, err
	}
	return p.size >= p.threshold, nil
}

// rewrite replaces the log with lines atomically and resets the compaction
// threshold.
func (p *persister) rewrite(lines [][]byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	dir := filepath.Dir(p.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d-%d", p.path, os.Getpid(), time.Now().UnixNano())
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	var size int64
	for _, line := range lines {
		n, err := bw.Write(line)
		size += int64(n)
		if err != nil {
			f.Close()
			os.Remove(tmp)
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if p.file != nil {
		_ = p.file.Close()
		p.file = nil
	}
	if err := os.Rename(tmp, p.path); err != nil {
		os.Remove(tmp)
		return err
	}
	_ = os.Chmod(p.path, 0o600)
	p.size = size
	p.threshold = size + p.maxBytes
	return nil
}

func (p *persister) close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.file != nil {
		err := p.file.Close()
		p.file = nil
		return err
	}
	return nil
}

// OpenHistory opens a state store backed by an append-only JSONL log at
// opts.Path. Existing history and last values are restored on start; corrupt
// lines are ignored, samples are pruned by MaxAge and MaxSamples, and the log
// is compacted once at startup.
func OpenHistory(opts PersistOptions) (*Store, error) {
	path := strings.TrimSpace(opts.Path)
	if path == "" {
		return nil, errors.New("history path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	limit := opts.MaxSamples
	if limit <= 0 {
		limit = historyLimit
	}
	if limit > maxSamplesCeiling {
		limit = maxSamplesCeiling
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}

	s := newStore(limit, opts.MaxAge)
	now := nowMillis()

	if f, err := os.Open(abs); err == nil {
		reader := bufio.NewReaderSize(f, 64*1024)
		for {
			line, readErr := reader.ReadBytes('\n')
			if len(line) > 0 {
				if rec, ok := parseRecord(line); ok {
					s.applyLoadedRecord(rec, now)
				}
			}
			if readErr != nil {
				if errors.Is(readErr, io.EOF) {
					break
				}
				f.Close()
				return nil, readErr
			}
		}
		f.Close()
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	// Sort, drop samples outside the retention window and apply the per-topic
	// sample limit after all lines have been read.
	cutoff := int64(0)
	if s.maxAge > 0 {
		cutoff = now - s.maxAge.Milliseconds()
	}
	for topic, series := range s.history {
		sort.SliceStable(series, func(i, j int) bool { return series[i].TS < series[j].TS })
		out := series[:0]
		for _, sample := range series {
			if cutoff > 0 && sample.TS < cutoff {
				continue
			}
			if n := len(out); n > 0 && out[n-1].TS == sample.TS && out[n-1].Value == sample.Value {
				continue
			}
			out = append(out, sample)
		}
		series = s.trimSeriesLocked(out, now)
		if len(series) == 0 {
			delete(s.history, topic)
		} else {
			s.history[topic] = series
		}
	}

	p := newPersister(abs, opts.MaxBytes)
	s.persist = p
	if err := s.compactErr(); err != nil {
		_ = p.close()
		return nil, err
	}
	return s, nil
}

func parseRecord(line []byte) (historyRecord, bool) {
	var rec historyRecord
	if err := json.Unmarshal(line, &rec); err != nil {
		return historyRecord{}, false
	}
	if strings.TrimSpace(rec.Topic) == "" {
		return historyRecord{}, false
	}
	return rec, true
}

func (s *Store) applyLoadedRecord(rec historyRecord, now int64) {
	if rec.TS <= 0 {
		rec.TS = now
	}
	if rec.TS > s.updated {
		s.updated = rec.TS
	}
	if cur, ok := s.values[rec.Topic]; !ok || rec.TS >= cur.TS {
		s.values[rec.Topic] = Entry{Value: rec.Value, TS: rec.TS, Source: rec.Source}
	}
	if !rec.Sample {
		return
	}
	if f, ok := toFloat(rec.Value); ok {
		s.history[rec.Topic] = append(s.history[rec.Topic], Sample{TS: rec.TS, Value: f})
	}
}

// snapshotLinesLocked serializes the current values and series into compact
// log lines. Callers must hold s.mu for reading.
func (s *Store) snapshotLinesLocked() [][]byte {
	topics := make([]string, 0, len(s.values))
	for topic := range s.values {
		topics = append(topics, topic)
	}
	sort.Strings(topics)
	lines := make([][]byte, 0, len(topics))
	for _, topic := range topics {
		entry := s.values[topic]
		for _, sample := range s.history[topic] {
			if line, err := marshalRecord(historyRecord{TS: sample.TS, Topic: topic, Value: sample.Value, Sample: true}); err == nil {
				lines = append(lines, line)
			}
		}
		if line, err := marshalRecord(historyRecord{TS: entry.TS, Topic: topic, Value: entry.Value, Source: entry.Source}); err == nil {
			lines = append(lines, line)
		}
	}
	return lines
}

// compact rewrites the JSONL log from the in-memory snapshot. Errors are
// ignored because persistence failures must not affect live state updates.
func (s *Store) compact() {
	_ = s.compactErr()
}

func (s *Store) compactErr() error {
	s.compactMu.Lock()
	defer s.compactMu.Unlock()
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.persist == nil {
		return nil
	}
	return s.persist.rewrite(s.snapshotLinesLocked())
}

// ReloadHistory closes the current persistence log, loads the JSONL file at
// opts.Path and replaces the in-memory values and series with its contents.
// Existing subscribers are preserved. It is used after restoring a backup so
// long-lived engines observe restored history without being re-created.
func (s *Store) ReloadHistory(opts PersistOptions) error {
	s.mu.Lock()
	old := s.persist
	s.persist = nil
	s.mu.Unlock()
	if old != nil {
		_ = old.close()
	}
	fresh, err := OpenHistory(opts)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.values = fresh.values
	s.history = fresh.history
	s.updated = fresh.updated
	s.limit = fresh.limit
	s.maxAge = fresh.maxAge
	s.persist = fresh.persist
	s.mu.Unlock()
	return nil
}

// Close flushes and closes the persistence log. It is safe to call on an
// in-memory store and more than once.
func (s *Store) Close() error {
	s.mu.Lock()
	p := s.persist
	s.persist = nil
	s.mu.Unlock()
	if p != nil {
		return p.close()
	}
	return nil
}

// SetLimits updates the per-topic sample limit and max sample age at runtime,
// trims the in-memory series and compacts the log. maxSamples <= 0 selects the
// default limit; maxAge <= 0 disables age-based retention.
func (s *Store) SetLimits(maxSamples int, maxAge time.Duration) {
	if maxSamples <= 0 {
		maxSamples = historyLimit
	}
	if maxSamples > maxSamplesCeiling {
		maxSamples = maxSamplesCeiling
	}
	now := nowMillis()
	s.mu.Lock()
	s.limit = maxSamples
	s.maxAge = maxAge
	for topic, series := range s.history {
		trimmed := s.trimSeriesLocked(series, now)
		if len(trimmed) == 0 {
			delete(s.history, topic)
		} else {
			s.history[topic] = trimmed
		}
	}
	s.mu.Unlock()
	s.compact()
}
