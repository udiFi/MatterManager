// Package matter supervises the optional Matter bridge sidecar process.
package matter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

// errPrereq marks a missing prerequisite that no amount of restarting will
// fix. The supervisor reports it once and waits for an explicit restart.
var errPrereq = errors.New("sidecar prerequisites")

// ErrNotRunning is returned by controller proxy calls when the sidecar is not
// currently running.
var ErrNotRunning = errors.New("matter sidecar is not running")

// controlClient carries no fixed timeout: each caller supplies its own
// context deadline because discovery/commissioning can take minutes.
var controlClient = &http.Client{}

type Manager struct {
	mu      sync.Mutex
	cfg     *config.Config
	store   *state.Store
	log     *logging.Logger
	apiBase string
	token   string

	cmd       *exec.Cmd
	cancel    context.CancelFunc
	running   bool
	pid       int
	startedAt time.Time
	restarts  int
	lastErr   string

	status    map[string]any
	logRing   []string
	client    *http.Client
	stopping  bool
	gen       int
	signature string
	wg        sync.WaitGroup
}

func New(cfg *config.Config, store *state.Store, log *logging.Logger) *Manager {
	return &Manager{
		cfg:    cfg,
		store:  store,
		log:    log,
		status: map[string]any{},
		client: &http.Client{Timeout: 5 * time.Second},
	}
}

func (m *Manager) Configure(cfg *config.Config, apiBase string) {
	m.mu.Lock()
	prev := m.cfg
	m.cfg = cfg
	m.apiBase = apiBase
	m.token = cfg.Web.Auth.Token
	isEnabled := cfg.Matter.Enabled && cfg.Matter.Mode == "sidecar"
	hasRunner := m.cancel != nil
	signature := sidecarSignature(cfg)
	changed := signature != m.signature
	m.signature = signature
	m.mu.Unlock()

	switch {
	case !isEnabled && hasRunner:
		m.Stop()
	case isEnabled && !hasRunner:
		m.Start(context.Background())
	case isEnabled && changed && prev != nil:
		// Addresses, ports or paths changed: restart to pick them up.
		m.log.Infof("matter sidecar settings changed, restarting")
		m.Restart()
	}
}

// ResolvePath exposes resolvePath for callers outside this package (the backup
// manager needs the absolute Matter storage directory).
func ResolvePath(cfg *config.Config, p string) string { return resolvePath(cfg, p) }

// resolvePath turns a config path into an absolute one, anchored at the
// directory that holds the configuration file.  This keeps daemons started by
// init systems (which have an unrelated working directory) working.
func resolvePath(cfg *config.Config, p string) string {
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	base := "."
	if cfg.Path != "" {
		base = filepath.Dir(cfg.Path)
	}
	joined := filepath.Clean(filepath.Join(base, p))
	// The sidecar runs with cmd.Dir set to its own directory, so a relative
	// script path would be resolved twice.  Always hand out absolute paths.
	if abs, err := filepath.Abs(joined); err == nil {
		return abs
	}
	return joined
}

// sidecarSignature covers only the settings that require a process restart.
// Endpoints and buttons are reconciled dynamically by the sidecar
// (GET /api/bridge/config every few seconds), so changing them in the panel
// no longer restarts the Matter node and keeps commissioned fabrics intact.
func sidecarSignature(cfg *config.Config) string {
	m := cfg.Matter
	return fmt.Sprintf("%s|%s|%s|%d|%d|%d|%d|%s|%d|%d|%s",
		m.NodeBin, resolvePath(cfg, m.SidecarDir), resolvePath(cfg, m.StoragePath),
		m.Port, m.ControlPort, m.VendorID, m.ProductID, m.DeviceName,
		m.Passcode, m.Discriminator, cfg.Web.Auth.Token)
}

func (m *Manager) Start(parent context.Context) {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return
	}
	cfg := m.cfg
	if cfg == nil || !cfg.Matter.Enabled || cfg.Matter.Mode != "sidecar" {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(parent)
	m.cancel = cancel
	m.stopping = false
	m.gen++
	gen := m.gen
	m.mu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.supervise(ctx, gen)
	}()
}

func (m *Manager) Stop() {
	m.mu.Lock()
	m.stopping = true
	m.gen++
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	cmd := m.cmd
	m.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// StopAndWait stops the sidecar supervisor and waits up to timeout for it to
// exit (including a child that was just being started), so files in the
// storage directory can be replaced safely.
func (m *Manager) StopAndWait(timeout time.Duration) {
	m.Stop()
	done := make(chan struct{})
	go func() {
		m.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
	}
}

func (m *Manager) Restart() {
	m.Stop()
	time.Sleep(200 * time.Millisecond)
	m.Start(context.Background())
}

func (m *Manager) supervise(ctx context.Context, gen int) {
	backoff := 2 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		started := time.Now()
		err := m.runOnce(ctx, gen)
		if ctx.Err() != nil {
			return
		}
		m.mu.Lock()
		if m.gen != gen {
			m.mu.Unlock()
			return
		}
		m.running = false
		m.pid = 0
		m.lastErr = ""
		if err != nil {
			m.lastErr = err.Error()
		}
		m.restarts++
		if time.Since(started) > 5*time.Minute {
			backoff = 2 * time.Second
		}
		current := backoff
		if current > time.Minute {
			current = time.Minute
		}
		backoff *= 2
		m.mu.Unlock()

		if errors.Is(err, errPrereq) {
			// Retrying cannot help until the user installs the sidecar or its
			// dependencies. Report the actionable error once and stand by.
			m.mu.Lock()
			m.cancel = nil
			m.mu.Unlock()
			m.log.Errorf("matter bridge not started: %v (fix it, then restart the bridge)", err)
			return
		}
		if err != nil {
			m.log.Warnf("matter sidecar exited: %v (restart in %s)", err, current)
		} else {
			m.log.Warnf("matter sidecar exited (restart in %s)", current)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(current):
		}
	}
}

func (m *Manager) runOnce(ctx context.Context, gen int) error {
	m.mu.Lock()
	cfg := m.cfg
	token := m.token
	apiBase := m.apiBase
	m.mu.Unlock()
	if cfg == nil {
		return fmt.Errorf("no config")
	}

	nodeBin := cfg.Matter.NodeBin
	if nodeBin == "" {
		nodeBin = "node"
	}
	dir := resolvePath(cfg, cfg.Matter.SidecarDir)
	if dir == "" {
		dir = "./matter-sidecar"
	}
	script := filepath.Join(dir, "index.js")
	if _, err := os.Stat(script); err != nil {
		return fmt.Errorf("%w: sidecar not found: %s", errPrereq, script)
	}
	if _, err := exec.LookPath(nodeBin); err != nil {
		return fmt.Errorf("%w: node executable %q not found; install Node.js 20+ or set matter.nodeBin", errPrereq, nodeBin)
	}
	if _, err := os.Stat(filepath.Join(dir, "node_modules", "@matter", "main")); err != nil {
		return fmt.Errorf("%w: dependencies are not installed in %s; run: cd %q && npm install --omit=dev", errPrereq, dir, dir)
	}

	cmd := exec.CommandContext(ctx, nodeBin, script)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"RM_API="+apiBase,
		"RM_TOKEN="+token,
		"RM_CONTROL_PORT="+fmt.Sprint(cfg.Matter.ControlPort),
		"RM_STORAGE="+resolvePath(cfg, cfg.Matter.StoragePath),
		"RM_LOG_LEVEL=info",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("cannot start %s: %w", nodeBin, err)
	}

	m.mu.Lock()
	m.cmd = cmd
	m.running = true
	m.pid = cmd.Process.Pid
	m.startedAt = time.Now()
	m.mu.Unlock()
	m.log.Infof("matter sidecar started (pid %d)", cmd.Process.Pid)

	var wg sync.WaitGroup
	wg.Add(2)
	go m.pipe(&wg, stdout)
	go m.pipe(&wg, stderr)
	wg.Wait()
	err = cmd.Wait()

	m.mu.Lock()
	m.cmd = nil
	m.running = false
	m.pid = 0
	m.status = map[string]any{}
	m.mu.Unlock()
	return err
}

func (m *Manager) pipe(wg *sync.WaitGroup, r io.Reader) {
	defer wg.Done()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		m.mu.Lock()
		m.logRing = append(m.logRing, line)
		if len(m.logRing) > 300 {
			m.logRing = m.logRing[len(m.logRing)-300:]
		}
		m.mu.Unlock()
		m.log.Debugf("[matter] %s", line)
	}
}

// PollStatus refreshes the cached sidecar status; call periodically.
func (m *Manager) PollStatus(ctx context.Context) {
	m.mu.Lock()
	cfg := m.cfg
	running := m.running
	m.mu.Unlock()
	if cfg == nil || !running {
		return
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/status", cfg.Matter.ControlPort)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return
	}
	resp, err := m.client.Do(req)
	if err != nil {
		m.mu.Lock()
		m.status = map[string]any{"state": "unreachable", "error": err.Error()}
		m.mu.Unlock()
		return
	}
	defer resp.Body.Close()
	var status map[string]any
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if json.Unmarshal(data, &status) == nil {
		m.mu.Lock()
		m.status = status
		m.mu.Unlock()
	}
}

func (m *Manager) Commission(ctx context.Context) (map[string]any, error) {
	m.mu.Lock()
	cfg := m.cfg
	m.mu.Unlock()
	if cfg == nil {
		return nil, fmt.Errorf("not configured")
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/commission", cfg.Matter.ControlPort)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sidecar unreachable: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("sidecar: %s", strings.TrimSpace(string(data)))
	}
	if resp.StatusCode >= 300 {
		return out, fmt.Errorf("sidecar: %v", out["error"])
	}
	return out, nil
}

// Control proxies one request to the sidecar's local control API (port
// matter.controlPort, bound to 127.0.0.1). It returns the HTTP status code and
// the decoded JSON body. Transport failures and non-JSON replies are errors.
func (m *Manager) Control(ctx context.Context, method, path string, body map[string]any) (int, map[string]any, error) {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "..") {
		return 0, nil, fmt.Errorf("invalid control path %q", path)
	}
	m.mu.Lock()
	cfg := m.cfg
	running := m.running
	m.mu.Unlock()
	if cfg == nil {
		return 0, nil, fmt.Errorf("matter is not configured")
	}
	if !running {
		return 0, nil, ErrNotRunning
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("cannot encode request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	target := fmt.Sprintf("http://127.0.0.1:%d%s", cfg.Matter.ControlPort, path)
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := controlClient.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return 0, nil, fmt.Errorf("sidecar control request timed out: %w", ctx.Err())
		}
		return 0, nil, fmt.Errorf("sidecar unreachable: %w", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	var out map[string]any
	if len(bytes.TrimSpace(data)) == 0 {
		out = map[string]any{}
	} else if err := json.Unmarshal(data, &out); err != nil {
		return resp.StatusCode, nil, fmt.Errorf("sidecar returned invalid JSON (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	return resp.StatusCode, out, nil
}

// ControllerNodes lists Matter nodes commissioned to this controller.
func (m *Manager) ControllerNodes(ctx context.Context) (int, map[string]any, error) {
	return m.Control(ctx, http.MethodGet, "/controller/nodes", nil)
}

// ControllerDiscover runs Matter discovery for commissionable nodes.
func (m *Manager) ControllerDiscover(ctx context.Context, body map[string]any) (int, map[string]any, error) {
	return m.Control(ctx, http.MethodPost, "/controller/discover", body)
}

// ControllerCommission commissions a discovered node by pairing code or by
// passcode + discriminator.
func (m *Manager) ControllerCommission(ctx context.Context, body map[string]any) (int, map[string]any, error) {
	return m.Control(ctx, http.MethodPost, "/controller/commission", body)
}

// ControllerDecommission removes a commissioned node; force also drops it
// locally when the remote decommission fails.
func (m *Manager) ControllerDecommission(ctx context.Context, body map[string]any) (int, map[string]any, error) {
	return m.Control(ctx, http.MethodPost, "/controller/decommission", body)
}

func (m *Manager) Status() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	cfg := m.cfg
	out := map[string]any{
		"running":   m.running,
		"pid":       m.pid,
		"restarts":  m.restarts,
		"lastError": m.lastErr,
		"logTail":   append([]string{}, m.logRing...),
		"sidecar":   m.status,
	}
	if !m.startedAt.IsZero() {
		out["uptimeSec"] = int(time.Since(m.startedAt).Seconds())
	}
	if cfg != nil {
		out["enabled"] = cfg.Matter.Enabled && cfg.Matter.Mode == "sidecar"
		out["deviceName"] = cfg.Matter.DeviceName
		out["passcode"] = cfg.Matter.Passcode
		out["discriminator"] = cfg.Matter.Discriminator
	}
	if m.lastErr != "" {
		out["state"] = "error"
	} else if m.running {
		out["state"] = "running"
	} else {
		out["state"] = "stopped"
	}
	return out
}
