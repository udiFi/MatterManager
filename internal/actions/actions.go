// Package actions executes shell/http/ubus/rci actions and sequences.
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
	"router-matter/internal/template"
)

const outputLimit = 64 * 1024

type Result struct {
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    int    `json:"code,omitempty"`
	Stdout  string `json:"stdout,omitempty"`
	Stderr  string `json:"stderr,omitempty"`
	Error   string `json:"error,omitempty"`
	MS      int64  `json:"ms"`
	Skipped bool   `json:"skipped,omitempty"`
	Output  any    `json:"output,omitempty"`
}

type AuditEntry struct {
	TS      string `json:"ts"`
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    int    `json:"code,omitempty"`
	MS      int64  `json:"ms"`
	Error   string `json:"error,omitempty"`
	Stdout  string `json:"stdout,omitempty"`
	Trigger string `json:"trigger,omitempty"`
	Value   string `json:"value,omitempty"`
}

type Runner struct {
	mu     sync.RWMutex
	cfg    *config.Config
	store  *state.Store
	log    *logging.Logger
	client *http.Client

	lockMu sync.Mutex
	locks  map[string]bool

	auditMu sync.Mutex
	audit   []AuditEntry
	subs    map[int]chan AuditEntry
	nextSub int
}

func New(cfg *config.Config, store *state.Store, log *logging.Logger) *Runner {
	return &Runner{
		cfg:    cfg,
		store:  store,
		log:    log,
		client: &http.Client{Timeout: 15 * time.Second},
		locks:  map[string]bool{},
		subs:   map[int]chan AuditEntry{},
	}
}

func (r *Runner) UpdateConfig(cfg *config.Config) {
	r.mu.Lock()
	r.cfg = cfg
	r.mu.Unlock()
}

func (r *Runner) Config() *config.Config {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.cfg
}

// Audit returns recent entries, newest first.
func (r *Runner) Audit() []AuditEntry {
	r.auditMu.Lock()
	defer r.auditMu.Unlock()
	out := make([]AuditEntry, len(r.audit))
	copy(out, r.audit)
	return out
}

func (r *Runner) SubscribeAudit() (<-chan AuditEntry, func()) {
	r.auditMu.Lock()
	defer r.auditMu.Unlock()
	id := r.nextSub
	r.nextSub++
	ch := make(chan AuditEntry, 64)
	r.subs[id] = ch
	return ch, func() {
		r.auditMu.Lock()
		if existing, ok := r.subs[id]; ok {
			delete(r.subs, id)
			close(existing)
		}
		r.auditMu.Unlock()
	}
}

func (r *Runner) record(entry AuditEntry) {
	r.auditMu.Lock()
	r.audit = append([]AuditEntry{entry}, r.audit...)
	if len(r.audit) > 200 {
		r.audit = r.audit[:200]
	}
	for _, ch := range r.subs {
		select {
		case ch <- entry:
		default:
		}
	}
	r.auditMu.Unlock()
}

func (r *Runner) tryLock(id string) bool {
	r.lockMu.Lock()
	defer r.lockMu.Unlock()
	if r.locks[id] {
		return false
	}
	r.locks[id] = true
	return true
}

func (r *Runner) unlock(id string) {
	r.lockMu.Lock()
	delete(r.locks, id)
	r.lockMu.Unlock()
}

func (r *Runner) lookup(id string) *config.Action {
	cfg := r.Config()
	if cfg == nil {
		return nil
	}
	return cfg.Actions[id]
}

// Run executes an action by id.
func (r *Runner) Run(id string, ctx template.Context) Result {
	action := r.lookup(id)
	if action == nil {
		return Result{ID: id, Error: fmt.Sprintf("unknown action %q", id)}
	}
	if !action.IsEnabled() {
		return Result{ID: id, Error: fmt.Sprintf("action %q is disabled", id)}
	}
	if !r.tryLock(id) {
		res := Result{ID: id, Error: fmt.Sprintf("action %q is already running", id), Skipped: true}
		r.record(AuditEntry{TS: time.Now().UTC().Format(time.RFC3339Nano), ID: id, OK: false, Error: res.Error, Trigger: ctx.Trigger})
		return res
	}
	defer r.unlock(id)

	if ctx.Store == nil {
		ctx.Store = r.store
	}
	if ctx.Params == nil {
		ctx.Params = map[string]any{}
	}
	ctx.Action = id
	ctx.OnOff = truthy(ctx.Value)

	start := time.Now()
	res := r.execute(id, action, ctx)
	res.ID = id
	if res.MS == 0 {
		res.MS = time.Since(start).Milliseconds()
	}

	entry := AuditEntry{
		TS:      time.Now().UTC().Format(time.RFC3339Nano),
		ID:      id,
		OK:      res.OK,
		Code:    res.Code,
		MS:      res.MS,
		Error:   res.Error,
		Trigger: ctx.Trigger,
	}
	if res.Stdout != "" {
		entry.Stdout = truncate(strings.TrimSpace(res.Stdout), 2000)
	}
	if ctx.Value != nil {
		if data, err := json.Marshal(ctx.Value); err == nil {
			entry.Value = truncate(string(data), 300)
		}
	}
	r.record(entry)
	if res.OK {
		r.log.Infof("action %s: ok (%d ms)", id, res.MS)
	} else {
		r.log.Warnf("action %s failed: %s", id, res.Error)
	}
	return res
}

// RunInline executes an ad-hoc action definition that is not part of the
// configuration (used by filter steps).
func (r *Runner) RunInline(a *config.Action, ctx template.Context) Result {
	if a == nil {
		return Result{OK: false, Error: "empty action"}
	}
	if ctx.Store == nil {
		ctx.Store = r.store
	}
	if ctx.Params == nil {
		ctx.Params = map[string]any{}
	}
	start := time.Now()
	res := r.execute("inline", a, ctx)
	res.ID = "inline"
	if res.MS == 0 {
		res.MS = time.Since(start).Milliseconds()
	}
	if !res.OK {
		r.log.Warnf("inline %s action failed: %s", a.Type, res.Error)
	}
	return res
}

func (r *Runner) execute(id string, a *config.Action, ctx template.Context) Result {
	switch a.Type {
	case "shell":
		return r.runShell(a, ctx)
	case "http":
		return r.runHTTP(a.Method, template.Render(a.URL, ctx), a.Headers, a.Body, a.TimeoutMs, ctx, false)
	case "ubus":
		method := template.Render(a.Method, ctx)
		args := []byte("{}")
		if a.Args != nil {
			data, err := json.Marshal(template.RenderAny(a.Args, ctx))
			if err == nil {
				args = data
			}
		}
		res := r.runProcess([]string{"ubus", "call", method, string(args)}, a.TimeoutMs, nil)
		res.Output = strings.TrimSpace(res.Stdout)
		return res
	case "rci":
		path := template.Render(a.Path, ctx)
		cfg := r.Config()
		base := "http://localhost:79"
		if cfg != nil && cfg.Router.Keenetic.URL != "" {
			base = strings.TrimRight(cfg.Router.Keenetic.URL, "/")
		}
		body := template.RenderAny(a.Body, ctx)
		payload := nest(path, body)
		return r.runHTTP("POST", base+"/rci/", a.Headers, payload, a.TimeoutMs, ctx, true)
	case "sequence":
		return r.runSequence(a, ctx)
	default:
		return Result{OK: false, Error: fmt.Sprintf("unknown action type %q", a.Type)}
	}
}

func (r *Runner) runSequence(a *config.Action, ctx template.Context) Result {
	start := time.Now()
	results := make([]Result, 0, len(a.Steps))
	allOK := true
	for _, step := range a.Steps {
		if step.Set != nil {
			topic := template.Render(step.Set.Topic, ctx)
			var value any
			if step.Set.ValueFrom != "" {
				value, _ = r.store.Get(step.Set.ValueFrom)
			} else if str, ok := step.Set.Value.(string); ok {
				value = template.Coerce(template.Render(str, ctx))
			} else {
				value = step.Set.Value
			}
			r.store.Set(topic, value, "action:"+ctx.Action)
			results = append(results, Result{OK: true, Stdout: "set " + topic})
			continue
		}
		if step.HTTP != nil {
			res := r.runHTTP(step.HTTP.Method, template.Render(step.HTTP.URL, ctx), step.HTTP.Headers, step.HTTP.Body, step.HTTP.Timeout, ctx, false)
			if !res.OK {
				allOK = false
			}
			results = append(results, res)
			continue
		}
		if step.Action != "" {
			params := map[string]any{}
			for k, v := range ctx.Params {
				params[k] = v
			}
			for k, v := range step.Params {
				params[k] = template.Render(v, ctx)
			}
			nested := ctx
			nested.Params = params
			res := r.Run(step.Action, nested)
			if !res.OK {
				allOK = false
			}
			results = append(results, res)
		}
	}
	return Result{OK: allOK, MS: time.Since(start).Milliseconds(), Output: results}
}

func (r *Runner) runHTTP(method, url string, headers map[string]string, body any, timeoutMs int, ctx template.Context, keeneticAuth bool) Result {
	start := time.Now()
	if method == "" {
		if body != nil {
			method = "POST"
		} else {
			method = "GET"
		}
	}
	method = strings.ToUpper(method)

	var reader io.Reader
	contentType := ""
	if body != nil {
		rendered := template.RenderAny(body, ctx)
		if str, ok := rendered.(string); ok {
			reader = strings.NewReader(str)
		} else {
			data, err := json.Marshal(rendered)
			if err != nil {
				return Result{OK: false, Error: err.Error(), MS: time.Since(start).Milliseconds()}
			}
			reader = bytes.NewReader(data)
			contentType = "application/json"
		}
	}

	timeout := time.Duration(timeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	cctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(cctx, method, url, reader)
	if err != nil {
		return Result{OK: false, Error: err.Error(), MS: time.Since(start).Milliseconds()}
	}
	req.Header.Set("User-Agent", "router-matter/0.1")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(template.Render(k, ctx), template.Render(v, ctx))
	}
	if cfg := r.Config(); keeneticAuth && cfg != nil && cfg.Router.Keenetic.Username != "" {
		req.SetBasicAuth(cfg.Router.Keenetic.Username, cfg.Router.Keenetic.Password)
	}

	resp, err := r.client.Do(req)
	if err != nil {
		return Result{OK: false, Error: err.Error(), MS: time.Since(start).Milliseconds()}
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, outputLimit))
	res := Result{
		OK:     resp.StatusCode >= 200 && resp.StatusCode < 300,
		Code:   resp.StatusCode,
		Stdout: string(data),
		Output: strings.TrimSpace(string(data)),
		MS:     time.Since(start).Milliseconds(),
	}
	if !res.OK {
		res.Error = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return res
}

func (r *Runner) runShell(a *config.Action, ctx template.Context) Result {
	argv := make([]string, len(a.Command))
	for i, part := range a.Command {
		argv[i] = template.Render(part, ctx)
	}
	env := map[string]string{}
	for k, v := range a.Env {
		env[k] = template.Render(v, ctx)
	}
	return r.runProcess(argv, a.TimeoutMs, env)
}

func (r *Runner) runProcess(argv []string, timeoutMs int, env map[string]string) Result {
	start := time.Now()
	if len(argv) == 0 {
		return Result{OK: false, Error: "empty command"}
	}
	timeout := time.Duration(timeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var cmd *exec.Cmd
	if len(argv) == 1 {
		cmd = shellCommand(ctx, argv[0])
	} else {
		cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
	}
	for k, v := range env {
		cmd.Env = append(os.Environ(), k+"="+v)
	}

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedWriter{buf: &stdout, limit: outputLimit}
	cmd.Stderr = &limitedWriter{buf: &stderr, limit: outputLimit}

	err := cmd.Run()
	res := Result{
		OK:     err == nil,
		Stdout: stdout.String(),
		Stderr: stderr.String(),
		MS:     time.Since(start).Milliseconds(),
	}
	if cmd.ProcessState != nil {
		res.Code = cmd.ProcessState.ExitCode()
	}
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			res.Error = fmt.Sprintf("timeout after %d ms", timeoutMs)
		} else {
			res.Error = err.Error()
		}
	}
	return res
}

type limitedWriter struct {
	buf   *bytes.Buffer
	limit int
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if w.buf.Len() < w.limit {
		remaining := w.limit - w.buf.Len()
		if len(p) > remaining {
			w.buf.Write(p[:remaining])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

func nest(path string, leaf any) any {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	root := map[string]any{}
	cursor := root
	for i, part := range parts {
		if part == "" {
			continue
		}
		if i == len(parts)-1 {
			cursor[part] = leaf
		} else {
			next := map[string]any{}
			cursor[part] = next
			cursor = next
		}
	}
	return root
}

func truthy(v any) bool {
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		s := strings.ToLower(strings.TrimSpace(typed))
		return s == "true" || s == "1" || s == "on" || s == "yes"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return false
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
