package backup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/platform"
)

func setupFiles(t *testing.T, root string) (string, string) {
	t.Helper()
	configPath := filepath.Join(root, "config", "config.json")
	platformPath := filepath.Join(root, "data", "platform.json")
	cfg := config.Default()
	if err := config.Save(cfg, configPath); err != nil {
		t.Fatalf("save config: %v", err)
	}
	db, err := platform.Open(platformPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(d *platform.Data) error {
		d.Rooms = append(d.Rooms, platform.Room{ID: "kitchen", Name: "Kitchen"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return configPath, platformPath
}

func TestBackupCreateRestoreImportDelete(t *testing.T) {
	root := t.TempDir()
	configPath, platformPath := setupFiles(t, root)
	origCfg, _ := os.ReadFile(configPath)
	origPlatform, _ := os.ReadFile(platformPath)

	dir := filepath.Join(root, "data", "backups")
	m := New(dir, configPath, platformPath, "test-version")
	meta, err := m.Create()
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Valid || !strings.HasPrefix(meta.Name, "backup-") || len(meta.Files) != 2 || meta.AppVersion != "test-version" {
		t.Fatalf("meta = %+v", meta)
	}
	list := m.List()
	if len(list) != 1 || list[0].Name != meta.Name || !list[0].Valid || len(list[0].Files) != 2 {
		t.Fatalf("list = %+v", list)
	}
	path, err := m.Path(meta.Name)
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := ReadArchiveBytes(archiveBytes)
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Format != Format || manifest.Version != ManifestVersion || len(manifest.Files) != 2 {
		t.Fatalf("manifest = %+v", manifest)
	}

	// Change both live files, then restore the backup.
	cfg := config.Default()
	cfg.Router.Name = "Changed"
	if err := config.Save(cfg, configPath); err != nil {
		t.Fatal(err)
	}
	db, err := platform.Open(platformPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Update(func(d *platform.Data) error {
		d.Rooms = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Restore(meta.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !res.PlatformRestored || len(res.Files) != 2 || res.ConfigPath != configPath {
		t.Fatalf("restore result = %+v", res)
	}
	gotCfg, _ := os.ReadFile(configPath)
	gotPlatform, _ := os.ReadFile(platformPath)
	if !bytes.Equal(gotCfg, origCfg) || !bytes.Equal(gotPlatform, origPlatform) {
		t.Fatalf("restored files differ from backup")
	}
	matches, _ := filepath.Glob(configPath + ".pre-restore-*")
	if len(matches) == 0 {
		t.Fatal("expected a pre-restore copy of the previous config")
	}

	// Import accepts a valid archive under a safe file name.
	imported, err := m.Import(bytes.NewReader(archiveBytes), "uploaded.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	if !imported.Valid || imported.Name != "uploaded.tar.gz" || !imported.Imported {
		t.Fatalf("imported = %+v", imported)
	}
	if _, err := m.Import(bytes.NewReader(archiveBytes), "../../evil.tar.gz"); err != nil {
		t.Fatalf("hostile file name should be sanitized, got %v", err)
	}
	for _, entry := range m.List() {
		if strings.Contains(entry.Name, "..") || strings.ContainsAny(entry.Name, `/\`) {
			t.Fatalf("unsafe name stored: %q", entry.Name)
		}
	}
	if _, err := m.Import(bytes.NewReader([]byte("not an archive")), "bad.tar.gz"); err == nil {
		t.Fatal("expected corrupt import to fail")
	}
	// Tampered content fails the checksum check.
	tampered := bytes.Replace(archiveBytes, []byte("kitchen"), []byte("kittchen"), 1)
	if bytes.Equal(tampered, archiveBytes) {
		// Gzip compresses the payload, so replacement may not match; force a
		// corrupt byte instead.
		tampered = append([]byte{}, archiveBytes...)
		tampered[len(tampered)/2] ^= 0xff
	}
	if _, err := m.Import(bytes.NewReader(tampered), "tampered.tar.gz"); err == nil {
		t.Fatal("expected tampered import to fail")
	}

	// Unsafe names are rejected for path/delete.
	if _, err := m.Path("../config/config.json"); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("expected invalid name error, got %v", err)
	}
	if err := m.Delete("../x.tar.gz"); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("expected invalid name error, got %v", err)
	}
	if err := m.Delete(meta.Name); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Path(meta.Name); err == nil {
		t.Fatal("deleted backup still reachable")
	}
}

func TestBackupRotationAndCorruptList(t *testing.T) {
	root := t.TempDir()
	configPath, platformPath := setupFiles(t, root)
	dir := filepath.Join(root, "data", "backups")
	m := New(dir, configPath, platformPath, "v")
	m.SetKeep(2)
	first, err := m.Create()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(); err != nil {
		t.Fatal(err)
	}
	list := m.List()
	if len(list) != 2 {
		t.Fatalf("rotation kept %d backups, want 2: %+v", len(list), list)
	}
	for _, item := range list {
		if item.Name == first.Name {
			t.Fatalf("oldest backup %s was not rotated out", first.Name)
		}
	}
	// A corrupt file in the directory is reported, not hidden.
	if err := os.WriteFile(filepath.Join(dir, "broken.tar.gz"), []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range m.List() {
		if item.Name == "broken.tar.gz" {
			found = true
			if item.Valid || item.Error == "" {
				t.Fatalf("corrupt backup reported as valid: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("corrupt archive missing from List")
	}
}

func makeManifest(version int, files map[string][]byte) Manifest {
	manifest := Manifest{Format: Format, Version: version, CreatedAt: time.Now().UnixMilli(), AppVersion: "test"}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		manifest.Files = append(manifest.Files, ManifestFile{
			Name: name, Size: int64(len(files[name])), SHA256: sha256Hex(files[name]),
		})
	}
	return manifest
}

func writeTestArchive(t *testing.T, dir, name string, manifest Manifest, files map[string][]byte) {
	t.Helper()
	data, err := buildArchive(manifest, files)
	if err != nil {
		t.Fatalf("build archive: %v", err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func TestBackupExtendedDataAndMatterRoundTrip(t *testing.T) {
	root := t.TempDir()
	configPath, platformPath := setupFiles(t, root)
	dataDir := filepath.Join(root, "data")
	storage := filepath.Join(dataDir, "matter")

	origHistory := "{\"ts\":1,\"topic\":\"sensor.temp\",\"value\":21.5,\"sample\":true}\n"
	origRuns := "{\"id\":\"run-1\",\"automationId\":\"auto-1\",\"ok\":true}\n"
	origState := "{\"cooldowns\":{\"auto-1\":123}}\n"
	writeTestFile(t, filepath.Join(dataDir, "history.jsonl"), origHistory)
	writeTestFile(t, filepath.Join(dataDir, "automation-runs.jsonl"), origRuns)
	writeTestFile(t, filepath.Join(dataDir, "automation-state.json"), origState)
	writeTestFile(t, filepath.Join(storage, "matter.lock"), "lock")
	writeTestFile(t, filepath.Join(storage, "matter.pid"), "1234")
	writeTestFile(t, filepath.Join(storage, "router-matter", "chip.json"), "{\"chip\":true}")
	writeTestFile(t, filepath.Join(storage, "router-matter", "nested", "secret.bin"), "secret")

	dir := filepath.Join(dataDir, "backups")
	m := New(dir, configPath, platformPath, "test-version")
	m.SetMatterStorage(storage)
	meta, err := m.Create()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, f := range meta.Files {
		names[f.Name] = true
	}
	for _, want := range []string{
		entryConfig, entryPlatform, entryHistory, entryAutoRuns, entryAutoState,
		"matter/router-matter/chip.json", "matter/router-matter/nested/secret.bin",
	} {
		if !names[want] {
			t.Fatalf("backup is missing %q: %v", want, names)
		}
	}
	for _, unwanted := range []string{"matter/matter.lock", "matter/matter.pid"} {
		if names[unwanted] {
			t.Fatalf("backup must skip transient file %q", unwanted)
		}
	}

	// Mutate everything that the archive covers.
	writeTestFile(t, filepath.Join(dataDir, "history.jsonl"), "changed\n")
	writeTestFile(t, filepath.Join(dataDir, "automation-runs.jsonl"), "")
	writeTestFile(t, filepath.Join(dataDir, "automation-state.json"), "{}\n")
	writeTestFile(t, filepath.Join(storage, "router-matter", "chip.json"), "changed")
	writeTestFile(t, filepath.Join(storage, "router-matter", "nested", "secret.bin"), "changed")
	writeTestFile(t, filepath.Join(storage, "router-matter", "extra.json"), "extra")

	res, err := m.Restore(meta.Name)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HistoryRestored || !res.AutomationRestored || !res.MatterRestored || !res.PlatformRestored {
		t.Fatalf("restore result flags = %+v", res)
	}
	if res.MatterFiles != 2 || res.MatterStoragePath != storage {
		t.Fatalf("restore result matter = %+v", res)
	}
	if got := readTestFile(t, filepath.Join(dataDir, "history.jsonl")); got != origHistory {
		t.Fatalf("history = %q", got)
	}
	if got := readTestFile(t, filepath.Join(dataDir, "automation-runs.jsonl")); got != origRuns {
		t.Fatalf("runs = %q", got)
	}
	if got := readTestFile(t, filepath.Join(dataDir, "automation-state.json")); got != origState {
		t.Fatalf("state = %q", got)
	}
	if got := readTestFile(t, filepath.Join(storage, "router-matter", "chip.json")); got != "{\"chip\":true}" {
		t.Fatalf("matter chip = %q", got)
	}
	if _, err := os.Stat(filepath.Join(storage, "router-matter", "extra.json")); !os.IsNotExist(err) {
		t.Fatalf("stale Matter file survived restore: %v", err)
	}
	// The old storage tree is preserved as a pre-restore directory.
	prev, _ := filepath.Glob(storage + ".pre-restore-*")
	if len(prev) != 1 {
		t.Fatalf("pre-restore Matter directories = %v", prev)
	}
	if got := readTestFile(t, filepath.Join(prev[0], "router-matter", "extra.json")); got != "extra" {
		t.Fatalf("previous Matter storage content = %q", got)
	}
	// No staging directories are left behind.
	leftovers, _ := filepath.Glob(filepath.Join(dataDir, ".matter-restore-*"))
	if len(leftovers) != 0 {
		t.Fatalf("Matter staging directories left behind: %v", leftovers)
	}
	// Pre-restore copies of the data files are kept.
	for _, file := range []string{"history.jsonl", "automation-runs.jsonl", "automation-state.json"} {
		matches, _ := filepath.Glob(filepath.Join(dataDir, file+".pre-restore-*"))
		if len(matches) == 0 {
			t.Fatalf("no pre-restore copy for %s", file)
		}
	}

	// A backup containing Matter storage is rejected when the configured
	// storage directory does not match the archive's configuration.
	other := filepath.Join(root, "other-matter")
	m2 := New(dir, configPath, platformPath, "test-version")
	m2.SetMatterStorage(other)
	if _, err := m2.Restore(meta.Name); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected storage mismatch error, got %v", err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("mismatched restore created unexpected directory: %v", err)
	}
}

func TestBackupManifestV1CompatibilityAndValidation(t *testing.T) {
	root := t.TempDir()
	configPath, platformPath := setupFiles(t, root)
	cfgData, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	platformData, err := os.ReadFile(platformPath)
	if err != nil {
		t.Fatal(err)
	}
	v1Files := map[string][]byte{entryConfig: cfgData, entryPlatform: platformData}
	dir := filepath.Join(root, "data", "backups")
	m := New(dir, configPath, platformPath, "old")
	writeTestArchive(t, dir, "v1.tar.gz", makeManifest(1, v1Files), v1Files)

	// Corrupt the live files and restore the v1 archive.
	writeTestFile(t, platformPath, `{"version":1,"rooms":[]}`)
	writeTestFile(t, configPath, readTestFile(t, configPath))
	res, err := m.Restore("v1.tar.gz")
	if err != nil {
		t.Fatalf("v1 restore failed: %v", err)
	}
	if !res.PlatformRestored || res.HistoryRestored || res.AutomationRestored || res.MatterRestored {
		t.Fatalf("v1 restore result = %+v", res)
	}
	if !bytes.Equal([]byte(readTestFile(t, platformPath)), platformData) {
		t.Fatal("v1 restore did not restore platform data")
	}
	if list := m.List(); len(list) != 1 || !list[0].Valid || list[0].Name != "v1.tar.gz" {
		t.Fatalf("v1 listed = %+v", list)
	}

	// A version 1 manifest may not list data files or Matter files.
	badV1 := map[string][]byte{entryConfig: cfgData, entryHistory: []byte("{}\n")}
	data, err := buildArchive(makeManifest(1, badV1), badV1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadArchiveBytes(data); err == nil {
		t.Fatal("v1 archive with data/history.jsonl was accepted")
	}
	badV1Matter := map[string][]byte{entryConfig: cfgData, "matter/router-matter/chip.json": []byte("{}")}
	data, err = buildArchive(makeManifest(1, badV1Matter), badV1Matter)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadArchiveBytes(data); err == nil {
		t.Fatal("v1 archive with Matter files was accepted")
	}

	// Invalid JSON in data files is rejected at import time.
	for name, content := range map[string]string{
		entryHistory:   "not json\n",
		entryAutoRuns:  "{\"id\":\"ok\"}\n{oops\n",
		entryAutoState: "[]",
	} {
		files := map[string][]byte{entryConfig: cfgData, name: []byte(content)}
		archive, err := buildArchive(makeManifest(2, files), files)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := m.Import(bytes.NewReader(archive), "bad-data.tar.gz"); err == nil {
			t.Fatalf("invalid %s was accepted", name)
		}
	}

	// Matter entries must stay below matter/ and use safe path components.
	for _, bad := range []string{
		"matter/", "matter/../evil", "matter/a/../../evil", "matter//x",
		"matter/./x", "matter/a\\b", "matter/CON", "matter/x/COM1.txt", "matter/a:b",
		"matter/trailing.", "matter/trailing ", "other/file",
	} {
		if validMatterName(bad) {
			t.Errorf("validMatterName(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"matter/chip.json", "matter/router-matter/nested/secret.bin"} {
		if !validMatterName(good) {
			t.Errorf("validMatterName(%q) = false, want true", good)
		}
	}
}

func TestBackupRejectsUnsafeMatterTargetAndOversizedFiles(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "config", "config.json")
	platformPath := filepath.Join(root, "data", "platform.json")
	dataDir := filepath.Join(root, "data")
	if err := safeMatterTarget(filepath.Join(root, "data", "matter"), configPath, platformPath, dataDir); err != nil {
		t.Fatalf("valid Matter target rejected: %v", err)
	}
	for _, target := range []string{
		root,
		filepath.Join(root, "config"),
		filepath.Join(root, "config", "config.json"),
		dataDir,
	} {
		if err := safeMatterTarget(target, configPath, platformPath, dataDir); err == nil {
			t.Errorf("unsafe Matter target %q was accepted", target)
		}
	}

	configPath, platformPath = setupFiles(t, root)
	storage := filepath.Join(root, "data", "matter")
	big := bytes.Repeat([]byte("x"), maxFileBytes+1)
	writeTestFile(t, filepath.Join(storage, "router-matter", "huge.bin"), string(big))
	m := New(filepath.Join(root, "data", "backups"), configPath, platformPath, "v")
	m.SetMatterStorage(storage)
	if _, err := m.Create(); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatalf("oversized Matter file error = %v", err)
	}
}

func TestBackupSettingsAndScheduler(t *testing.T) {
	root := t.TempDir()
	configPath, platformPath := setupFiles(t, root)
	db, err := platform.Open(platformPath)
	if err != nil {
		t.Fatal(err)
	}
	m := New(filepath.Join(root, "data", "backups"), configPath, platformPath, "v")
	m.SetStore(db)

	if view := m.SettingsView(); view.Auto || view.IntervalHours != 24 || view.Keep != 10 || view.NextAutoAt != 0 {
		t.Fatalf("default settings = %+v", view)
	}
	if _, err := m.UpdateSettings(true, 0, 10); err == nil {
		t.Fatal("interval 0 accepted")
	}
	if _, err := m.UpdateSettings(true, 24, 0); err == nil {
		t.Fatal("keep 0 accepted")
	}
	view, err := m.UpdateSettings(true, 6, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !view.Auto || view.IntervalHours != 6 || view.Keep != 3 || view.NextAutoAt == 0 {
		t.Fatalf("updated settings = %+v", view)
	}
	if got := db.Snapshot().Backup; !got.Auto || got.IntervalHours != 6 || got.Keep != 3 {
		t.Fatalf("persisted settings = %+v", got)
	}

	// Force the schedule to be due and run the scheduler until it creates an
	// automatic backup.
	due := time.Now().Add(-7 * time.Hour).UnixMilli()
	if err := db.Update(func(d *platform.Data) error {
		d.Backup.LastAutoAt = due
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.ReloadSettings()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go m.RunScheduler(ctx)

	deadline := time.Now().Add(5 * time.Second)
	for {
		st := db.Snapshot().Backup
		if st.LastAutoAt > due {
			if !st.LastOK || st.LastError != "" {
				t.Fatalf("auto backup failed: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduler did not run: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if list := m.List(); len(list) == 0 {
		t.Fatal("scheduler did not create a backup archive")
	}
	view = m.SettingsView()
	if view.LastAutoAt == 0 || !view.LastOK || view.NextAutoAt <= time.Now().UnixMilli() {
		t.Fatalf("settings after auto backup = %+v", view)
	}
	events := db.Snapshot().SecurityLog
	foundCreated := false
	for _, ev := range events {
		if ev.Kind == "backup_created" && ev.Actor == "scheduler" && ev.OK {
			foundCreated = true
		}
	}
	if !foundCreated {
		t.Fatalf("scheduler did not log backup_created: %+v", events)
	}

	// A failing automatic backup records the error and a failure event.
	badDir := filepath.Join(root, "bad")
	m2 := New(filepath.Join(badDir, "backups"), filepath.Join(badDir, "missing.json"), filepath.Join(badDir, "platform.json"), "v")
	db2, err := platform.Open(filepath.Join(badDir, "platform.json"))
	if err != nil {
		t.Fatal(err)
	}
	m2.SetStore(db2)
	if _, err := m2.UpdateSettings(true, 1, 1); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	go m2.RunScheduler(ctx2)
	deadline = time.Now().Add(5 * time.Second)
	for {
		st := db2.Snapshot().Backup
		if st.LastAutoAt > 0 {
			if st.LastOK || st.LastError == "" {
				t.Fatalf("failing backup was reported as successful: %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("failing scheduler did not run: %+v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	foundFailed := false
	for _, ev := range db2.Snapshot().SecurityLog {
		if ev.Kind == "backup_auto_failed" && ev.Actor == "scheduler" && !ev.OK {
			foundFailed = true
		}
	}
	if !foundFailed {
		t.Fatalf("missing backup_auto_failed event: %+v", db2.Snapshot().SecurityLog)
	}
}
