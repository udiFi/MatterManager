// Package backup implements the Backup Manager: consistent tar.gz archives of
// the configuration and the platform store with a SHA-256 manifest, rotation,
// validated import and atomic restore.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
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
	// ManifestVersion is the manifest schema written by this build. Version 1
	// archives (config + platform only) remain readable and restorable.
	ManifestVersion    = 2
	minManifestVersion = 1

	entryManifest  = "manifest.json"
	entryConfig    = "config/config.json"
	entryPlatform  = "platform/platform.json"
	entryHistory   = "data/history.jsonl"
	entryAutoRuns  = "data/automation-runs.jsonl"
	entryAutoState = "data/automation-state.json"
	matterPrefix   = "matter/"

	maxArchiveBytes   = 16 << 20
	maxFileBytes      = 4 << 20
	defaultKeep       = 10
	defaultInterval   = 24 // hours
	minIntervalHours  = 1
	maxIntervalHours  = 720
	minKeep           = 1
	maxKeep           = 100
	defaultPermission = 0o600
)

// dataFiles maps archive entries for files stored in the platform data
// directory (next to platform.json).
var dataFiles = []struct {
	entry string
	file  string
}{
	{entryHistory, "history.jsonl"},
	{entryAutoRuns, "automation-runs.jsonl"},
	{entryAutoState, "automation-state.json"},
}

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
	Name               string   `json:"name"`
	RestoredAt         int64    `json:"restoredAt"`
	Files              []string `json:"files"`
	ConfigPath         string   `json:"configPath"`
	PlatformPath       string   `json:"platformPath,omitempty"`
	PlatformRestored   bool     `json:"platformRestored"`
	HistoryRestored    bool     `json:"historyRestored,omitempty"`
	AutomationRestored bool     `json:"automationRestored,omitempty"`
	MatterRestored     bool     `json:"matterRestored,omitempty"`
	MatterStoragePath  string   `json:"matterStoragePath,omitempty"`
	MatterFiles        int      `json:"matterFiles,omitempty"`
	AppVersion         string   `json:"appVersion,omitempty"`
}

// SettingsView is the effective backup schedule returned by the API.
type SettingsView struct {
	Auto          bool   `json:"auto"`
	IntervalHours int    `json:"intervalHours"`
	Keep          int    `json:"keep"`
	LastAutoAt    int64  `json:"lastAutoAt,omitempty"`
	LastOK        bool   `json:"lastOk"`
	LastError     string `json:"lastError,omitempty"`
	NextAutoAt    int64  `json:"nextAutoAt,omitempty"`
}

// Manager stores and restores backups for one config/platform pair.
type Manager struct {
	mu            sync.Mutex
	dir           string
	configPath    string
	platformPath  string
	dataDir       string
	matterStorage string
	appVersion    string
	keep          int
	store         *platform.Store
	settings      platform.BackupSettings
	wake          chan struct{}
	now           func() time.Time
}

func New(dir, configPath, platformPath, appVersion string) *Manager {
	dataDir := ""
	if strings.TrimSpace(platformPath) != "" {
		dataDir = filepath.Dir(platformPath)
	}
	return &Manager{
		dir: dir, configPath: configPath, platformPath: platformPath,
		dataDir: dataDir, appVersion: appVersion, keep: defaultKeep,
		settings: platform.BackupSettings{IntervalHours: defaultInterval, Keep: defaultKeep},
		wake:     make(chan struct{}, 1),
		now:      time.Now,
	}
}

// Dir returns the backup directory.
func (m *Manager) Dir() string { return m.dir }

// SetKeep changes how many automatic backups Create retains (1..100).
func (m *Manager) SetKeep(n int) {
	if n < minKeep {
		n = minKeep
	}
	if n > maxKeep {
		n = maxKeep
	}
	m.mu.Lock()
	m.keep = n
	m.settings.Keep = n
	m.mu.Unlock()
}

// SetDataDir overrides the directory that holds history.jsonl and automation
// files. By default it is the directory of platform.json.
func (m *Manager) SetDataDir(dir string) {
	m.mu.Lock()
	m.dataDir = strings.TrimSpace(dir)
	m.mu.Unlock()
}

// SetMatterStorage sets the Matter storage directory included in backups.
func (m *Manager) SetMatterStorage(dir string) {
	m.mu.Lock()
	m.matterStorage = strings.TrimSpace(dir)
	m.mu.Unlock()
}

// SetStore connects the platform store that persists backup settings and
// receives automatic backup events.
func (m *Manager) SetStore(store *platform.Store) {
	m.mu.Lock()
	m.store = store
	m.syncSettingsLocked()
	m.mu.Unlock()
}

// ReloadSettings re-reads backup settings from the platform store (for
// example after a backup restore) and wakes the scheduler.
func (m *Manager) ReloadSettings() {
	m.mu.Lock()
	m.syncSettingsLocked()
	m.mu.Unlock()
	m.Wake()
}

func normalizeSettings(s platform.BackupSettings) platform.BackupSettings {
	if s.IntervalHours < minIntervalHours {
		s.IntervalHours = defaultInterval
	}
	if s.IntervalHours > maxIntervalHours {
		s.IntervalHours = maxIntervalHours
	}
	if s.Keep < minKeep {
		s.Keep = defaultKeep
	}
	if s.Keep > maxKeep {
		s.Keep = maxKeep
	}
	return s
}

func (m *Manager) syncSettingsLocked() {
	if m.store == nil {
		m.settings = normalizeSettings(m.settings)
		m.keep = m.settings.Keep
		return
	}
	m.settings = normalizeSettings(m.store.Snapshot().Backup)
	m.keep = m.settings.Keep
}

// Settings returns the current backup settings with defaults applied.
func (m *Manager) Settings() platform.BackupSettings {
	m.mu.Lock()
	defer m.mu.Unlock()
	return normalizeSettings(m.settings)
}

// SettingsView returns the settings plus the computed next automatic run.
func (m *Manager) SettingsView() SettingsView {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := normalizeSettings(m.settings)
	view := SettingsView{
		Auto: st.Auto, IntervalHours: st.IntervalHours, Keep: st.Keep,
		LastAutoAt: st.LastAutoAt, LastOK: st.LastOK, LastError: st.LastError,
	}
	if st.Auto {
		if st.LastAutoAt > 0 {
			view.NextAutoAt = time.UnixMilli(st.LastAutoAt).
				Add(time.Duration(st.IntervalHours) * time.Hour).UnixMilli()
		} else {
			view.NextAutoAt = m.now().UnixMilli()
		}
	}
	return view
}

// UpdateSettings validates and persists the backup schedule and retention.
func (m *Manager) UpdateSettings(auto bool, intervalHours, keep int) (SettingsView, error) {
	if intervalHours < minIntervalHours || intervalHours > maxIntervalHours {
		return SettingsView{}, fmt.Errorf("intervalHours: must be %d..%d", minIntervalHours, maxIntervalHours)
	}
	if keep < minKeep || keep > maxKeep {
		return SettingsView{}, fmt.Errorf("keep: must be %d..%d", minKeep, maxKeep)
	}
	m.mu.Lock()
	if m.store != nil {
		err := m.store.Update(func(d *platform.Data) error {
			d.Backup.Auto = auto
			d.Backup.IntervalHours = intervalHours
			d.Backup.Keep = keep
			return nil
		})
		if err != nil {
			m.mu.Unlock()
			return SettingsView{}, err
		}
	}
	m.settings.Auto = auto
	m.settings.IntervalHours = intervalHours
	m.settings.Keep = keep
	m.keep = keep
	view := m.settingsViewLocked()
	m.mu.Unlock()
	m.Wake()
	return view, nil
}

func (m *Manager) settingsViewLocked() SettingsView {
	st := normalizeSettings(m.settings)
	view := SettingsView{
		Auto: st.Auto, IntervalHours: st.IntervalHours, Keep: st.Keep,
		LastAutoAt: st.LastAutoAt, LastOK: st.LastOK, LastError: st.LastError,
	}
	if st.Auto {
		if st.LastAutoAt > 0 {
			view.NextAutoAt = time.UnixMilli(st.LastAutoAt).
				Add(time.Duration(st.IntervalHours) * time.Hour).UnixMilli()
		} else {
			view.NextAutoAt = m.now().UnixMilli()
		}
	}
	return view
}

// Wake asks the scheduler loop to re-evaluate its settings immediately.
func (m *Manager) Wake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// RunScheduler creates automatic backups according to the stored settings
// until ctx is cancelled. It is safe to run in a dedicated goroutine.
func (m *Manager) RunScheduler(ctx context.Context) {
	for {
		m.mu.Lock()
		st := normalizeSettings(m.settings)
		now := m.now()
		m.mu.Unlock()
		if !st.Auto {
			select {
			case <-ctx.Done():
				return
			case <-m.wake:
				continue
			}
		}
		due := now
		if st.LastAutoAt > 0 {
			due = time.UnixMilli(st.LastAutoAt).Add(time.Duration(st.IntervalHours) * time.Hour)
		}
		if !now.Before(due) {
			m.autoBackup()
			continue
		}
		timer := time.NewTimer(due.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-m.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (m *Manager) autoBackup() {
	meta, err := m.Create()
	attemptAt := m.now().UnixMilli()
	m.mu.Lock()
	m.settings.LastAutoAt = attemptAt
	m.settings.LastOK = err == nil
	if err != nil {
		m.settings.LastError = err.Error()
	} else {
		m.settings.LastError = ""
	}
	st := m.settings
	store := m.store
	m.mu.Unlock()

	detail := meta.Name
	kind := "backup_created"
	if err != nil {
		detail = err.Error()
		kind = "backup_auto_failed"
	}
	if store != nil {
		_ = store.Update(func(d *platform.Data) error {
			d.Backup.LastAutoAt = st.LastAutoAt
			d.Backup.LastOK = st.LastOK
			d.Backup.LastError = st.LastError
			return nil
		})
		_ = store.AppendSecurityEvent(platform.SecurityEvent{
			Kind: kind, Actor: "scheduler", Detail: detail, OK: err == nil,
		})
	}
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

func reservedWindowsName(seg string) bool {
	base := strings.ToUpper(seg)
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return len(base) == 4 &&
		(strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) &&
		base[3] >= '1' && base[3] <= '9'
}

// validMatterName validates an archive path below matter/ and rejects path
// traversal, absolute paths, backslashes, drive prefixes and Windows device
// names so imported archives cannot escape the storage directory.
func validMatterName(name string) bool {
	if !strings.HasPrefix(name, matterPrefix) {
		return false
	}
	rel := strings.TrimPrefix(name, matterPrefix)
	if rel == "" || strings.HasPrefix(rel, "/") || strings.ContainsAny(rel, "\\\x00:") {
		return false
	}
	if path.Clean(rel) != rel {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || reservedWindowsName(seg) {
			return false
		}
	}
	return true
}

// knownEntry reports whether a tar entry name can appear in any supported
// archive version. Version-specific checks happen after the manifest is read.
func knownEntry(name string) bool {
	switch name {
	case entryManifest, entryConfig, entryPlatform, entryHistory, entryAutoRuns, entryAutoState:
		return true
	}
	return validMatterName(name)
}

// allowedManifestFile reports whether name may be listed in manifest.Files
// for the given manifest version.
func allowedManifestFile(name string, version int) bool {
	switch name {
	case entryConfig, entryPlatform:
		return true
	case entryHistory, entryAutoRuns, entryAutoState:
		return version >= 2
	}
	return version >= 2 && validMatterName(name)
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
		if !knownEntry(hdr.Name) {
			return manifest, nil, fmt.Errorf("unexpected archive entry %q", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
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
	if manifest.Version < minManifestVersion || manifest.Version > ManifestVersion {
		return manifest, nil, fmt.Errorf("unsupported manifest version %d", manifest.Version)
	}
	if len(manifest.Files) == 0 {
		return manifest, nil, fmt.Errorf("manifest lists no files")
	}
	listed := map[string]bool{}
	for _, mf := range manifest.Files {
		if !allowedManifestFile(mf.Name, manifest.Version) {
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
		if name == entryManifest {
			continue
		}
		if !listed[name] {
			return manifest, nil, fmt.Errorf("archive contains unlisted file %q", name)
		}
		if !allowedManifestFile(name, manifest.Version) {
			return manifest, nil, fmt.Errorf("unexpected archive entry %q", name)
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

func validateJSONLines(name string, data []byte) error {
	for i, line := range bytes.Split(data, []byte("\n")) {
		raw := bytes.TrimSpace(line)
		if len(raw) == 0 {
			continue
		}
		if !json.Valid(raw) {
			return fmt.Errorf("%s: line %d is not valid JSON", name, i+1)
		}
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
	if content, ok := files[entryHistory]; ok {
		if err := validateJSONLines(entryHistory, content); err != nil {
			return err
		}
	}
	if content, ok := files[entryAutoRuns]; ok {
		if err := validateJSONLines(entryAutoRuns, content); err != nil {
			return err
		}
	}
	if content, ok := files[entryAutoState]; ok {
		var obj map[string]any
		if err := json.Unmarshal(content, &obj); err != nil || obj == nil {
			if err == nil {
				err = errors.New("expected a JSON object")
			}
			return fmt.Errorf("%s is not valid JSON: %w", entryAutoState, err)
		}
	}
	return nil
}

func readFileBounded(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > maxFileBytes {
		return nil, fmt.Errorf("file is larger than %d bytes", maxFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("file is larger than %d bytes", maxFileBytes)
	}
	return data, nil
}

// collectMatterFiles adds the Matter storage snapshot to files under the
// matter/ prefix. Transient lock/pid files are skipped.
func collectMatterFiles(storageDir string, files map[string][]byte) error {
	info, err := os.Stat(storageDir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read Matter storage: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("matter storage path %s is not a directory", storageDir)
	}
	total := 0
	for _, content := range files {
		total += len(content)
	}
	return filepath.WalkDir(storageDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("cannot read Matter storage: %w", walkErr)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			// Symlinks and special files are never archived.
			return nil
		}
		base := d.Name()
		if base == "matter.lock" || base == "matter.pid" {
			return nil
		}
		rel, err := filepath.Rel(storageDir, p)
		if err != nil {
			return err
		}
		entry := matterPrefix + filepath.ToSlash(rel)
		if !validMatterName(entry) {
			return fmt.Errorf("matter storage file %q cannot be stored in a backup", rel)
		}
		data, err := readFileBounded(p)
		if err != nil {
			return fmt.Errorf("matter storage %s: %w", rel, err)
		}
		total += len(data)
		if total > maxArchiveBytes {
			return fmt.Errorf("backup payload is larger than %d bytes", maxArchiveBytes)
		}
		files[entry] = data
		return nil
	})
}

// stageMatterDir writes restored matter/ entries into a temporary directory
// next to storageDir, so a restore can swap it in with a rename.
func stageMatterDir(storageDir string, files map[string][]byte) (string, []string, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		if strings.HasPrefix(name, matterPrefix) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	parent := filepath.Dir(storageDir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return "", nil, err
	}
	tempDir, err := os.MkdirTemp(parent, ".matter-restore-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(tempDir) }
	for _, name := range names {
		rel := strings.TrimPrefix(name, matterPrefix)
		target := filepath.Join(tempDir, filepath.FromSlash(rel))
		if inside, err := pathInside(tempDir, target); err != nil || !inside {
			cleanup()
			return "", nil, fmt.Errorf("unsafe Matter storage path %q", rel)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			cleanup()
			return "", nil, err
		}
		if err := os.WriteFile(target, files[name], 0o600); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return tempDir, names, nil
}

func pathInside(root, target string) (bool, error) {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false, err
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false, nil
	}
	return true, nil
}

// pathContains reports whether parent equals child or is one of its ancestors.
func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return true
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// safeMatterTarget rejects storage directories whose replacement would wipe
// unrelated data: filesystem roots and ancestors of the config, platform store
// or data directory.
func safeMatterTarget(target, configPath, platformPath, dataDir string) error {
	abs, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if abs == filepath.VolumeName(abs)+string(filepath.Separator) {
		return fmt.Errorf("refusing to use filesystem root %s as Matter storage", abs)
	}
	if info, err := os.Stat(abs); err == nil {
		if !info.IsDir() {
			return fmt.Errorf("matter storage path %s is not a directory", abs)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("cannot inspect Matter storage %s: %w", abs, err)
	}
	for _, protected := range []string{configPath, platformPath, dataDir} {
		if strings.TrimSpace(protected) == "" {
			continue
		}
		pAbs, err := filepath.Abs(protected)
		if err != nil {
			continue
		}
		if pathContains(abs, pAbs) {
			return fmt.Errorf("refusing to replace Matter storage directory %s: it contains %s", abs, pAbs)
		}
	}
	return nil
}

// resolveConfigPath resolves a path from the restored configuration relative
// to the configuration file, matching matter.resolvePath.
func resolveConfigPath(configPath, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	joined := filepath.Clean(filepath.Join(filepath.Dir(configPath), p))
	if abs, err := filepath.Abs(joined); err == nil {
		return abs
	}
	return joined
}

func uniquePreRestorePath(path string, now time.Time) string {
	base := fmt.Sprintf("%s.pre-restore-%d", path, now.Unix())
	if _, err := os.Stat(base); os.IsNotExist(err) {
		return base
	}
	return fmt.Sprintf("%s.pre-restore-%d-%d", path, now.Unix(), now.UnixNano())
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
	if strings.TrimSpace(m.dataDir) != "" {
		for _, df := range dataFiles {
			content, err := readFileBounded(filepath.Join(m.dataDir, df.file))
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return Meta{}, fmt.Errorf("cannot read %s: %w", df.entry, err)
			}
			files[df.entry] = content
		}
	}
	if strings.TrimSpace(m.matterStorage) != "" {
		if err := collectMatterFiles(m.matterStorage, files); err != nil {
			return Meta{}, err
		}
	}
	total := 0
	names := make([]string, 0, len(files))
	for name, content := range files {
		total += len(content)
		names = append(names, name)
	}
	if total > maxArchiveBytes {
		return Meta{}, fmt.Errorf("backup payload is larger than %d bytes", maxArchiveBytes)
	}
	sort.Strings(names)
	now := m.now()
	manifest := Manifest{Format: Format, Version: ManifestVersion, CreatedAt: now.UnixMilli(), AppVersion: m.appVersion}
	for _, name := range names {
		content := files[name]
		manifest.Files = append(manifest.Files, ManifestFile{Name: name, Size: int64(len(content)), SHA256: sha256Hex(content)})
	}
	data, err := buildArchive(manifest, files)
	if err != nil {
		return Meta{}, err
	}
	if len(data) > maxArchiveBytes {
		return Meta{}, fmt.Errorf("archive is larger than %d bytes", maxArchiveBytes)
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

// Restore validates a stored backup and atomically writes its config, platform
// and optional data/Matter files. Current files are copied aside as
// *.pre-restore-<ts> first. The caller must reload the configuration, reopen
// the platform store and reload history/automation/Matter runtime state.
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
	matterNames := make([]string, 0)
	hasData := false
	for entry := range files {
		if strings.HasPrefix(entry, matterPrefix) {
			matterNames = append(matterNames, entry)
		}
	}
	for _, df := range dataFiles {
		if _, ok := files[df.entry]; ok {
			hasData = true
		}
	}
	if hasData && strings.TrimSpace(m.dataDir) == "" {
		return RestoreResult{}, errors.New("archive contains data files but the data directory is not configured")
	}
	if len(matterNames) > 0 && strings.TrimSpace(m.matterStorage) == "" {
		return RestoreResult{}, errors.New("archive contains Matter storage but matter.storagePath is not configured")
	}
	matterTarget := strings.TrimSpace(m.matterStorage)
	if len(matterNames) > 0 {
		var restoredCfg config.Config
		if err := json.Unmarshal(files[entryConfig], &restoredCfg); err != nil {
			return RestoreResult{}, fmt.Errorf("config is not valid JSON: %w", err)
		}
		resolved := resolveConfigPath(m.configPath, restoredCfg.Matter.StoragePath)
		if resolved == "" || filepath.Clean(resolved) != filepath.Clean(matterTarget) {
			return RestoreResult{}, fmt.Errorf("archive was made with matter.storagePath %q, which does not match the current storage directory %q", restoredCfg.Matter.StoragePath, matterTarget)
		}
		if err := safeMatterTarget(matterTarget, m.configPath, m.platformPath, m.dataDir); err != nil {
			return RestoreResult{}, err
		}
	}
	tempMatter := ""
	if len(matterNames) > 0 {
		tempMatter, matterNames, err = stageMatterDir(matterTarget, files)
		if err != nil {
			return RestoreResult{}, fmt.Errorf("cannot stage Matter storage: %w", err)
		}
		defer func() {
			if tempMatter != "" {
				_ = os.RemoveAll(tempMatter)
			}
		}()
	}
	now := time.Now()
	backupCurrent := func(path string) {
		if path == "" {
			return
		}
		if current, err := os.ReadFile(path); err == nil {
			_ = os.WriteFile(uniquePreRestorePath(path, now), current, defaultPermission)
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
	if strings.TrimSpace(m.dataDir) != "" {
		for _, df := range dataFiles {
			content, ok := files[df.entry]
			if !ok {
				continue
			}
			target := filepath.Join(m.dataDir, df.file)
			backupCurrent(target)
			if err := writeAtomic(target, content, defaultPermission); err != nil {
				return res, fmt.Errorf("config restored, but %s failed: %w", df.entry, err)
			}
			res.Files = append(res.Files, df.entry)
			if df.entry == entryHistory {
				res.HistoryRestored = true
			} else {
				res.AutomationRestored = true
			}
		}
	}
	if len(matterNames) > 0 {
		target := matterTarget
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return res, fmt.Errorf("cannot prepare Matter storage: %w", err)
		}
		previous := ""
		hadPrevious := false
		if _, statErr := os.Stat(target); statErr == nil {
			previous = uniquePreRestorePath(target, now)
			if err := os.Rename(target, previous); err != nil {
				return res, fmt.Errorf("cannot move current Matter storage aside: %w", err)
			}
			hadPrevious = true
		} else if !os.IsNotExist(statErr) {
			return res, fmt.Errorf("cannot inspect Matter storage: %w", statErr)
		}
		if err := os.Rename(tempMatter, target); err != nil {
			if hadPrevious {
				_ = os.Rename(previous, target)
			}
			return res, fmt.Errorf("cannot write Matter storage: %w", err)
		}
		tempMatter = ""
		res.MatterRestored = true
		res.MatterStoragePath = target
		res.MatterFiles = len(matterNames)
		res.Files = append(res.Files, matterNames...)
	}
	return res, nil
}

// ReadArchiveBytes is a helper used by tests and diagnostics: it validates a
// raw archive and returns its manifest.
func ReadArchiveBytes(data []byte) (Manifest, error) {
	manifest, _, err := readArchive(data)
	return manifest, err
}
