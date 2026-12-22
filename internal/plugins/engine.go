// Package plugins implements the Plugin System: user-defined external
// executables invoked with a JSON payload on stdin and an optional JSON result
// on stdout. Plugins are persisted in the platform store; invocations are
// bounded by a timeout and keep bounded output.
package plugins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"router-matter/internal/logging"
	"router-matter/internal/platform"
)

const (
	outputLimit       = 64 * 1024
	defaultTimeoutMs  = 10000
	minTimeoutMs      = 100
	maxTimeoutMs      = 120000
	maxInvocationLogs = 100
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var (
	ErrUnknownPlugin = errors.New("unknown plugin")
	ErrDisabled      = errors.New("plugin is disabled")
)

// Invocation is the outcome of one plugin run.
type Invocation struct {
	ID       string `json:"id"`
	PluginID string `json:"pluginId"`
	OK       bool   `json:"ok"`
	ExitCode int    `json:"exitCode"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Output   any    `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
	MS       int64  `json:"ms"`
	TS       int64  `json:"ts"`
}

// PluginStats aggregates invocation counters for one plugin.
type PluginStats struct {
	Invocations int64  `json:"invocations"`
	Failures    int64  `json:"failures"`
	LastRun     int64  `json:"lastRun,omitempty"`
	LastOK      bool   `json:"lastOk,omitempty"`
	LastError   string `json:"lastError,omitempty"`
	LastMS      int64  `json:"lastMs,omitempty"`
}

// Engine manages plugins and runs them.
type Engine struct {
	db  *platform.Store
	log *logging.Logger

	mu      sync.Mutex
	stats   map[string]*PluginStats
	history []Invocation
	seq     uint64
	subs    map[int]chan Invocation
	nextSub int
}

func New(db *platform.Store, log *logging.Logger) *Engine {
	if log == nil {
		log = logging.New(logging.NewSink(logging.LevelError), "plugins")
	}
	return &Engine{db: db, log: log, stats: map[string]*PluginStats{}, subs: map[int]chan Invocation{}}
}

func normalizePlugin(p *platform.Plugin) {
	p.ID = strings.TrimSpace(p.ID)
	p.Name = strings.TrimSpace(p.Name)
	p.Env = cloneEnv(p.Env)
	if p.TimeoutMs == 0 {
		p.TimeoutMs = defaultTimeoutMs
	}
}

func cloneEnv(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Validate checks a plugin definition and normalizes default values.
func Validate(p *platform.Plugin) error {
	if p == nil {
		return fmt.Errorf("empty plugin")
	}
	normalizePlugin(p)
	if !platform.ValidID(p.ID) {
		return fmt.Errorf("id must match [a-zA-Z0-9._-]")
	}
	if len(p.Command) == 0 || strings.TrimSpace(p.Command[0]) == "" {
		return fmt.Errorf("command is required")
	}
	if strings.ContainsRune(p.Command[0], 0) {
		return fmt.Errorf("command contains a NUL byte")
	}
	if p.TimeoutMs < minTimeoutMs || p.TimeoutMs > maxTimeoutMs {
		return fmt.Errorf("timeoutMs: must be %d..%d", minTimeoutMs, maxTimeoutMs)
	}
	for k, v := range p.Env {
		if !envKeyPattern.MatchString(k) {
			return fmt.Errorf("env: invalid variable name %q", k)
		}
		if strings.ContainsRune(v, 0) {
			return fmt.Errorf("env.%s: contains a NUL byte", k)
		}
	}
	return nil
}

// List returns configured plugins.
func (e *Engine) List() []platform.Plugin {
	if e.db == nil {
		return []platform.Plugin{}
	}
	out := e.db.Snapshot().Plugins
	if out == nil {
		out = []platform.Plugin{}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Get returns one plugin by id.
func (e *Engine) Get(id string) (platform.Plugin, bool) {
	if e.db == nil {
		return platform.Plugin{}, false
	}
	for _, p := range e.db.Snapshot().Plugins {
		if p.ID == id {
			return p, true
		}
	}
	return platform.Plugin{}, false
}

// Create assigns an id when empty, validates and persists a new plugin.
func (e *Engine) Create(p platform.Plugin) (platform.Plugin, error) {
	if strings.TrimSpace(p.ID) == "" {
		p.ID = platform.NewID("plg")
	}
	if err := Validate(&p); err != nil {
		return p, err
	}
	if p.Name == "" {
		p.Name = p.ID
	}
	now := time.Now().UnixMilli()
	p.CreatedAt, p.UpdatedAt = now, now
	err := e.db.Update(func(d *platform.Data) error {
		for _, existing := range d.Plugins {
			if existing.ID == p.ID {
				return fmt.Errorf("plugin %q already exists", p.ID)
			}
		}
		d.Plugins = append(d.Plugins, p)
		return nil
	})
	return p, err
}

// Update replaces an existing plugin definition.
func (e *Engine) Update(id string, p platform.Plugin) (platform.Plugin, error) {
	p.ID = id
	if err := Validate(&p); err != nil {
		return p, err
	}
	var out platform.Plugin
	now := time.Now().UnixMilli()
	err := e.db.Update(func(d *platform.Data) error {
		for i := range d.Plugins {
			if d.Plugins[i].ID != id {
				continue
			}
			if p.Name == "" {
				p.Name = id
			}
			p.CreatedAt = d.Plugins[i].CreatedAt
			p.UpdatedAt = now
			d.Plugins[i] = p
			out = p
			return nil
		}
		return fmt.Errorf("%w: %s", ErrUnknownPlugin, id)
	})
	return out, err
}

// Delete removes a plugin.
func (e *Engine) Delete(id string) error {
	err := e.db.Update(func(d *platform.Data) error {
		for i := range d.Plugins {
			if d.Plugins[i].ID == id {
				d.Plugins = append(d.Plugins[:i], d.Plugins[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("%w: %s", ErrUnknownPlugin, id)
	})
	if err == nil {
		e.mu.Lock()
		delete(e.stats, id)
		e.mu.Unlock()
	}
	return err
}

// limitedBuffer keeps at most limit bytes while accepting all writes.
type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
	total int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.total += len(p)
	if b.buf.Len() < b.limit {
		remaining := b.limit - b.buf.Len()
		if len(p) > remaining {
			b.buf.Write(p[:remaining])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

// Invoke runs a plugin with payload encoded as JSON on stdin.
func (e *Engine) Invoke(ctx context.Context, id string, payload any, timeoutOverrideMs int) (Invocation, error) {
	p, ok := e.Get(id)
	if !ok {
		return Invocation{}, fmt.Errorf("%w: %s", ErrUnknownPlugin, id)
	}
	if !p.Enabled {
		return Invocation{}, fmt.Errorf("%w: %s", ErrDisabled, id)
	}
	timeoutMs := p.TimeoutMs
	if timeoutOverrideMs > 0 {
		if timeoutOverrideMs > maxTimeoutMs {
			timeoutOverrideMs = maxTimeoutMs
		}
		if timeoutOverrideMs < minTimeoutMs {
			timeoutOverrideMs = minTimeoutMs
		}
		timeoutMs = timeoutOverrideMs
	}
	if timeoutMs < minTimeoutMs {
		timeoutMs = defaultTimeoutMs
	}
	if p.WorkDir != "" {
		info, err := os.Stat(p.WorkDir)
		if err != nil || !info.IsDir() {
			return Invocation{}, fmt.Errorf("workDir %q is not a directory", p.WorkDir)
		}
	}

	if payload == nil {
		payload = map[string]any{}
	}
	input, err := json.Marshal(payload)
	if err != nil {
		return Invocation{}, fmt.Errorf("cannot encode payload: %w", err)
	}
	input = append(input, '\n')

	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	var cmd *exec.Cmd
	if len(p.Command) == 1 {
		cmd = shellCommand(cctx, p.Command[0])
	} else {
		cmd = exec.CommandContext(cctx, p.Command[0], p.Command[1:]...)
	}
	if p.WorkDir != "" {
		cmd.Dir = p.WorkDir
	}
	env := os.Environ()
	keys := make([]string, 0, len(p.Env))
	for k := range p.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+p.Env[k])
	}
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	stdout := &limitedBuffer{limit: outputLimit}
	stderr := &limitedBuffer{limit: outputLimit}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	start := time.Now()
	runErr := cmd.Run()
	inv := Invocation{
		PluginID: id,
		TS:       start.UnixMilli(),
		MS:       time.Since(start).Milliseconds(),
		Stdout:   strings.TrimRight(stdout.buf.String(), "\r\n"),
		Stderr:   strings.TrimRight(stderr.buf.String(), "\r\n"),
	}
	if stdout.total > outputLimit {
		inv.Stdout += "\n… (truncated)"
	}
	if inv.Stdout != "" {
		dec := json.NewDecoder(strings.NewReader(inv.Stdout))
		dec.UseNumber()
		var decoded any
		if err := dec.Decode(&decoded); err == nil {
			inv.Output = normalizeJSON(decoded)
		}
	}
	if cmd.ProcessState != nil {
		inv.ExitCode = cmd.ProcessState.ExitCode()
	}
	switch {
	case runErr == nil:
		inv.OK = true
	case errors.Is(cctx.Err(), context.DeadlineExceeded) || errors.Is(runErr, context.DeadlineExceeded):
		inv.Error = fmt.Sprintf("timeout after %d ms", timeoutMs)
	default:
		if inv.ExitCode == 0 {
			inv.ExitCode = -1
		}
		inv.Error = runErr.Error()
		if inv.Stderr != "" {
			inv.Error = fmt.Sprintf("%s: %s", runErr.Error(), firstLine(inv.Stderr))
		}
	}

	e.mu.Lock()
	e.seq++
	inv.ID = fmt.Sprintf("inv-%d", e.seq)
	st := e.stats[id]
	if st == nil {
		st = &PluginStats{}
		e.stats[id] = st
	}
	st.Invocations++
	st.LastRun = inv.TS
	st.LastOK = inv.OK
	st.LastMS = inv.MS
	st.LastError = inv.Error
	if !inv.OK {
		st.Failures++
	}
	e.history = append([]Invocation{inv}, e.history...)
	if len(e.history) > maxInvocationLogs {
		e.history = e.history[:maxInvocationLogs]
	}
	for _, ch := range e.subs {
		select {
		case ch <- inv:
		default:
		}
	}
	e.mu.Unlock()

	if inv.OK {
		e.log.Infof("plugin %s ok (%d ms)", id, inv.MS)
	} else {
		e.log.Warnf("plugin %s failed: %s", id, inv.Error)
	}
	return inv, nil
}

func firstLine(s string) string {
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return strings.TrimSpace(s)
}

func normalizeJSON(v any) any {
	switch typed := v.(type) {
	case json.Number:
		if i, err := typed.Int64(); err == nil {
			return i
		}
		if f, err := typed.Float64(); err == nil {
			return f
		}
		return typed.String()
	case map[string]any:
		for k, item := range typed {
			typed[k] = normalizeJSON(item)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = normalizeJSON(item)
		}
		return typed
	default:
		return v
	}
}

// History returns recent invocations, newest first.
// Subscribe streams plugin invocation results to the caller.
func (e *Engine) Subscribe() (<-chan Invocation, func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	id := e.nextSub
	e.nextSub++
	ch := make(chan Invocation, 32)
	e.subs[id] = ch
	return ch, func() {
		e.mu.Lock()
		if existing, ok := e.subs[id]; ok {
			delete(e.subs, id)
			close(existing)
		}
		e.mu.Unlock()
	}
}

func (e *Engine) History(limit int) []Invocation {
	e.mu.Lock()
	defer e.mu.Unlock()
	if limit <= 0 || limit > len(e.history) {
		limit = len(e.history)
	}
	out := make([]Invocation, limit)
	copy(out, e.history[:limit])
	return out
}

// Stats returns a copy of per-plugin counters keyed by plugin id.
func (e *Engine) Stats() map[string]PluginStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]PluginStats, len(e.stats))
	for id, st := range e.stats {
		out[id] = *st
	}
	return out
}
