package diagnostics

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"router-matter/internal/backup"
	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/platform"
	"router-matter/internal/state"
)

func TestHealthSystemSelfTestLogs(t *testing.T) {
	root := t.TempDir()
	db, err := platform.Open(filepath.Join(root, "data", "platform.json"))
	if err != nil {
		t.Fatal(err)
	}
	st := state.New()
	cfg := config.Default()
	sink := logging.NewSink(logging.LevelInfo)
	log := logging.New(sink, "test")
	log.Infof("diagnostics test entry")
	cfgPath := filepath.Join(root, "config", "config.json")
	if err := config.Save(cfg, cfgPath); err != nil {
		t.Fatal(err)
	}
	bm := backup.New(filepath.Join(root, "data", "backups"), cfgPath, db.Path(), "test")

	eng := New(Options{
		Version: "test", Started: time.Now().Add(-2 * time.Second),
		ConfigPath: cfgPath, Config: func() *config.Config { return cfg },
		DataDir: filepath.Join(root, "data"), State: st, Platform: db, Backup: bm, Sink: sink,
	})

	health := eng.Health()
	if !health.OK || health.Status != "ok" {
		t.Fatalf("health = %+v", health)
	}
	if health.UptimeSec < 2 {
		t.Fatalf("uptime = %d", health.UptimeSec)
	}
	names := map[string]bool{}
	for _, c := range health.Checks {
		names[c.Name] = true
	}
	for _, want := range []string{"config", "platform", "state"} {
		if !names[want] {
			t.Errorf("health missing check %q: %+v", want, health.Checks)
		}
	}

	sys := eng.System()
	if sys.Hostname == "" || sys.NumCPU == 0 || sys.GoVersion == "" || sys.PID == 0 {
		t.Fatalf("system = %+v", sys)
	}
	if sys.Counts["devices"] != 0 || sys.Counts["topics"] != 0 || sys.Counts["rooms"] != 0 {
		t.Fatalf("counts = %+v", sys.Counts)
	}
	if sys.PlatformPath == "" || sys.BackupDir == "" {
		t.Fatalf("paths missing: %+v", sys)
	}

	report := eng.SelfTest()
	if !report.OK || len(report.Checks) < 4 {
		t.Fatalf("selftest = %+v", report)
	}
	for _, c := range report.Checks {
		if !c.OK {
			t.Errorf("selftest check failed: %+v", c)
		}
	}
	if v, ok := st.Get("router.system.selftest"); ok {
		t.Fatalf("selftest left state behind: %v", v)
	}

	logs := eng.Logs(10)
	if len(logs) == 0 || !strings.Contains(logs[len(logs)-1].Message, "diagnostics test entry") {
		t.Fatalf("logs = %+v", logs)
	}
	if lines := eng.MatterLogs(); len(lines) != 0 {
		t.Fatalf("matter logs = %v", lines)
	}

	// Missing configuration is reported as an error state.
	empty := New(Options{Version: "test"})
	h := empty.Health()
	if h.OK || h.Status != "error" {
		t.Fatalf("empty health = %+v", h)
	}
	if r := empty.SelfTest(); r.OK {
		t.Fatalf("empty selftest = %+v", r)
	}
}
