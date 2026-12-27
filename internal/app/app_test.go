package app

import (
	"os"
	"path/filepath"
	"testing"

	"router-matter/internal/actions"
	"router-matter/internal/automation"
	"router-matter/internal/backup"
	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/matter"
	"router-matter/internal/platform"
	"router-matter/internal/state"
)

func writeAppTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreBackupReloadsRuntimeState(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config", "config.json")
	platformPath := filepath.Join(root, "data", "platform.json")
	dataDir := filepath.Join(root, "data")
	storage := filepath.Join(dataDir, "matter")

	cfg := config.Default()
	historyEnabled := true
	cfg.History.Enabled = &historyEnabled
	cfg.Matter.Enabled = false
	cfg.Matter.Mode = "off"
	cfg.Matter.StoragePath = "../data/matter"
	cfg.Web.Enabled = true
	cfg.Web.Auth.Token = "test-token"
	cfg.Path = configPath
	if err := config.Save(cfg, configPath); err != nil {
		t.Fatal(err)
	}

	db, err := platform.Open(platformPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(d *platform.Data) error {
		d.Rooms = append(d.Rooms, platform.Room{ID: "before", Name: "Before"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	historyPath := filepath.Join(dataDir, "history.jsonl")
	store, err := state.OpenHistory(state.PersistOptions{Path: historyPath, MaxSamples: 240})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	if !store.Set("sensor.temp", 42, "test") {
		t.Fatal("store.Set did not record a change")
	}
	writeAppTestFile(t, filepath.Join(dataDir, "automation-runs.jsonl"),
		`{"id":"run-1","automationId":"a1","trigger":"manual","ok":true,"ts":1}`+"\n")
	writeAppTestFile(t, filepath.Join(dataDir, "automation-state.json"),
		`{"cooldowns":{"a1":123}}`+"\n")
	writeAppTestFile(t, filepath.Join(storage, "router-matter", "chip.json"), "old-chip")

	sink := logging.NewSink(logging.LevelError)
	log := logging.New(sink, "test")
	runner := actions.New(cfg, store, log)

	a := &App{
		opts:         Options{ConfigPath: configPath},
		cfg:          cfg,
		sink:         sink,
		log:          log,
		store:        store,
		actions:      runner,
		platformPath: platformPath,
		platform:     db,
	}
	a.matter = matter.New(cfg, store, log)
	a.automation = automation.New(store, runner, db, a.currentConfig, log)
	a.backup = backup.New(filepath.Join(dataDir, "backups"), configPath, platformPath, "test")
	a.backup.SetStore(db)
	a.backup.SetMatterStorage(matter.ResolvePath(cfg, cfg.Matter.StoragePath))
	if a.backup.Settings().Auto {
		t.Fatal("auto backup unexpectedly enabled")
	}
	if _, err := a.backup.UpdateSettings(true, 6, 4); err != nil {
		t.Fatal(err)
	}
	a.automation.Start()
	defer a.automation.Stop()

	meta, err := a.backup.Create()
	if err != nil {
		t.Fatal(err)
	}

	// Mutate everything after the backup.
	if !store.Set("sensor.temp", 99, "test") {
		t.Fatal("store.Set did not record the second change")
	}
	writeAppTestFile(t, filepath.Join(dataDir, "automation-runs.jsonl"),
		`{"id":"run-2","automationId":"a2","trigger":"manual","ok":true,"ts":2}`+"\n")
	a.automation.Stop()
	a.automation.ReloadPersistence()
	a.automation.Start()
	// Automation history should come from the mutated file before the restore.
	// (The engine is started again later by restoreBackup.)
	a.automation.Stop()
	if before := a.automation.Runs(10); len(before) == 0 || before[0].ID != "run-2" {
		t.Fatalf("automation runs before restore = %+v", before)
	}
	writeAppTestFile(t, filepath.Join(storage, "router-matter", "chip.json"), "new-chip")
	a.automation.Start()
	if _, err := a.backup.UpdateSettings(false, 24, 9); err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(d *platform.Data) error {
		d.Rooms = append(d.Rooms, platform.Room{ID: "after", Name: "After"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changed := *cfg
	changed.Router.Name = "changed"
	if err := config.Save(&changed, configPath); err != nil {
		t.Fatal(err)
	}
	// The runtime still uses the old config until the restore reloads it.
	a.applyConfig(&changed)

	res, err := a.restoreBackup(meta.Name)
	if err != nil {
		t.Fatalf("restoreBackup: %v", err)
	}
	if !res.PlatformRestored || !res.HistoryRestored || !res.AutomationRestored || !res.MatterRestored {
		t.Fatalf("restore result = %+v", res)
	}

	if got := a.currentConfig().Router.Name; got == "changed" {
		t.Fatalf("config was not reloaded (name=%q)", got)
	}
	if got, _ := store.Get("sensor.temp"); got != float64(42) {
		t.Fatalf("history value after restore = %v, want 42", got)
	}
	runs := a.automation.Runs(10)
	if len(runs) == 0 || runs[0].ID != "run-1" {
		t.Fatalf("automation runs after restore = %+v", runs)
	}
	settings := a.backup.Settings()
	if !settings.Auto || settings.IntervalHours != 6 || settings.Keep != 4 {
		t.Fatalf("backup settings after restore = %+v", settings)
	}
	rooms := map[string]bool{}
	for _, room := range db.Snapshot().Rooms {
		rooms[room.ID] = true
	}
	if rooms["after"] || !rooms["before"] {
		t.Fatalf("platform rooms after restore = %v", rooms)
	}
	data, err := os.ReadFile(filepath.Join(storage, "router-matter", "chip.json"))
	if err != nil || string(data) != "old-chip" {
		t.Fatalf("matter storage after restore = %q, %v", data, err)
	}
	// History persistence must be attached again after the reload.
	if !store.Set("sensor.temp", float64(7), "test") {
		t.Fatal("store.Set failed after restore")
	}
	if got, _ := store.Get("sensor.temp"); got != float64(7) {
		t.Fatalf("state value after post-restore update = %v", got)
	}
}
