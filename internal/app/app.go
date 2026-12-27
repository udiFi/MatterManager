// Package app wires the router-matter daemon together: configuration, state
// store, collectors, filters, actions, the web panel and the Matter sidecar.
package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/automation"
	"router-matter/internal/backup"
	"router-matter/internal/collect"
	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/diagnostics"
	"router-matter/internal/filters"
	"router-matter/internal/httpengine"
	"router-matter/internal/logging"
	"router-matter/internal/matter"
	"router-matter/internal/netmgr"
	"router-matter/internal/platform"
	"router-matter/internal/plugins"
	"router-matter/internal/relays"
	"router-matter/internal/sensors"
	"router-matter/internal/state"
	"router-matter/internal/template"
	"router-matter/internal/web"
)

// Version is the daemon version, set at build time with -ldflags.
var Version = "0.1.0"

type Options struct {
	ConfigPath string
}

type App struct {
	opts Options

	mu        sync.RWMutex
	cfg       *config.Config
	sink      *logging.Sink
	log       *logging.Logger
	store     *state.Store
	actions   *actions.Runner
	filters   *filters.Engine
	collector *collect.Manager
	devices   *devices.Manager
	matter    *matter.Manager
	web       *web.Server
	started   time.Time

	platformPath string
	platform     *platform.Store
	httpEngine   *httpengine.Engine
	sensors      *sensors.Engine
	relays       *relays.Engine
	automation   *automation.Engine
	plugins      *plugins.Engine
	backup       *backup.Manager
	diagnostics  *diagnostics.Engine
	network      *netmgr.Engine
}

// Run starts the daemon and blocks until SIGINT/SIGTERM.
func Run(opts Options) error {
	if opts.ConfigPath == "" {
		opts.ConfigPath = "config/config.json"
	}
	a := &App{opts: opts, started: time.Now()}

	cfg, fresh, err := loadOrCreate(opts.ConfigPath)
	if err != nil {
		return err
	}

	a.cfg = cfg
	a.sink = logging.NewSink(logging.ParseLevel(cfg.LogLevel))
	a.log = logging.New(a.sink, "app")
	a.store = state.New()

	platformPath := platform.DefaultPath(opts.ConfigPath)
	db, err := platform.Open(platformPath)
	if err != nil {
		return fmt.Errorf("platform store %s: %w", platformPath, err)
	}
	a.platformPath = platformPath
	a.platform = db
	for _, warning := range db.Warnings() {
		a.log.Warnf("platform: %s", warning)
	}

	if cfg.History.IsEnabled() {
		historyPath := filepath.Join(filepath.Dir(platformPath), "history.jsonl")
		persisted, err := state.OpenHistory(state.PersistOptions{
			Path:       historyPath,
			MaxSamples: cfg.History.MaxSamples,
			MaxAge:     time.Duration(cfg.History.RetainDays) * 24 * time.Hour,
			MaxBytes:   int64(cfg.History.MaxLogBytes),
		})
		if err != nil {
			a.log.Warnf("history persistence disabled: %v", err)
		} else {
			a.store = persisted
			a.log.Infof("history: %s", historyPath)
		}
	}
	defer func() { _ = a.store.Close() }()

	a.httpEngine = httpengine.New()
	a.actions = actions.New(cfg, a.store, logging.New(a.sink, "actions"))
	a.filters = filters.New(cfg, a.store, a.actions, logging.New(a.sink, "filters"))
	a.collector = collect.NewManager(cfg, a.store, logging.New(a.sink, "collect"))
	a.devices = devices.NewManagerWithEngine(cfg, a.store, logging.New(a.sink, "devices"), a.httpEngine)
	a.matter = matter.New(cfg, a.store, logging.New(a.sink, "matter"))
	a.sensors = sensors.New(a.store, a.currentConfig)
	a.relays = relays.New(cfg, a.store, a.devices, a.platform, logging.New(a.sink, "relays"))
	a.automation = automation.New(a.store, a.actions, a.platform, a.currentConfig, logging.New(a.sink, "automation"))
	a.plugins = plugins.New(a.platform, logging.New(a.sink, "plugins"))
	a.network = netmgr.New()
	a.backup = backup.New(filepath.Join(filepath.Dir(platformPath), "backups"), opts.ConfigPath, platformPath, Version)
	a.backup.SetStore(a.platform)
	a.backup.SetMatterStorage(matter.ResolvePath(cfg, cfg.Matter.StoragePath))
	a.diagnostics = diagnostics.New(diagnostics.Options{
		Version:    Version,
		Started:    a.started,
		ConfigPath: opts.ConfigPath,
		Config:     a.currentConfig,
		DataDir:    filepath.Dir(platformPath),
		State:      a.store,
		Platform:   a.platform,
		Devices:    a.devices,
		Matter:     a.matter,
		HTTP:       a.httpEngine,
		Backup:     a.backup,
		Sink:       a.sink,
	})

	if fresh {
		// The password is not generated here: the panel asks the user to
		// create one on the first visit (see web.handleSetup).
		if err := config.Save(cfg, opts.ConfigPath); err != nil {
			return err
		}
	}
	if cfg.Web.Auth.Token == "" {
		cfg.Web.Auth.Token = config.RandomToken(24)
		_ = config.Save(cfg, opts.ConfigPath)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if a.backup != nil {
		go a.backup.RunScheduler(ctx)
	}
	a.collector.Start(ctx)
	a.devices.Start()
	a.filters.Start()

	a.web = web.New(web.Options{
		ConfigPath:    opts.ConfigPath,
		Config:        cfg,
		Store:         a.store,
		Actions:       a.actions,
		Filters:       a.filters,
		Collector:     a.collector,
		Devices:       a.devices,
		Matter:        a.matter,
		Sink:          a.sink,
		Version:       Version,
		Reload:        a.reload,
		Platform:      a.platform,
		HTTP:          a.httpEngine,
		Sensors:       a.sensors,
		Relays:        a.relays,
		Automation:    a.automation,
		Plugins:       a.plugins,
		Backup:        a.backup,
		Diagnostics:   a.diagnostics,
		Network:       a.network,
		RestoreBackup: a.restoreBackup,
	})
	a.automation.Start()

	webErr := make(chan error, 1)
	if cfg.Web.Enabled {
		go func() {
			a.log.Infof("web panel: http://%s:%d", cfg.Web.Host, cfg.Web.Port)
			err := a.web.Start()
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				webErr <- err
			}
		}()
	} else {
		a.log.Infof("web panel is disabled in config")
	}

	// The sidecar talks to the local HTTP API, so start it after the listener.
	apiBase := fmt.Sprintf("http://127.0.0.1:%d", cfg.Web.Port)
	a.matter.Configure(cfg, apiBase)
	if cfg.Matter.Enabled && cfg.Matter.Mode == "sidecar" {
		a.log.Infof("matter bridge: sidecar mode (control port %d)", cfg.Matter.ControlPort)
	}

	a.printBanner(cfg)

	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	select {
	case <-sig:
		a.log.Infof("shutting down")
	case err := <-webErr:
		a.log.Errorf("web server failed: %v", err)
		cancel()
		return err
	}

	cancel()
	a.automation.Stop()
	a.filters.Stop()
	a.collector.Stop()
	a.devices.Stop()
	a.matter.Stop()
	shutdownCtx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if a.web != nil {
		_ = a.web.Shutdown(shutdownCtx)
	}
	return nil
}

func (a *App) printBanner(cfg *config.Config) {
	host := cfg.Web.Host
	if host == "0.0.0.0" || host == "" {
		host = "router-ip"
	}
	name := cfg.Router.Name
	if name == "" {
		name = cfg.Matter.DeviceName
	}
	a.log.Infof("router-matter %s on %s (%s), poll every %ds",
		Version, name, cfg.Router.Platform, cfg.Router.PollIntervalSec)
	a.log.Infof("panel: http://%s:%d", host, cfg.Web.Port)
	if cfg.Web.Auth.Mode == "password" && cfg.Web.Auth.PasswordHash == "" {
		a.log.Warnf("admin password is not set yet — open the panel and create it on the first visit")
	}
}

// currentConfig returns the live configuration; engines use it through a
// closure so a reload is visible without re-creating them.
func (a *App) currentConfig() *config.Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

// applyConfig applies a new configuration to every component except the Matter
// sidecar. Restore uses it to update configuration before restarting Matter.
func (a *App) applyConfig(cfg *config.Config) {
	a.mu.Lock()
	a.cfg = cfg
	a.mu.Unlock()

	if a.sink != nil {
		a.sink.SetLevel(logging.ParseLevel(cfg.LogLevel))
	}
	if a.actions != nil {
		a.actions.UpdateConfig(cfg)
	}
	if a.filters != nil {
		a.filters.UpdateConfig(cfg)
	}
	if a.collector != nil {
		a.collector.UpdateConfig(cfg)
	}
	if a.devices != nil {
		a.devices.UpdateConfig(cfg)
	}
	if a.relays != nil {
		a.relays.UpdateConfig(cfg)
	}
	if a.store != nil {
		a.store.SetLimits(cfg.History.MaxSamples, time.Duration(cfg.History.RetainDays)*24*time.Hour)
	}
	if a.backup != nil {
		a.backup.SetMatterStorage(matter.ResolvePath(cfg, cfg.Matter.StoragePath))
	}
	if a.web != nil {
		a.web.Reconfigure(cfg)
	}
}

// reload applies a new configuration to every component.
func (a *App) reload(cfg *config.Config) error {
	a.applyConfig(cfg)
	if a.matter != nil {
		a.matter.Configure(cfg, fmt.Sprintf("http://127.0.0.1:%d", cfg.Web.Port))
	}
	a.log.Infof("configuration reloaded from %s", cfg.Path)
	return nil
}

// restoreBackup restores a backup archive and reloads every component. The
// platform store, history, automation persistence and Matter sidecar are
// reloaded in place so long-lived engines observe restored data.
func (a *App) restoreBackup(name string) (backup.RestoreResult, error) {
	if a.backup == nil {
		return backup.RestoreResult{}, fmt.Errorf("backup manager is not available")
	}
	apiBase := func(cfg *config.Config) string {
		return fmt.Sprintf("http://127.0.0.1:%d", cfg.Web.Port)
	}
	// Stop writers before swapping files, especially the Matter storage tree.
	if a.matter != nil {
		a.matter.StopAndWait(3 * time.Second)
	}
	if a.automation != nil {
		a.automation.Stop()
	}
	resume := func() {
		if a.automation != nil {
			a.automation.Start()
		}
		if a.matter != nil {
			a.matter.Configure(a.currentConfig(), apiBase(a.currentConfig()))
		}
	}
	res, err := a.backup.Restore(name)
	if err != nil {
		resume()
		return res, err
	}
	cfg, err := config.Load(a.opts.ConfigPath)
	if err != nil {
		resume()
		return res, fmt.Errorf("files restored, but config reload failed: %w", err)
	}
	cfg.Path = a.opts.ConfigPath
	// Reload history before applyConfig: applyConfig calls SetLimits, which
	// compacts the in-memory store and would overwrite the restored history
	// file with the pre-restore values.
	if a.store != nil && cfg.History.IsEnabled() {
		historyPath := filepath.Join(filepath.Dir(a.platformPath), "history.jsonl")
		if err := a.store.ReloadHistory(state.PersistOptions{
			Path:       historyPath,
			MaxSamples: cfg.History.MaxSamples,
			MaxAge:     time.Duration(cfg.History.RetainDays) * 24 * time.Hour,
			MaxBytes:   int64(cfg.History.MaxLogBytes),
		}); err != nil {
			resume()
			return res, fmt.Errorf("files restored, but history reload failed: %w", err)
		}
	}
	a.applyConfig(cfg)
	if a.platform != nil {
		if err := a.platform.Reload(); err != nil {
			resume()
			return res, fmt.Errorf("config reloaded, but platform store reload failed: %w", err)
		}
	}
	if a.automation != nil {
		a.automation.ReloadPersistence()
		a.automation.Start()
	}
	if a.backup != nil {
		a.backup.ReloadSettings()
	}
	if a.matter != nil {
		a.matter.Configure(cfg, apiBase(cfg))
	}
	a.log.Infof("backup %s restored from %s", res.Name, a.opts.ConfigPath)
	return res, nil
}

// loadOrCreate loads the config, generating one with defaults on first run.
func loadOrCreate(path string) (*config.Config, bool, error) {
	_, statErr := os.Stat(path)
	fresh := os.IsNotExist(statErr)
	if statErr != nil && !fresh {
		return nil, false, statErr
	}
	if fresh {
		cfg := config.NewEmptyForDisk()
		cfg.Path = path
		cfg.Router.Name = cfg.Matter.DeviceName
		return cfg, true, nil
	}
	cfg, err := config.Load(path)
	if err != nil {
		return nil, false, err
	}
	cfg.Path = path
	if cfg.Web.Auth.Token == "" {
		cfg.Web.Auth.Token = config.RandomToken(24)
		if err := config.Save(cfg, path); err != nil {
			return nil, false, err
		}
	}
	return cfg, false, nil
}

// GeneratePassword returns a readable random password like "k7m2p-q9x4t-3fvbz-h8r2c".
func GeneratePassword() string {
	const alphabet = "abcdefghijkmnopqrstuvwxyz23456789"
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "router-matter-" + hex.EncodeToString([]byte(time.Now().String()))[:8]
	}
	out := make([]byte, 0, 24)
	for i, b := range buf {
		if i > 0 && i%5 == 0 {
			out = append(out, '-')
		}
		out = append(out, alphabet[int(b)%len(alphabet)])
	}
	return string(out)
}

/* ------------------------------------------------------------------ CLI */

// ActionCLI runs a single action and prints its result.
func ActionCLI(configPath, id string) error {
	a, cfg, err := standalone(configPath)
	if err != nil {
		return err
	}
	if cfg.Actions[id] == nil {
		return fmt.Errorf("unknown action %q", id)
	}
	res := a.actions.Run(id, template.Context{Trigger: "cli", Store: a.store})
	out, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(out))
	if !res.OK {
		return fmt.Errorf("action %q failed: %s", id, res.Error)
	}
	return nil
}

// StateCLI polls once and prints the resulting state, optionally filtered.
func StateCLI(configPath, topic string) error {
	a, _, err := standalone(configPath)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	a.collector.PollOnce(ctx)

	out := map[string]any{}
	snapshot := a.store.Snapshot()
	for name, entry := range snapshot {
		if topic == "" || state.Match(topic, name) {
			out[name] = entry.Value
		}
	}
	data, _ := json.MarshalIndent(out, "", "  ")
	fmt.Println(string(data))
	return nil
}

// ValidateCLI prints validation errors and warnings.
func ValidateCLI(configPath string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	errs, warnings := config.Validate(cfg)
	for _, w := range warnings {
		fmt.Println("warning:", w)
	}
	for _, e := range errs {
		fmt.Println("error:", e)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%d validation error(s)", len(errs))
	}
	fmt.Println("configuration is valid")
	return nil
}

// PasswordCLI sets a new admin password (or generates one and prints it).
func PasswordCLI(configPath, password string) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	cfg.Path = configPath
	if password == "" {
		password = GeneratePassword()
	}
	cfg.Web.Auth.Mode = "password"
	cfg.Web.Auth.PasswordHash = web.HashPassword(password)
	if err := config.Save(cfg, configPath); err != nil {
		return err
	}
	fmt.Println("password:", password)
	fmt.Println("written to", configPath)
	return nil
}

type standaloneApp struct {
	store     *state.Store
	actions   *actions.Runner
	collector *collect.Manager
}

func standalone(configPath string) (*standaloneApp, *config.Config, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, nil, err
	}
	if cfg.Web.Auth.Token == "" {
		cfg.Web.Auth.Token = config.RandomToken(24)
	}
	if errs, _ := config.Validate(cfg); len(errs) > 0 {
		return nil, nil, fmt.Errorf("invalid config: %s", strings.Join(errs, "; "))
	}
	sink := logging.NewSink(logging.ParseLevel(cfg.LogLevel))
	store := state.New()
	runner := actions.New(cfg, store, logging.New(sink, "cli"))
	manager := collect.NewManager(cfg, store, logging.New(sink, "cli"))
	return &standaloneApp{store: store, actions: runner, collector: manager}, cfg, nil
}
