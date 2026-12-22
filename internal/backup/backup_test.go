package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
