// Package collect gathers router state into the shared store.
package collect

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

// Client is the platform-neutral view of a connected device.
type Client struct {
	MAC      string `json:"mac"`
	IP       string `json:"ip,omitempty"`
	Hostname string `json:"hostname,omitempty"`
	Iface    string `json:"iface,omitempty"`
	SSID     string `json:"ssid,omitempty"`
	Signal   int    `json:"signal,omitempty"`
	RX       int64  `json:"rx,omitempty"`
	TX       int64  `json:"tx,omitempty"`
	Online   bool   `json:"online"`
}

type Collector interface {
	Name() string
	Poll(ctx context.Context, st *state.Store) error
}

type Manager struct {
	mu        sync.RWMutex
	cfg       *config.Config
	store     *state.Store
	log       *logging.Logger
	collector Collector
	platform  string
	lastErr   string
	lastMS    int64
	lastRun   time.Time
	cancel    context.CancelFunc
	wake      chan struct{}
}

func NewManager(cfg *config.Config, store *state.Store, log *logging.Logger) *Manager {
	return &Manager{
		cfg:   cfg,
		store: store,
		log:   log,
		wake:  make(chan struct{}, 1),
	}
}

func (m *Manager) UpdateConfig(cfg *config.Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.collector = nil
	m.mu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) Start(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	go m.loop(ctx)
}

func (m *Manager) Stop() {
	if m.cancel != nil {
		m.cancel()
	}
}

func (m *Manager) Trigger() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) loop(ctx context.Context) {
	for {
		cfg := m.config()
		interval := time.Duration(cfg.Router.PollIntervalSec) * time.Second
		if interval < time.Second {
			interval = 15 * time.Second
		}
		timer := time.NewTimer(interval)
		m.PollOnce(ctx)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-m.wake:
			timer.Stop()
		}
	}
}

func (m *Manager) config() *config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

// PollOnce runs one collection cycle.
func (m *Manager) PollOnce(ctx context.Context) {
	cfg := m.config()
	platform := Detect(cfg)

	m.mu.Lock()
	if m.collector == nil || m.platform != platform {
		m.platform = platform
		switch platform {
		case config.PlatformOpenWrt:
			m.collector = NewOpenWrt(cfg.Router, m.log)
		case config.PlatformKeenetic:
			m.collector = NewKeenetic(cfg.Router, m.log)
		default:
			m.collector = NewGeneric(m.log)
		}
		m.log.Infof("collector: %s", m.collector.Name())
	}
	collector := m.collector
	m.mu.Unlock()

	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	start := time.Now()
	err := collector.Poll(cctx, m.store)
	ms := time.Since(start).Milliseconds()

	m.mu.Lock()
	m.lastMS = ms
	m.lastRun = time.Now()
	if err != nil {
		m.lastErr = err.Error()
	} else {
		m.lastErr = ""
	}
	m.mu.Unlock()

	info := map[string]any{
		"name":     collector.Name(),
		"platform": platform,
		"ms":       ms,
		"ok":       err == nil,
		"ts":       time.Now().UnixMilli(),
	}
	if err != nil {
		info["error"] = err.Error()
		m.store.Set("router.collector.ok", false, "collector")
		m.store.Set("router.collector.last_error", err.Error(), "collector")
		m.log.Warnf("collector %s: %v", collector.Name(), err)
	} else {
		m.store.Set("router.collector.ok", true, "collector")
		m.store.Set("router.collector.last_error", "", "collector")
	}
	m.store.Set("router.collector.info", info, "collector")
	m.store.Set("router.collector.last_poll_ms", ms, "collector")
}

func (m *Manager) Status() map[string]any {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := map[string]any{
		"platform":  m.platform,
		"lastMs":    m.lastMS,
		"lastRun":   m.lastRun.UnixMilli(),
		"lastError": m.lastErr,
	}
	if m.collector != nil {
		out["name"] = m.collector.Name()
	}
	return out
}

// Detect picks the platform from config, falling back to probing the host.
func Detect(cfg *config.Config) string {
	switch cfg.Router.Platform {
	case config.PlatformOpenWrt, config.PlatformKeenetic, config.PlatformGeneric:
		return cfg.Router.Platform
	}
	if exists("/etc/openwrt_release") || exists("/etc/openwrt_version") {
		return config.PlatformOpenWrt
	}
	if exists("/etc/keenetic_release") || exists("/opt/etc/init.d") && exists("/usr/bin/ndmc") {
		return config.PlatformKeenetic
	}
	if exists("/usr/bin/ndmc") || exists("/bin/ndmc") {
		return config.PlatformKeenetic
	}
	return config.PlatformGeneric
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func readFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

// SanitizeIface makes an interface name safe for a topic segment.
func SanitizeIface(name string) string {
	name = strings.TrimSpace(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		case r == '.':
			b.WriteRune('_')
		}
	}
	if b.Len() == 0 {
		return "iface"
	}
	return b.String()
}
