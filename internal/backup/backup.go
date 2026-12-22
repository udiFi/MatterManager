// Package backup implements the Backup Manager: consistent tar.gz archives of
// the configuration and the platform store with a SHA-256 manifest, rotation,
// validated import and atomic restore.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/platform"
)

const (
	// Format identifies our archive manifests.
	Format = "router-matter-backup"
	// ManifestVersion is the current manifest schema version.
	ManifestVersion = 1

	entryManifest = "manifest.json"
	entryConfig   = "config/config.json"
	entryPlatform = "platform/platform.json"

	maxArchiveBytes   = 16 << 20
	maxFileBytes      = 4 << 20
	defaultKeep       = 10
	defaultPermission = 0o600
)

var (
	archiveNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.tar\.gz$`)
	ErrInvalidName     = errors.New("invalid backup name")
)

// ManifestFile describes one archived file.
type ManifestFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is stored as manifest.json inside every archive.
type Manifest struct {
	Format     string         `json:"format"`
	Version    int            `json:"version"`
	CreatedAt  int64          `json:"createdAt"`
	AppVersion string         `json:"appVersion,omitempty"`
	Files      []ManifestFile `json:"files"`
}

// Meta describes one backup on disk.
type Meta struct {
	Name       string         `json:"name"`
	Size       int64          `json:"size"`
	CreatedAt  int64          `json:"createdAt,omitempty"`
	AppVersion string         `json:"appVersion,omitempty"`
	Files      []ManifestFile `json:"files,omitempty"`
	Valid      bool           `json:"valid"`
	Imported   bool           `json:"imported,omitempty"`
	Error      string         `json:"error,omitempty"`
}

// RestoreResult reports what Restore wrote.
type RestoreResult struct {
	Name             string   `json:"name"`
	RestoredAt       int64    `json:"restoredAt"`
	Files            []string `json:"files"`
	ConfigPath       string   `json:"configPath"`
	PlatformPath     string   `json:"platformPath,omitempty"`
	PlatformRestored bool     `json:"platformRestored"`
	AppVersion       string   `json:"appVersion,omitempty"`
}

// Manager stores and restores backups for one config/platform pair.
type Manager struct {
	mu           sync.Mutex
	dir          string
	configPath   string
	platformPath string
	appVersion   string
	keep         int
}

func New(dir, configPath, platformPath, appVersion string) *Manager {
	return &Manager{dir: dir, configPath: configPath, platformPath: platformPath, appVersion: appVersion, keep: defaultKeep}
}

// Dir returns the backup directory.
func (m *Manager) Dir() string { return m.dir }

// SetKeep changes how many automatic backups Create retains (1..100).
func (m *Manager) SetKeep(n int) {
	if n < 1 {
		n = 1
	}
	if n > 100 {
		n = 100
	}
	m.mu.Lock()
	m.keep = n
	m.mu.Unlock()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func buildArchive(manifest Manifest, files map[string][]byte) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(name string, data []byte) error {
		hdr := &tar.Header{Name: name, Mode: defaultPermission, Size: int64(len(data)), ModTime: time.UnixMilli(manifest.CreatedAt), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	manifestData = append(manifestData, '\n')
	if err := write(entryManifest, manifestData); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if name == entryManifest {
			continue
		}
		if err := write(name, files[name]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// readArchive parses an archive, verifies its structure and checks every file
// against the manifest checksums.
func readArchive(data []byte) (Manifest, map[string][]byte, error) {
	var manifest Manifest
	if len(data) > maxArchiveBytes {
		return manifest, nil, fmt.Errorf("archive is larger than %d bytes", maxArchiveBytes)
	}
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return manifest, nil, fmt.Errorf("not a gzip archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	total := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return manifest, nil, fmt.Errorf("invalid tar archive: %w", err)
		}
		switch hdr.Name {
		case entryManifest, entryConfig, entryPlatform:
		default:
			return manifest, nil, fmt.Errorf("unexpected archive entry %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return manifest, nil, fmt.Errorf("entry %q is not a regular file", hdr.Name)
		}
		if _, dup := files[hdr.Name]; dup {
			return manifest, nil, fmt.Errorf("duplicate archive entry %q", hdr.Name)
		}
		if hdr.Size > maxFileBytes {
			return manifest, nil, fmt.Errorf("entry %q is larger than %d bytes", hdr.Name, maxFileBytes)
		}
		content, err := io.ReadAll(io.LimitReader(tr, maxFileBytes+1))
		if err != nil {
			return manifest, nil, fmt.Errorf("cannot read %q: %w", hdr.Name, err)
		}
		if len(content) > maxFileBytes {
			return manifest, nil, fmt.Errorf("entry %q is larger than %d bytes", hdr.Name, maxFileBytes)
		}
		total += len(content)
		if total > maxArchiveBytes {
			return manifest, nil, fmt.Errorf("uncompressed archive is larger than %d bytes", maxArchiveBytes)
		}
		files[hdr.Name] = content
	}
	manifestData, ok := files[entryManifest]
	if !ok {
		return manifest, nil, fmt.Errorf("archive has no %s", entryManifest)
	}
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		return manifest, nil, fmt.Errorf("invalid manifest: %w", err)
	}
	if manifest.Format != Format {
		return manifest, nil, fmt.Errorf("unsupported archive format %q", manifest.Format)
	}
	if manifest.Version != ManifestVersion {
		return manifest, nil, fmt.Errorf("unsupported manifest version %d", manifest.Version)
	}
	if len(manifest.Files) == 0 {
		return manifest, nil, fmt.Errorf("manifest lists no files")
	}
	listed := map[string]bool{}
	for _, mf := range manifest.Files {
		if mf.Name != entryConfig && mf.Name != entryPlatform {
			return manifest, nil, fmt.Errorf("manifest lists unexpected file %q", mf.Name)
		}
		if listed[mf.Name] {
			return manifest, nil, fmt.Errorf("manifest lists %q twice", mf.Name)
		}
		listed[mf.Name] = true
		content, ok := files[mf.Name]
		if !ok {
			return manifest, nil, fmt.Errorf("archive is missing %q", mf.Name)
		}
		if int64(len(content)) != mf.Size {
			return manifest, nil, fmt.Errorf("%s: size mismatch", mf.Name)
		}
		if sha256Hex(content) != mf.SHA256 {
			return manifest, nil, fmt.Errorf("%s: checksum mismatch", mf.Name)
		}
	}
	for name := range files {
		if name != entryManifest && !listed[name] {
			return manifest, nil, fmt.Errorf("archive contains unlisted file %q", name)
		}
	}
	if _, ok := files[entryConfig]; !ok {
		return manifest, nil, fmt.Errorf("archive has no configuration")
	}
	return manifest, files, nil
}

func validateConfigData(data []byte) error {
	var cfg config.Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("config is not valid JSON: %w", err)
	}
	if errs, _ := config.Validate(&cfg); len(errs) > 0 {
		return fmt.Errorf("config is invalid: %s", strings.Join(errs, "; "))
	}
	return nil
}

func validateRestorable(manifest Manifest, files map[string][]byte) error {
	if err := validateConfigData(files[entryConfig]); err != nil {
		return err
	}
	if content, ok := files[entryPlatform]; ok {
		var d platform.Data
		if err := json.Unmarshal(content, &d); err != nil {
			return fmt.Errorf("platform store is not valid JSON: %w", err)
		}
	}
	return nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(path, mode)
	return nil
}

func (m *Manager) uniqueName(prefix string, now time.Time, ext string) string {
	base := prefix + now.UTC().Format("20060102-150405")
	name := base + ext
	for i := 1; ; i++ {
		if _, err := os.Stat(filepath.Join(m.dir, name)); os.IsNotExist(err) {
			return name
		}
		name = fmt.Sprintf("%s-%d%s", base, i, ext)
	}
}

// Create builds a backup from the current files, saves it and rotates old
// automatic backups.
func (m *Manager) Create() (Meta, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(m.configPath) == "" {
		return Meta{}, fmt.Errorf("config path is not configured")
	}
	configData, err := os.ReadFile(m.configPath)
	if err != nil {
		return Meta{}, fmt.Errorf("cannot read config: %w", err)
	}
	if err := validateConfigData(configData); err != nil {
		return Meta{}, err
	}
	files := map[string][]byte{entryConfig: configData}
	if strings.TrimSpace(m.platformPath) != "" {
		if platformData, err := os.ReadFile(m.platformPath); err == nil {
			var d platform.Data
			if err := json.Unmarshal(platformData, &d); err != nil {
				return Meta{}, fmt.Errorf("platform store is corrupt: %w", err)
			}
			files[entryPlatform] = platformData
		} else if !os.IsNotExist(err) {
			return Meta{}, fmt.Errorf("cannot read platform store: %w", err)
		}
	}
	now := time.Now()
	manifest := Manifest{Format: Format, Version: ManifestVersion, CreatedAt: now.UnixMilli(), AppVersion: m.appVersion}
	for _, name := range []string{entryConfig, entryPlatform} {
		if content, ok := files[name]; ok {
			manifest.Files = append(manifest.Files, ManifestFile{Name: name, Size: int64(len(content)), SHA256: sha256Hex(content)})
		}
	}
	data, err := buildArchive(manifest, files)
	if err != nil {
		return Meta{}, err
	}
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return Meta{}, err
	}
	name := m.uniqueName("backup-", now, ".tar.gz")
	if err := writeAtomic(filepath.Join(m.dir, name), data, defaultPermission); err != nil {
		return Meta{}, err
	}
	m.rotateLocked()
	return Meta{Name: name, Size: int64(len(data)), CreatedAt: manifest.CreatedAt, AppVersion: manifest.AppVersion, Files: manifest.Files, Valid: true}, nil
}

func (m *Manager) rotateLocked() {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	type item struct {
		name    string
		modTime time.Time
	}
	var items []item
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), "backup-") || !strings.HasSuffix(entry.Name(), ".tar.gz") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		items = append(items, item{name: entry.Name(), modTime: info.ModTime()})
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].modTime.Equal(items[j].modTime) {
			return items[i].modTime.Before(items[j].modTime)
		}
		return items[i].name < items[j].name
	})
	for len(items) > m.keep {
		_ = os.Remove(filepath.Join(m.dir, items[0].name))
		items = items[1:]
	}
}

// safeName validates a backup file name (no directory components).
func safeName(name string) error {
	if name == "" || filepath.Base(name) != name || strings.ContainsAny(name, `/\`) || !archiveNamePattern.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	return nil
}

// Path returns the full path of an existing backup.
func (m *Manager) Path(name string) (string, error) {
	if err := safeName(name); err != nil {
		return "", err
	}
	full := filepath.Join(m.dir, name)
	info, err := os.Stat(full)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("backup %q is not a regular file", name)
	}
	return full, nil
}

// List returns backups newest first. Unreadable or corrupt archives are listed
// with Valid=false and an Error.
func (m *Manager) List() []Meta {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return []Meta{}
	}
	out := make([]Meta, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".tar.gz") || strings.Contains(name, "..") {
			continue
		}
		meta := Meta{Name: name, Imported: strings.HasPrefix(name, "imported-")}
		data, err := os.ReadFile(filepath.Join(m.dir, name))
		if err != nil {
			meta.Error = err.Error()
			out = append(out, meta)
			continue
		}
		meta.Size = int64(len(data))
		manifest, _, err := readArchive(data)
		if err != nil {
			meta.Error = err.Error()
		} else {
			meta.Valid = true
			meta.CreatedAt = manifest.CreatedAt
			meta.AppVersion = manifest.AppVersion
			meta.Files = manifest.Files
		}
		if meta.CreatedAt == 0 {
			if info, err := entry.Info(); err == nil {
				meta.CreatedAt = info.ModTime().UnixMilli()
			}
		}
		out = append(out, meta)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].Name > out[j].Name
	})
	return out
}

// Import validates an uploaded archive and stores it as a new backup.
func (m *Manager) Import(r io.Reader, filename string) (Meta, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxArchiveBytes+1))
	if err != nil {
		return Meta{}, err
	}
	if len(data) > maxArchiveBytes {
		return Meta{}, fmt.Errorf("archive is larger than %d bytes", maxArchiveBytes)
	}
	manifest, files, err := readArchive(data)
	if err != nil {
		return Meta{}, err
	}
	if err := validateRestorable(manifest, files); err != nil {
		return Meta{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := os.MkdirAll(m.dir, 0o755); err != nil {
		return Meta{}, err
	}
	name := filepath.Base(strings.TrimSpace(filename))
	if name == "." || name == "/" || name == `\` || !archiveNamePattern.MatchString(name) || strings.Contains(name, "..") {
		name = m.uniqueName("imported-", time.Now(), ".tar.gz")
	} else if _, err := os.Stat(filepath.Join(m.dir, name)); err == nil {
		name = m.uniqueName("imported-", time.Now(), ".tar.gz")
	}
	if err := writeAtomic(filepath.Join(m.dir, name), data, defaultPermission); err != nil {
		return Meta{}, err
	}
	return Meta{Name: name, Size: int64(len(data)), CreatedAt: manifest.CreatedAt, AppVersion: manifest.AppVersion, Files: manifest.Files, Valid: true, Imported: true}, nil
}

// Delete removes a stored backup.
func (m *Manager) Delete(name string) error {
	if err := safeName(name); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := os.Remove(filepath.Join(m.dir, name)); err != nil {
		return err
	}
	return nil
}

// Restore validates a stored backup and atomically writes its config and
// platform files. Current files are copied aside as *.pre-restore-<ts> first.
// The caller must reload the configuration and reopen the platform store.
func (m *Manager) Restore(name string) (RestoreResult, error) {
	if err := safeName(name); err != nil {
		return RestoreResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	data, err := os.ReadFile(filepath.Join(m.dir, name))
	if err != nil {
		return RestoreResult{}, err
	}
	manifest, files, err := readArchive(data)
	if err != nil {
		return RestoreResult{}, err
	}
	if err := validateRestorable(manifest, files); err != nil {
		return RestoreResult{}, err
	}
	now := time.Now()
	backupCurrent := func(path string) {
		if path == "" {
			return
		}
		if current, err := os.ReadFile(path); err == nil {
			_ = os.WriteFile(fmt.Sprintf("%s.pre-restore-%d", path, now.Unix()), current, defaultPermission)
		}
	}
	backupCurrent(m.configPath)
	if err := writeAtomic(m.configPath, files[entryConfig], defaultPermission); err != nil {
		return RestoreResult{}, fmt.Errorf("cannot write config: %w", err)
	}
	res := RestoreResult{
		Name: name, RestoredAt: now.UnixMilli(), ConfigPath: m.configPath,
		PlatformPath: m.platformPath, AppVersion: manifest.AppVersion,
		Files: []string{entryConfig},
	}
	if content, ok := files[entryPlatform]; ok && strings.TrimSpace(m.platformPath) != "" {
		backupCurrent(m.platformPath)
		if err := writeAtomic(m.platformPath, content, defaultPermission); err != nil {
			return res, fmt.Errorf("config restored, but platform store failed: %w", err)
		}
		res.PlatformRestored = true
		res.Files = append(res.Files, entryPlatform)
	}
	return res, nil
}

// ReadArchiveBytes is a helper used by tests and diagnostics: it validates a
// raw archive and returns its manifest.
func ReadArchiveBytes(data []byte) (Manifest, error) {
	manifest, _, err := readArchive(data)
	return manifest, err
}
