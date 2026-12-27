// Package platform stores the optional platform metadata that extends the
// shipped router-matter configuration: rooms, device metadata, templates,
// automations, relay groups, plugins, API keys and the security journal.
//
// The data lives in a separate JSON file (data/platform.json by default) so the
// existing config/config.json format stays untouched and round-trips through
// PUT /api/config without losing anything.
package platform

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
)

const (
	// CurrentVersion is the schema version written to new files.
	CurrentVersion = 1
	// MaxSecurityEvents bounds the persistent security journal.
	MaxSecurityEvents = 500
)

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

// ValidID reports whether s is acceptable as a platform entity id.
func ValidID(s string) bool { return idPattern.MatchString(s) }

// NewID returns a random URL-safe id with the given prefix.
func NewID(prefix string) string {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%s%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(buf)
}

// Room groups devices for the UI and API.
type Room struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Icon      string `json:"icon,omitempty"`
	Notes     string `json:"notes,omitempty"`
	CreatedAt int64  `json:"createdAt"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
}

// DeviceMeta is optional user metadata attached to a configured device.
type DeviceMeta struct {
	RoomID    string   `json:"roomId,omitempty"`
	Driver    string   `json:"driver,omitempty"`
	Template  string   `json:"template,omitempty"`
	Notes     string   `json:"notes,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Favorite  bool     `json:"favorite,omitempty"`
	UpdatedAt int64    `json:"updatedAt,omitempty"`
}

// DeviceTemplate is a reusable device definition. Built-in templates are
// returned by BuiltinTemplates and are not stored in the file.
type DeviceTemplate struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Vendor      string        `json:"vendor,omitempty"`
	Model       string        `json:"model,omitempty"`
	Definition  config.Device `json:"definition"`
	CreatedAt   int64         `json:"createdAt"`
	UpdatedAt   int64         `json:"updatedAt,omitempty"`
}

// AutomationTrigger starts an automation. Supported types:
//   - "state": Condition is evaluated on matching state changes
//   - "schedule": runs every EverySec seconds or daily at "HH:MM" (local time),
//     optionally restricted to Days (0 = Sunday .. 6 = Saturday)
type AutomationTrigger struct {
	Type      string            `json:"type"`
	Condition *config.Condition `json:"condition,omitempty"`
	EverySec  int               `json:"everySec,omitempty"`
	At        string            `json:"at,omitempty"`
	Days      []int             `json:"days,omitempty"`
}

// Automation is a platform-managed rule. Steps reuse the config.Step format
// (action, http, set).
type Automation struct {
	ID          string              `json:"id"`
	Name        string              `json:"name,omitempty"`
	Description string              `json:"description,omitempty"`
	Enabled     bool                `json:"enabled"`
	Triggers    []AutomationTrigger `json:"triggers"`
	Do          []config.Step       `json:"do"`
	ForMs       int                 `json:"forMs,omitempty"`
	CooldownMs  int                 `json:"cooldownMs,omitempty"`
	CreatedAt   int64               `json:"createdAt"`
	UpdatedAt   int64               `json:"updatedAt,omitempty"`
	LastRun     int64               `json:"lastRun,omitempty"`
	LastOK      bool                `json:"lastOk,omitempty"`
	LastError   string              `json:"lastError,omitempty"`
	RunCount    int64               `json:"runCount,omitempty"`
}

// RelayGroup switches several device controls together.
type RelayGroup struct {
	ID        string             `json:"id"`
	Name      string             `json:"name"`
	Members   []RelayGroupMember `json:"members"`
	CreatedAt int64              `json:"createdAt"`
	UpdatedAt int64              `json:"updatedAt,omitempty"`
}

// RelayGroupMember references one control on a configured device.
type RelayGroupMember struct {
	Device  string `json:"device"`
	Control string `json:"control"`
}

// Plugin describes an external executable plugin. The process receives a JSON
// payload on stdin and may print JSON on stdout.
type Plugin struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Command     config.Command    `json:"command"`
	Env         map[string]string `json:"env,omitempty"`
	TimeoutMs   int               `json:"timeoutMs,omitempty"`
	WorkDir     string            `json:"workDir,omitempty"`
	Enabled     bool              `json:"enabled"`
	CreatedAt   int64             `json:"createdAt"`
	UpdatedAt   int64             `json:"updatedAt,omitempty"`
}

// APIKey is a scoped API credential. Only the SHA-256 hash is persisted; the
// clear-text key is shown once at creation time.
type APIKey struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	Hash       string `json:"hash"`
	Role       string `json:"role"`
	CreatedAt  int64  `json:"createdAt"`
	ExpiresAt  int64  `json:"expiresAt,omitempty"`
	LastUsedAt int64  `json:"lastUsedAt,omitempty"`
	Revoked    bool   `json:"revoked,omitempty"`
}

// SecurityEvent is one entry of the security audit journal.
type SecurityEvent struct {
	TS     int64  `json:"ts"`
	Kind   string `json:"kind"`
	Actor  string `json:"actor,omitempty"`
	Remote string `json:"remote,omitempty"`
	Detail string `json:"detail,omitempty"`
	OK     bool   `json:"ok"`
}

// BackupSettings controls automatic backups. Omitted values select defaults:
// auto is off, the interval is 24 hours and 10 automatic archives are kept.
// LastAutoAt records the last automatic attempt (successful or not) so the
// scheduler resumes correctly after a restart.
type BackupSettings struct {
	Auto          bool   `json:"auto,omitempty"`
	IntervalHours int    `json:"intervalHours,omitempty"`
	Keep          int    `json:"keep,omitempty"`
	LastAutoAt    int64  `json:"lastAutoAt,omitempty"`
	LastOK        bool   `json:"lastOk,omitempty"`
	LastError     string `json:"lastError,omitempty"`
}

// Data is the complete persisted platform document.
type Data struct {
	Version      int                   `json:"version"`
	Rooms        []Room                `json:"rooms,omitempty"`
	DeviceMeta   map[string]DeviceMeta `json:"deviceMeta,omitempty"`
	Templates    []DeviceTemplate      `json:"templates,omitempty"`
	Automations  []Automation          `json:"automations,omitempty"`
	RelayGroups  []RelayGroup          `json:"relayGroups,omitempty"`
	Plugins      []Plugin              `json:"plugins,omitempty"`
	APIKeys      []APIKey              `json:"apiKeys,omitempty"`
	SecurityLog  []SecurityEvent       `json:"securityLog,omitempty"`
	Controller   map[string]string     `json:"controller,omitempty"` // node id -> friendly label
	Backup       BackupSettings        `json:"backup,omitempty"`
	LastModified int64                 `json:"lastModified,omitempty"`
}

// Store is a concurrency-safe, atomically persisted platform document.
type Store struct {
	mu       sync.RWMutex
	path     string
	data     Data
	warnings []string
}

// DefaultPath derives the platform store path from the config file location.
// RM_DATA_DIR overrides the data directory (used by deployments/tests).
func DefaultPath(configPath string) string {
	if dir := strings.TrimSpace(os.Getenv("RM_DATA_DIR")); dir != "" {
		if abs, err := filepath.Abs(dir); err == nil {
			return filepath.Join(abs, "platform.json")
		}
		return filepath.Join(dir, "platform.json")
	}
	abs, err := filepath.Abs(configPath)
	if err != nil {
		abs = configPath
	}
	return filepath.Join(filepath.Dir(abs), "..", "data", "platform.json")
}

func freshData() Data {
	return Data{
		Version:    CurrentVersion,
		DeviceMeta: map[string]DeviceMeta{},
		Controller: map[string]string{},
	}
}

func normalize(d *Data) {
	if d.Version <= 0 {
		d.Version = CurrentVersion
	}
	if d.DeviceMeta == nil {
		d.DeviceMeta = map[string]DeviceMeta{}
	}
	if d.Controller == nil {
		d.Controller = map[string]string{}
	}
}

// Open loads (or creates) the platform store. A corrupt main file is recovered
// from platform.json.bak when possible; otherwise it is quarantined and a fresh
// store is started, with the problem recorded in Warnings().
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("platform store path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	s := &Store{path: abs, data: freshData()}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, err
	}

	mainBytes, mainErr := os.ReadFile(abs)
	if mainErr == nil {
		var d Data
		if err := json.Unmarshal(mainBytes, &d); err == nil {
			normalize(&d)
			s.data = d
			return s, nil
		}
		s.warnings = append(s.warnings, fmt.Sprintf("platform store %s is corrupt: %v", abs, mainErr))
	} else if !os.IsNotExist(mainErr) {
		return nil, mainErr
	} else {
		// Missing file: try the backup before starting fresh.
		if bak, err := os.ReadFile(abs + ".bak"); err == nil {
			var d Data
			if err := json.Unmarshal(bak, &d); err == nil {
				normalize(&d)
				s.data = d
				s.warnings = append(s.warnings, "platform store restored from backup")
				_ = s.saveLocked(d)
				return s, nil
			}
		}
		// First run: persist the initial document so the data directory exists
		// and backups have a baseline.
		if err := s.saveLocked(s.data); err != nil {
			return nil, err
		}
		return s, nil
	}

	// Main file existed but could not be parsed: try backup.
	if bakBytes, err := os.ReadFile(abs + ".bak"); err == nil {
		var d Data
		if err := json.Unmarshal(bakBytes, &d); err == nil {
			normalize(&d)
			s.data = d
			quarantine := fmt.Sprintf("%s.corrupt-%d", abs, time.Now().UnixNano())
			_ = os.Rename(abs, quarantine)
			_ = s.saveLocked(d)
			s.warnings = append(s.warnings, "platform store restored from backup after corruption")
			return s, nil
		}
	}
	quarantine := fmt.Sprintf("%s.corrupt-%d", abs, time.Now().UnixNano())
	_ = os.Rename(abs, quarantine)
	_ = s.saveLocked(s.data)
	s.warnings = append(s.warnings, "platform store reset after corruption; previous file saved as "+filepath.Base(quarantine))
	return s, nil
}

// Path returns the absolute path of the store file.
func (s *Store) Path() string { return s.path }

// Reload re-reads the document from disk in place. Engines hold a *Store for
// their whole lifetime, so after a backup restore they must observe the
// restored data without being re-created.
func (s *Store) Reload() error {
	abs := s.path
	mainBytes, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	var d Data
	restored := false
	if err := json.Unmarshal(mainBytes, &d); err != nil {
		// The main file is damaged: fall back to the last good backup.
		bakBytes, bakErr := os.ReadFile(abs + ".bak")
		if bakErr != nil {
			return fmt.Errorf("platform store is corrupt: %w", err)
		}
		if bakErr := json.Unmarshal(bakBytes, &d); bakErr != nil {
			return fmt.Errorf("platform store and its backup are corrupt: %w", err)
		}
		restored = true
	}
	normalize(&d)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = d
	s.warnings = nil
	if restored {
		// Rewrite the damaged main file so the next start finds valid data.
		if err := s.saveLocked(d); err != nil {
			return err
		}
	}
	return nil
}

// Warnings returns recovery warnings collected while opening the store.
func (s *Store) Warnings() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string{}, s.warnings...)
}

func cloneData(d Data) (Data, error) {
	data, err := json.Marshal(d)
	if err != nil {
		return Data{}, err
	}
	var out Data
	if err := json.Unmarshal(data, &out); err != nil {
		return Data{}, err
	}
	normalize(&out)
	return out, nil
}

// Snapshot returns a deep copy of the current document.
func (s *Store) Snapshot() Data {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out, err := cloneData(s.data)
	if err != nil {
		return freshData()
	}
	return out
}

// Update applies fn to a copy of the document and persists it atomically. If
// fn returns an error or saving fails, the in-memory state is unchanged.
func (s *Store) Update(fn func(*Data) error) error {
	if fn == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := cloneData(s.data)
	if err != nil {
		return err
	}
	if err := fn(&next); err != nil {
		return err
	}
	next.Version = CurrentVersion
	next.LastModified = time.Now().UnixMilli()
	normalize(&next)
	if err := s.saveLocked(next); err != nil {
		return err
	}
	s.data = next
	return nil
}

func writeAtomic(path string, data []byte) error {
	tmp := fmt.Sprintf("%s.tmp-%d-%d", path, os.Getpid(), time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = os.Chmod(path, 0o600)
	return nil
}

func (s *Store) saveLocked(next Data) error {
	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Persist the same valid document to the backup first. If replacing the
	// main file fails, the old main file remains readable; if it is later
	// damaged, the backup holds the most recent successfully written state.
	if err := writeAtomic(s.path+".bak", data); err != nil {
		return err
	}
	return writeAtomic(s.path, data)
}

// AppendSecurityEvent adds an event to the bounded security journal.
func (s *Store) AppendSecurityEvent(ev SecurityEvent) error {
	if ev.TS == 0 {
		ev.TS = time.Now().UnixMilli()
	}
	return s.Update(func(d *Data) error {
		d.SecurityLog = append([]SecurityEvent{ev}, d.SecurityLog...)
		if len(d.SecurityLog) > MaxSecurityEvents {
			d.SecurityLog = d.SecurityLog[:MaxSecurityEvents]
		}
		return nil
	})
}

// HashAPIKey returns the hex SHA-256 of a clear-text API key.
func HashAPIKey(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// BuiltinTemplates returns editable starter templates. They are real device
// definitions validated by config.Validate when instantiated.
func BuiltinTemplates() []DeviceTemplate {
	return []DeviceTemplate{
		{
			ID:          "builtin-generic-json",
			Name:        "Универсальный HTTP JSON-датчик",
			Description: "Опросить JSON-эндпоинт и получить температуру и влажность. Замените URL и пути.",
			Vendor:      "Generic",
			Model:       "HTTP JSON",
			Definition: config.Device{
				ID:   "sensor",
				Name: "Новый датчик",
				URL:  "http://192.168.1.50/api/state",
				Sensors: []config.Sensor{
					{ID: "temperature", Name: "Температура", Type: "temperature", Unit: "celsius", Format: "json", Path: "temperature", Fraction: 1},
					{ID: "humidity", Name: "Влажность", Type: "humidity", Unit: "percent", Format: "json", Path: "humidity", Fraction: 1},
				},
			},
		},
		{
			ID:          "builtin-tasmota-relay",
			Name:        "Tasmota реле",
			Description: "Tasmota HTTP API: чтение POWER из /cm?cmnd=Power и команды Power On/Off.",
			Vendor:      "Tasmota",
			Model:       "HTTP",
			Definition: config.Device{
				ID:          "tasmota",
				Name:        "Tasmota реле",
				URL:         "http://192.168.1.60",
				IntervalSec: 15,
				Sensors: []config.Sensor{
					{ID: "power", Name: "Мощность", Type: "number", Unit: "watt", Format: "json", Path: "StatusSNS.ENERGY.Power", Fraction: 1},
				},
				Controls: []config.Control{
					{
						ID: "relay", Name: "Реле", Type: "switch",
						On:  &config.ControlCommand{URL: "/cm?cmnd=Power%20On", Method: "GET"},
						Off: &config.ControlCommand{URL: "/cm?cmnd=Power%20Off", Method: "GET"},
					},
				},
			},
		},
		{
			ID:          "builtin-switch-json",
			Name:        "HTTP реле с JSON API",
			Description: "Устройство с POST /state, возвращающим {\"relay\":true}; переключение через POST /relay/on и /relay/off.",
			Vendor:      "Generic",
			Model:       "HTTP JSON switch",
			Definition: config.Device{
				ID:       "relay",
				Name:     "HTTP реле",
				URL:      "http://192.168.1.70/state",
				Method:   "POST",
				Body:     "{}",
				Sensors:  []config.Sensor{},
				Controls: []config.Control{{ID: "relay", Name: "Реле", Type: "outlet", Topic: "router.ext.relay.relay", Read: &config.Sensor{ID: "state", Type: "switch", Format: "json", Path: "relay"}, On: &config.ControlCommand{URL: "http://192.168.1.70/relay/on", Method: "POST"}, Off: &config.ControlCommand{URL: "http://192.168.1.70/relay/off", Method: "POST"}}},
			},
		},
	}
}
