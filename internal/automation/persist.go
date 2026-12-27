package automation

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	runsFileName  = "automation-runs.jsonl"
	stateFileName = "automation-state.json"
)

// persistedSchedule is one resumable schedule next-run entry.
type persistedSchedule struct {
	Next int64  `json:"next"`
	Spec string `json:"spec,omitempty"`
}

// persistedState holds runtime state that must survive restarts: cooldown
// timestamps per automation and the next occurrence of every schedule.
type persistedState struct {
	Cooldowns map[string]int64             `json:"cooldowns,omitempty"`
	Schedules map[string]persistedSchedule `json:"schedules,omitempty"`
}

func (e *Engine) initPersistence() {
	if e.db == nil {
		return
	}
	dir := filepath.Dir(e.db.Path())
	e.runsPath = filepath.Join(dir, runsFileName)
	e.statePath = filepath.Join(dir, stateFileName)
	e.loadRuns()
	e.loadState()
}

// ReloadPersistence re-reads the run log and state file from disk, replacing
// in-memory runs, cooldowns and schedule state. It is used after restoring a
// backup; callers should Stop the engine first and Start it afterwards.
func (e *Engine) ReloadPersistence() {
	if e.db == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.runs = nil
	e.runSeq = 0
	e.runsFileLines = 0
	e.cooldown = map[string]int64{}
	e.schedule = map[string]*schedState{}
	e.initPersistence()
}

func (e *Engine) loadRuns() {
	f, err := os.Open(e.runsPath)
	if err != nil {
		if !os.IsNotExist(err) {
			e.log.Warnf("automation runs: %v", err)
		}
		return
	}

	total := 0
	loaded := make([]RunRecord, 0, maxRuns)
	reader := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := reader.ReadBytes('\n')
		if raw := bytes.TrimSpace(line); len(raw) > 0 {
			total++
			var rec RunRecord
			if err := json.Unmarshal(raw, &rec); err == nil && rec.AutomationID != "" {
				loaded = append(loaded, rec)
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				e.log.Warnf("automation runs: %v", readErr)
			}
			break
		}
	}
	// Close before compaction: replacing an open file fails on Windows.
	_ = f.Close()
	e.runsFileLines = total
	if len(loaded) > maxRuns {
		loaded = loaded[len(loaded)-maxRuns:]
	}
	// The file is chronological (oldest first); the API serves newest first.
	e.runs = make([]RunRecord, 0, len(loaded))
	for i := len(loaded) - 1; i >= 0; i-- {
		e.runs = append(e.runs, loaded[i])
		if seq := runSeqOf(loaded[i].ID); seq > e.runSeq {
			e.runSeq = seq
		}
	}
	if total > maxRuns {
		e.compactRunsLocked()
	}
}

func (e *Engine) loadState() {
	data, err := os.ReadFile(e.statePath)
	if err != nil {
		if !os.IsNotExist(err) {
			e.log.Warnf("automation state: %v", err)
		}
		return
	}
	var st persistedState
	if err := json.Unmarshal(data, &st); err != nil {
		e.log.Warnf("automation state %s is corrupt: %v", e.statePath, err)
		return
	}
	for id, ts := range st.Cooldowns {
		if ts > 0 {
			e.cooldown[id] = ts
		}
	}
	for key, ps := range st.Schedules {
		if ps.Next <= 0 {
			continue
		}
		e.schedule[key] = &schedState{next: time.UnixMilli(ps.Next), spec: ps.Spec}
	}
}

func runSeqOf(id string) int64 {
	if !strings.HasPrefix(id, "run-") {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "run-"), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// saveStateLocked writes cooldowns and schedule state atomically. Callers
// must hold e.mu.
func (e *Engine) saveStateLocked() {
	if e.statePath == "" {
		return
	}
	st := persistedState{}
	for id, ts := range e.cooldown {
		if ts > 0 {
			if st.Cooldowns == nil {
				st.Cooldowns = map[string]int64{}
			}
			st.Cooldowns[id] = ts
		}
	}
	for key, ss := range e.schedule {
		if ss == nil || ss.next.IsZero() {
			continue
		}
		if st.Schedules == nil {
			st.Schedules = map[string]persistedSchedule{}
		}
		st.Schedules[key] = persistedSchedule{Next: ss.next.UnixMilli(), Spec: ss.spec}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	data = append(data, '\n')
	if err := writeFileAtomic(e.statePath, data); err != nil {
		e.log.Warnf("automation state: %v", err)
	}
}

// persistRunLocked appends one run record to the JSONL run log. Callers must
// hold e.mu.
func (e *Engine) persistRunLocked(rec RunRecord) {
	if e.runsPath == "" {
		return
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	line = append(line, '\n')
	if err := appendFileLine(e.runsPath, line); err != nil {
		e.log.Warnf("automation runs: %v", err)
		return
	}
	e.runsFileLines++
	if e.runsFileLines > maxRuns*2 {
		e.compactRunsLocked()
	}
}

// compactRunsLocked rewrites the run log with the retained runs only, oldest
// first. Callers must hold e.mu.
func (e *Engine) compactRunsLocked() {
	if e.runsPath == "" {
		return
	}
	var buf bytes.Buffer
	for i := len(e.runs) - 1; i >= 0; i-- {
		line, err := json.Marshal(e.runs[i])
		if err != nil {
			continue
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := writeFileAtomic(e.runsPath, buf.Bytes()); err != nil {
		e.log.Warnf("automation runs: %v", err)
		return
	}
	e.runsFileLines = len(e.runs)
}

func appendFileLine(path string, line []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(path, 0o600)
	return nil
}
