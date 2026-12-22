// Package diagnostics implements the Diagnostics subsystem: health checks,
// system information, self-tests and log access. All checks inspect real
// runtime state.
package diagnostics

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"router-matter/internal/backup"
	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/httpengine"
	"router-matter/internal/logging"
	"router-matter/internal/matter"
	"router-matter/internal/platform"
	"router-matter/internal/state"
)

// Check is the outcome of one diagnostic check.
type Check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
	MS     int64  `json:"ms,omitempty"`
}

// HealthReport is returned by Health.
type HealthReport struct {
	OK        bool     `json:"ok"`
	Status    string   `json:"status"` // ok | degraded | error
	Version   string   `json:"version"`
	UptimeSec int      `json:"uptimeSec"`
	TS        int64    `json:"ts"`
	Checks    []Check  `json:"checks"`
	Warnings  []string `json:"warnings,omitempty"`
}

// MemoryInfo is a snapshot of Go runtime memory usage.
type MemoryInfo struct {
	AllocBytes uint64 `json:"allocBytes"`
	HeapBytes  uint64 `json:"heapBytes"`
	SysBytes   uint64 `json:"sysBytes"`
	NumGC      uint32 `json:"numGC"`
	Goroutines int    `json:"goroutines"`
}

// DiskInfo describes filesystem usage of the data directory.
type DiskInfo struct {
	Path        string  `json:"path"`
	TotalBytes  uint64  `json:"totalBytes"`
	FreeBytes   uint64  `json:"freeBytes"`
	UsedPercent float64 `json:"usedPercent"`
}

// SystemInfo is returned by System.
type SystemInfo struct {
	Hostname     string         `json:"hostname"`
	OS           string         `json:"os"`
	Arch         string         `json:"arch"`
	NumCPU       int            `json:"numCpu"`
	GoVersion    string         `json:"goVersion"`
	PID          int            `json:"pid"`
	Version      string         `json:"version"`
	StartedAt    string         `json:"startedAt,omitempty"`
	UptimeSec    int            `json:"uptimeSec"`
	Memory       MemoryInfo     `json:"memory"`
	LoadAvg      []float64      `json:"loadAvg,omitempty"`
	Disk         *DiskInfo      `json:"disk,omitempty"`
	ConfigPath   string         `json:"configPath,omitempty"`
	PlatformPath string         `json:"platformPath,omitempty"`
	BackupDir    string         `json:"backupDir,omitempty"`
	Counts       map[string]int `json:"counts,omitempty"`
}

// SelfTestReport is returned by SelfTest.
type SelfTestReport struct {
	OK     bool    `json:"ok"`
	TS     int64   `json:"ts"`
	MS     int64   `json:"ms"`
	Checks []Check `json:"checks"`
}

// Options wires the engine to the running application.
type Options struct {
	Version    string
	Started    time.Time
	ConfigPath string
	Config     func() *config.Config
	DataDir    string
	State      *state.Store
	Platform   *platform.Store
	Devices    *devices.Manager
	Matter     *matter.Manager
	HTTP       *httpengine.Engine
	Backup     *backup.Manager
	Sink       *logging.Sink
}

// Engine answers diagnostic queries.
type Engine struct {
	opts Options
}

func New(opts Options) *Engine { return &Engine{opts: opts} }

func (e *Engine) cfg() *config.Config {
	if e.opts.Config == nil {
		return nil
	}
	return e.opts.Config()
}

// Health inspects the runtime state of every core subsystem.
func (e *Engine) Health() HealthReport {
	now := time.Now()
	report := HealthReport{Version: e.opts.Version, TS: now.UnixMilli(), Checks: make([]Check, 0, 6)}
	if !e.opts.Started.IsZero() {
		report.UptimeSec = int(now.Sub(e.opts.Started).Seconds())
	}
	coreFailed := false
	degraded := false

	add := func(name string, ok bool, detail string, started time.Time) {
		report.Checks = append(report.Checks, Check{Name: name, OK: ok, Detail: detail, MS: time.Since(started).Milliseconds()})
		if !ok {
			degraded = true
			switch name {
			case "config", "platform", "state":
				coreFailed = true
			}
		}
	}

	t := now
	cfg := e.cfg()
	if cfg == nil {
		add("config", false, "configuration is not loaded", t)
	} else {
		errs, warns := config.Validate(cfg)
		report.Warnings = append(report.Warnings, warns...)
		if len(errs) > 0 {
			add("config", false, strings.Join(errs, "; "), t)
		} else {
			add("config", true, fmt.Sprintf("%d device(s), %d endpoint(s), %d action(s)", len(cfg.Devices), len(cfg.Endpoints), len(cfg.Actions)), t)
		}
	}

	if e.opts.Platform == nil {
		add("platform", false, "platform store is not available", t)
	} else {
		warns := e.opts.Platform.Warnings()
		report.Warnings = append(report.Warnings, warns...)
		snap := e.opts.Platform.Snapshot()
		detail := fmt.Sprintf("%d room(s), %d automation(s), %d plugin(s), %d api key(s)", len(snap.Rooms), len(snap.Automations), len(snap.Plugins), len(snap.APIKeys))
		if len(warns) > 0 {
			add("platform", false, strings.Join(warns, "; "), t)
		} else {
			add("platform", true, detail, t)
		}
	}

	if e.opts.State == nil {
		add("state", false, "state store is not available", t)
	} else {
		snap := e.opts.State.Snapshot()
		updated := e.opts.State.UpdatedAt()
		detail := fmt.Sprintf("%d topic(s)", len(snap))
		if updated > 0 {
			detail += fmt.Sprintf(", last update %s", time.UnixMilli(updated).Format(time.RFC3339))
		}
		add("state", true, detail, t)
	}

	if e.opts.Devices != nil {
		statuses := e.opts.Devices.Snapshot()
		failing := 0
		for _, st := range statuses {
			if st.LastError != "" {
				failing++
			}
		}
		if failing > 0 {
			add("devices", false, fmt.Sprintf("%d polled device(s), %d failing", len(statuses), failing), t)
		} else {
			add("devices", true, fmt.Sprintf("%d polled device(s), no errors", len(statuses)), t)
		}
	}

	if e.opts.Matter != nil {
		st := e.opts.Matter.Status()
		stateText, _ := st["state"].(string)
		enabled, _ := st["enabled"].(bool)
		switch {
		case !enabled:
			add("matter", true, "bridge is disabled in configuration", t)
		case stateText == "running":
			add("matter", true, fmt.Sprintf("sidecar pid %v", st["pid"]), t)
		default:
			detail := "state: " + stateText
			if msg, _ := st["lastError"].(string); msg != "" {
				detail += ": " + msg
			}
			add("matter", false, detail, t)
		}
	}

	if e.opts.HTTP != nil {
		stats := e.opts.HTTP.Stats()
		detail := fmt.Sprintf("%d request(s), %d failure(s)", stats.Requests, stats.Failures)
		add("http", true, detail, t)
	}

	if e.opts.Sink != nil {
		if lvl := e.opts.Sink.Level(); lvl == logging.LevelError {
			add("logging", true, "level error (ring buffer active)", t)
		} else {
			add("logging", true, "level "+strings.ToLower(lvl.String()), t)
		}
	}

	report.OK = !degraded
	switch {
	case coreFailed:
		report.Status = "error"
	case degraded:
		report.Status = "degraded"
	default:
		report.Status = "ok"
	}
	return report
}

func readLoadAvg() []float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return nil
	}
	out := make([]float64, 0, 3)
	for _, f := range fields[:3] {
		v, err := strconv.ParseFloat(f, 64)
		if err != nil {
			return nil
		}
		out = append(out, v)
	}
	return out
}

// System returns process, host and configuration information.
func (e *Engine) System() SystemInfo {
	now := time.Now()
	host, _ := os.Hostname()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	info := SystemInfo{
		Hostname:  host,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		NumCPU:    runtime.NumCPU(),
		GoVersion: runtime.Version(),
		PID:       os.Getpid(),
		Version:   e.opts.Version,
		Memory: MemoryInfo{
			AllocBytes: mem.Alloc, HeapBytes: mem.HeapAlloc, SysBytes: mem.Sys,
			NumGC: mem.NumGC, Goroutines: runtime.NumGoroutine(),
		},
		LoadAvg:    readLoadAvg(),
		ConfigPath: e.opts.ConfigPath,
		Counts:     map[string]int{},
	}
	if cfg := e.cfg(); cfg != nil {
		info.Counts["devices"] = len(cfg.Devices)
		info.Counts["endpoints"] = len(cfg.Endpoints)
		info.Counts["actions"] = len(cfg.Actions)
		info.Counts["filters"] = len(cfg.Filters)
		info.Counts["buttons"] = len(cfg.Buttons)
		for _, d := range cfg.Devices {
			info.Counts["sensors"] += len(d.Sensors)
			info.Counts["controls"] += len(d.Controls)
		}
	}
	if e.opts.Platform != nil {
		info.PlatformPath = e.opts.Platform.Path()
		snap := e.opts.Platform.Snapshot()
		info.Counts["rooms"] = len(snap.Rooms)
		info.Counts["automations"] = len(snap.Automations)
		info.Counts["plugins"] = len(snap.Plugins)
		info.Counts["apiKeys"] = len(snap.APIKeys)
		info.Counts["relayGroups"] = len(snap.RelayGroups)
		info.Counts["securityEvents"] = len(snap.SecurityLog)
	}
	if e.opts.State != nil {
		info.Counts["topics"] = len(e.opts.State.Snapshot())
	}
	if e.opts.Matter != nil {
		st := e.opts.Matter.Status()
		if running, _ := st["running"].(bool); running {
			info.Counts["matterSidecarRunning"] = 1
		}
	}
	if !e.opts.Started.IsZero() {
		info.StartedAt = e.opts.Started.Format(time.RFC3339)
		info.UptimeSec = int(now.Sub(e.opts.Started).Seconds())
	}
	if e.opts.Backup != nil {
		info.BackupDir = e.opts.Backup.Dir()
	}
	diskPath := e.opts.DataDir
	if diskPath == "" && e.opts.Platform != nil {
		diskPath = filepath.Dir(e.opts.Platform.Path())
	}
	if diskPath != "" {
		if disk, ok := diskUsage(diskPath); ok {
			info.Disk = &disk
		}
	}
	return info
}

// SelfTest runs non-destructive active checks against every wired subsystem.
func (e *Engine) SelfTest() SelfTestReport {
	start := time.Now()
	report := SelfTestReport{TS: start.UnixMilli(), Checks: make([]Check, 0, 8)}
	allOK := true
	add := func(name string, ok bool, detail string, t time.Time) {
		report.Checks = append(report.Checks, Check{Name: name, OK: ok, Detail: detail, MS: time.Since(t).Milliseconds()})
		if !ok {
			allOK = false
		}
	}

	t := time.Now()
	cfg := e.cfg()
	if cfg == nil {
		add("config", false, "configuration is not loaded", t)
	} else {
		errs, _ := config.Validate(cfg)
		if len(errs) > 0 {
			add("config", false, strings.Join(errs, "; "), t)
		} else {
			add("config", true, "configuration passes validation", t)
		}
	}

	t = time.Now()
	if e.opts.Platform == nil {
		add("platform", false, "platform store is not available", t)
	} else {
		err := e.opts.Platform.Update(func(d *platform.Data) error { return nil })
		if err != nil {
			add("platform", false, "write failed: "+err.Error(), t)
		} else {
			_ = e.opts.Platform.Snapshot()
			add("platform", true, "read/write round-trip succeeded", t)
		}
	}

	t = time.Now()
	if e.opts.State == nil {
		add("state", false, "state store is not available", t)
	} else {
		topic := "router.system.selftest"
		value := fmt.Sprintf("selftest-%d", start.UnixNano())
		e.opts.State.Set(topic, value, "selftest")
		got, ok := e.opts.State.Get(topic)
		e.opts.State.Delete(topic)
		if !ok || got != value {
			add("state", false, "state write/read/delete round-trip failed", t)
		} else {
			add("state", true, "state write/read/delete round-trip succeeded", t)
		}
	}

	t = time.Now()
	if e.opts.HTTP != nil {
		stats := e.opts.HTTP.Stats()
		detail := fmt.Sprintf("engine responds (%d completed request(s))", stats.Requests)
		detail += fmt.Sprintf(", %d queue(s)", len(stats.Queues))
		add("http", true, detail, t)
	}

	t = time.Now()
	if e.opts.Devices != nil {
		statuses := e.opts.Devices.Snapshot()
		add("devices", true, fmt.Sprintf("polling manager responds (%d device status entry/entries)", len(statuses)), t)
	}

	t = time.Now()
	if e.opts.Matter != nil {
		st := e.opts.Matter.Status()
		if _, ok := st["state"]; ok {
			add("matter", true, fmt.Sprintf("supervisor state: %v", st["state"]), t)
		} else {
			add("matter", false, "supervisor returned no state", t)
		}
	}

	t = time.Now()
	if e.opts.Backup != nil {
		dir := e.opts.Backup.Dir()
		err := os.MkdirAll(dir, 0o755)
		if err == nil {
			tmp, err2 := os.CreateTemp(dir, ".selftest-*")
			if err2 == nil {
				name := tmp.Name()
				_, werr := tmp.WriteString("ok")
				cerr := tmp.Close()
				rerr := os.Remove(name)
				if werr != nil || cerr != nil || rerr != nil {
					err = fmt.Errorf("write/remove probe failed")
				}
			} else {
				err = err2
			}
		}
		if err != nil {
			add("backup", false, "backup directory is not writable: "+err.Error(), t)
		} else {
			add("backup", true, "backup directory "+dir+" is writable", t)
		}
	}

	report.OK = allOK
	report.MS = time.Since(start).Milliseconds()
	return report
}

// Logs returns recent application log entries (oldest first, at most limit).
func (e *Engine) Logs(limit int) []logging.Entry {
	if e.opts.Sink == nil {
		return []logging.Entry{}
	}
	entries := e.opts.Sink.Recent(limit)
	if entries == nil {
		return []logging.Entry{}
	}
	return entries
}

// MatterLogs returns the recent sidecar process output.
func (e *Engine) MatterLogs() []string {
	if e.opts.Matter == nil {
		return []string{}
	}
	st := e.opts.Matter.Status()
	if lines, ok := st["logTail"].([]string); ok {
		return lines
	}
	return []string{}
}
