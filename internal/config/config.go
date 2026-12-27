// Package config define the on-disk configuration model, defaults, validation
// and secure persistence for router-matter.
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	PlatformAuto     = "auto"
	PlatformOpenWrt  = "openwrt"
	PlatformKeenetic = "keenetic"
	PlatformGeneric  = "generic"
)

var (
	EndpointTypes = []string{
		"temperature", "humidity", "pressure", "illuminance",
		"contact", "switch", "outlet", "number",
	}
	ActionTypes  = []string{"shell", "http", "ubus", "rci", "sequence"}
	ControlTypes = []string{"switch", "outlet"}
	FilterOps    = []string{"eq", "ne", "gt", "gte", "lt", "lte", "contains", "regex", "exists", "changed"}
	idPattern    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	valueTplRe   = regexp.MustCompile(`\{\{\s*value(?:\s*\|\s*(bool10|onoff))?\s*\}\}`)
	headerNameRe = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]+$")
)

// Config is the full application configuration.
type Config struct {
	LogLevel  string             `json:"logLevel"`
	Router    RouterConfig       `json:"router"`
	Web       WebConfig          `json:"web"`
	History   HistoryConfig      `json:"history"`
	Matter    MatterConfig       `json:"matter"`
	Endpoints []Endpoint         `json:"endpoints"`
	Devices   []Device           `json:"devices"`
	Buttons   []Button           `json:"buttons"`
	Filters   []Filter           `json:"filters"`
	Actions   map[string]*Action `json:"actions"`

	// Path is the file this configuration was loaded from (not serialized).
	Path string `json:"-"`
}

type RouterConfig struct {
	Platform        string         `json:"platform"`
	Name            string         `json:"name"`
	PollIntervalSec int            `json:"pollIntervalSec"`
	FetchClients    bool           `json:"fetchClients"`
	Keenetic        KeeneticConfig `json:"keenetic"`
	OpenWrt         OpenWrtConfig  `json:"openwrt"`
}

type KeeneticConfig struct {
	URL        string `json:"url"`
	Username   string `json:"username"`
	Password   string `json:"password"`
	TimeoutSec int    `json:"timeoutSec"`
}

type OpenWrtConfig struct {
	Ubus        bool   `json:"ubus"`
	Iwinfo      bool   `json:"iwinfo"`
	ThermalZone string `json:"thermalZone"`
}

type WebConfig struct {
	Enabled           bool       `json:"enabled"`
	Host              string     `json:"host"`
	Port              int        `json:"port"`
	AllowRemoteConfig bool       `json:"allowRemoteConfig"`
	ActionsEnabled    bool       `json:"actionsEnabled"`
	Auth              AuthConfig `json:"auth"`
}

type AuthConfig struct {
	Mode         string `json:"mode"` // password | token | none
	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"`
	Token        string `json:"token"`
}

// HistoryConfig controls persistence of the latest state values and numeric
// sensor history in data/history.jsonl next to platform.json. MaxSamples and
// RetainDays are applied on reload; toggling Enabled takes effect on restart.
type HistoryConfig struct {
	Enabled     *bool `json:"enabled,omitempty"`
	MaxSamples  int   `json:"maxSamples,omitempty"`  // 0 = default 240
	RetainDays  int   `json:"retainDays,omitempty"`  // 0 = keep indefinitely
	MaxLogBytes int   `json:"maxLogBytes,omitempty"` // 0 = default 2 MiB
}

// IsEnabled reports whether persistence is enabled (default true).
func (h HistoryConfig) IsEnabled() bool { return h.Enabled == nil || *h.Enabled }

type MatterConfig struct {
	Enabled       bool   `json:"enabled"`
	Mode          string `json:"mode"` // sidecar | off
	NodeBin       string `json:"nodeBin"`
	SidecarDir    string `json:"sidecarDir"`
	StoragePath   string `json:"storagePath"`
	VendorID      int    `json:"vendorId"`
	ProductID     int    `json:"productId"`
	VendorName    string `json:"vendorName"`
	ProductName   string `json:"productName"`
	DeviceName    string `json:"deviceName"`
	Passcode      int    `json:"passcode"`
	Discriminator int    `json:"discriminator"`
	Port          int    `json:"port"`
	ControlPort   int    `json:"controlPort"`
}

// Endpoint maps one router state topic into a Matter endpoint.
type Endpoint struct {
	ID             string    `json:"id"`
	Type           string    `json:"type"`
	Name           string    `json:"name"`
	Topic          string    `json:"topic"`
	Unit           string    `json:"unit,omitempty"`
	Min            *float64  `json:"min,omitempty"`
	Max            *float64  `json:"max,omitempty"`
	Scale          float64   `json:"scale,omitempty"`
	Invert         bool      `json:"invert,omitempty"`
	FractionDigits int       `json:"fractionDigits,omitempty"`
	Write          *WriteRef `json:"write,omitempty"`
}

// Device is an external device polled over HTTP. Its sensors become state
// topics and can be exposed to Matter through endpoints.
type Device struct {
	ID          string            `json:"id"`
	Name        string            `json:"name,omitempty"`
	Enabled     *bool             `json:"enabled,omitempty"`
	URL         string            `json:"url"`
	Method      string            `json:"method,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	IntervalSec int               `json:"intervalSec,omitempty"`
	TimeoutSec  int               `json:"timeoutSec,omitempty"`
	Sensors     []Sensor          `json:"sensors"`
	Controls    []Control         `json:"controls,omitempty"`
}

// IsEnabled reports whether the device is enabled (default true).
func (d *Device) IsEnabled() bool { return d.Enabled == nil || *d.Enabled }

// Interval returns the polling period in seconds, defaulted to 60.
func (d *Device) Interval() int {
	if d.IntervalSec >= 5 {
		return d.IntervalSec
	}
	return 60
}

// Timeout returns the HTTP timeout in seconds, defaulted to 5.
func (d *Device) Timeout() int {
	if d.TimeoutSec >= 1 {
		return d.TimeoutSec
	}
	return 5
}

// Sensor describes one value extracted from a device response.
type Sensor struct {
	ID        string   `json:"id,omitempty"`
	Name      string   `json:"name,omitempty"`
	Type      string   `json:"type,omitempty"`
	Unit      string   `json:"unit,omitempty"`
	Topic     string   `json:"topic,omitempty"`
	Format    string   `json:"format"` // json | text
	Path      string   `json:"path,omitempty"`
	Line      int      `json:"line,omitempty"`
	Delimiter string   `json:"delimiter,omitempty"`
	Index     int      `json:"index,omitempty"`
	Regex     string   `json:"regex,omitempty"`
	Scale     float64  `json:"scale,omitempty"`
	Offset    float64  `json:"offset,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Fraction  int      `json:"fractionDigits,omitempty"`
}

// TopicFor returns the explicit topic or the default router.ext.<device>.<sensor>.
func (s *Sensor) TopicFor(deviceID string) string {
	if s.Topic != "" {
		return s.Topic
	}
	return "router.ext." + deviceID + "." + s.ID
}

// Control is a writable relay/outlet on an external device. Read describes
// how to extract its current state from the polling response; On and Off are
// the HTTP commands sent to switch it.
type Control struct {
	ID    string          `json:"id"`
	Name  string          `json:"name,omitempty"`
	Type  string          `json:"type"` // switch | outlet
	Topic string          `json:"topic,omitempty"`
	Read  *Sensor         `json:"read,omitempty"`
	On    *ControlCommand `json:"on,omitempty"`
	Off   *ControlCommand `json:"off,omitempty"`
}

// TopicFor returns the explicit topic or the default router.ext.<device>.<control>.
func (c *Control) TopicFor(deviceID string) string {
	if c.Topic != "" {
		return c.Topic
	}
	return "router.ext." + deviceID + "." + c.ID
}

// ControlCommand is one HTTP request that switches a control on or off.
// URL may be absolute or a path relative to the device URL. URL, Body and
// header values support {{value}}, {{value|bool10}} and {{value|onoff}}.
type ControlCommand struct {
	URL     string            `json:"url,omitempty"`
	Method  string            `json:"method,omitempty"` // GET (default) | POST
	Body    string            `json:"body,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// HTTPMethod returns the normalized method, defaulting to GET.
func (c *ControlCommand) HTTPMethod() string {
	m := strings.ToUpper(strings.TrimSpace(c.Method))
	if m == "" {
		return "GET"
	}
	return m
}

// URLFor expands templates and resolves the command URL against the device URL.
func (c *ControlCommand) URLFor(deviceURL string, value bool) (string, error) {
	return ResolveControlURL(deviceURL, ExpandControlTemplate(c.URL, value))
}

// ExpandControlTemplate substitutes value placeholders in control commands.
func ExpandControlTemplate(text string, value bool) string {
	return valueTplRe.ReplaceAllStringFunc(text, func(match string) string {
		parts := valueTplRe.FindStringSubmatch(match)
		switch strings.ToLower(strings.TrimSpace(parts[1])) {
		case "bool10":
			if value {
				return "1"
			}
			return "0"
		case "onoff":
			if value {
				return "on"
			}
			return "off"
		default:
			if value {
				return "true"
			}
			return "false"
		}
	})
}

// ResolveControlURL accepts an absolute http(s) URL or a path starting with /
// that is resolved against the device URL.
func ResolveControlURL(deviceURL, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", fmt.Errorf("required")
	}
	if u, err := url.Parse(raw); err == nil && (u.Scheme != "" || u.Host != "") {
		if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return "", fmt.Errorf("must use an absolute http:// or https:// URL or a path starting with /")
		}
		return u.String(), nil
	}
	if !strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("must be an absolute http:// or https:// URL or a path starting with /")
	}
	base, err := url.Parse(deviceURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return "", fmt.Errorf("device URL is invalid")
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("cannot parse URL: %v", err)
	}
	return base.ResolveReference(ref).String(), nil
}

// WriteRef binds a Matter write/command to an action or to a device control.
type WriteRef struct {
	Action  string            `json:"action,omitempty"`
	Params  map[string]string `json:"params,omitempty"`
	Device  string            `json:"device,omitempty"`
	Control string            `json:"control,omitempty"`
}

func (w *WriteRef) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var action string
		if err := json.Unmarshal(data, &action); err != nil {
			return err
		}
		w.Action = action
		return nil
	}
	type alias WriteRef
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*w = WriteRef(a)
	return nil
}

type Button struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Action         string `json:"action"`
	Icon           string `json:"icon,omitempty"`
	Color          string `json:"color,omitempty"` // accent | danger | success | muted
	Confirm        bool   `json:"confirm,omitempty"`
	ExposeToMatter bool   `json:"exposeToMatter,omitempty"`
}

type Filter struct {
	ID         string    `json:"id"`
	Name       string    `json:"name,omitempty"`
	Enabled    *bool     `json:"enabled,omitempty"`
	When       Condition `json:"when"`
	ForMs      int       `json:"forMs,omitempty"`
	CooldownMs int       `json:"cooldownMs,omitempty"`
	Do         []Step    `json:"do"`
}

func (f Filter) IsEnabled() bool { return f.Enabled == nil || *f.Enabled }

type Condition struct {
	Topic     string      `json:"topic,omitempty"`
	Op        string      `json:"op,omitempty"`
	Value     any         `json:"value,omitempty"`
	ValueFrom string      `json:"valueFrom,omitempty"`
	All       []Condition `json:"all,omitempty"`
	Any       []Condition `json:"any,omitempty"`
}

type Step struct {
	Action string            `json:"action,omitempty"`
	Params map[string]string `json:"params,omitempty"`
	HTTP   *HTTPStep         `json:"http,omitempty"`
	Set    *SetStep          `json:"set,omitempty"`
}

type HTTPStep struct {
	Method  string            `json:"method,omitempty"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body,omitempty"`
	Timeout int               `json:"timeoutMs,omitempty"`
}

type SetStep struct {
	Topic     string `json:"topic"`
	Value     any    `json:"value,omitempty"`
	ValueFrom string `json:"valueFrom,omitempty"`
}

type Action struct {
	Type      string            `json:"type"`
	Enabled   *bool             `json:"enabled,omitempty"`
	Command   Command           `json:"command,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	TimeoutMs int               `json:"timeoutMs,omitempty"`
	CLIOnly   bool              `json:"cliOnly,omitempty"`

	// http (method/url/headers/body), ubus (method/args), rci (path/body)
	Method  string            `json:"method,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    any               `json:"body,omitempty"`
	Args    any               `json:"args,omitempty"`
	Path    string            `json:"path,omitempty"`

	// sequence
	Steps []Step `json:"steps,omitempty"`
}

func (a Action) IsEnabled() bool { return a.Enabled == nil || *a.Enabled }

// Command accepts either a string (run in shell) or an argv list.
type Command []string

func (c *Command) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*c = []string{s}
		return nil
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	*c = list
	return nil
}

func (c Command) MarshalJSON() ([]byte, error) {
	if len(c) == 1 {
		return json.Marshal(c[0])
	}
	return json.Marshal([]string(c))
}

// Default returns the shipped defaults.
func Default() *Config {
	f := false
	t := true
	return &Config{
		LogLevel: "info",
		Router: RouterConfig{
			Platform:        PlatformAuto,
			PollIntervalSec: 15,
			FetchClients:    true,
			Keenetic: KeeneticConfig{
				URL:        "http://localhost:79",
				TimeoutSec: 5,
			},
			OpenWrt: OpenWrtConfig{Ubus: true, Iwinfo: true},
		},
		Web: WebConfig{
			Enabled:           true,
			Host:              "0.0.0.0",
			Port:              8787,
			AllowRemoteConfig: true,
			ActionsEnabled:    true,
			Auth: AuthConfig{
				Mode:     "password",
				Username: "admin",
			},
		},
		History: HistoryConfig{
			Enabled:     &t,
			MaxSamples:  240,
			RetainDays:  7,
			MaxLogBytes: 2 << 20,
		},
		Matter: MatterConfig{
			Enabled: true,
			Mode:    "sidecar",
			NodeBin: "node",
			// Relative paths are resolved against the directory that holds
			// config.json, so with config/config.json these point at the
			// project root next to it.
			SidecarDir:    "../matter-sidecar",
			StoragePath:   "../data/matter",
			VendorID:      0xFFF1,
			ProductID:     0x8000,
			VendorName:    "RouterMatter",
			ProductName:   "Router Bridge",
			DeviceName:    "Router",
			Passcode:      20202021,
			Discriminator: 3840,
			Port:          5540,
			ControlPort:   8790,
		},
		Endpoints: []Endpoint{
			{ID: "cpu_temp", Type: "temperature", Name: "CPU temperature", Topic: "router.system.temperature_c", Unit: "celsius", FractionDigits: 1},
			{ID: "wan_link", Type: "contact", Name: "WAN link", Topic: "router.wan.up"},
			{ID: "clients", Type: "number", Name: "Connected clients", Topic: "router.clients.count", Min: floatPtr(0), Max: floatPtr(500)},
			{ID: "guest_wifi", Type: "switch", Name: "Guest Wi-Fi", Topic: "router.wifi.guest_enabled", Write: &WriteRef{Action: "guest_wifi"}},
		},
		Devices: []Device{},
		Buttons: []Button{
			{ID: "reboot", Name: "Reboot router", Action: "reboot", Icon: "reboot", Color: "danger", Confirm: true},
		},
		Filters: []Filter{
			{
				ID: "wan_down", Name: "WAN is down", Enabled: &t,
				When:       Condition{Topic: "router.wan.up", Op: "eq", Value: false},
				ForMs:      15000,
				CooldownMs: 120000,
				Do:         []Step{{Action: "notify_webhook"}},
			},
		},
		Actions: map[string]*Action{
			"reboot": {
				Type:      "shell",
				Command:   Command{"reboot"},
				TimeoutMs: 5000,
			},
			"guest_wifi": {
				Type:      "shell",
				Command:   Command{`uci set wireless.guest.disabled="{{value|bool10}}" && uci commit wireless && wifi reload`},
				TimeoutMs: 20000,
			},
			"notify_webhook": {
				Type:    "http",
				Enabled: &f,
				URL:     "http://127.0.0.1:8080/router-event",
				Method:  "POST",
				Body:    map[string]any{"event": "{{params.filter}}", "topic": "{{topic}}", "value": "{{value|json}}"},
			},
		},
	}
}

func floatPtr(v float64) *float64 { return &v }

// NewEmptyForDisk is the config written on first run: defaults plus a generated
// Matter passcode/discriminator, so two bridges on one LAN don't collide.
func NewEmptyForDisk() *Config {
	cfg := Default()
	var b [2]byte
	if _, err := rand.Read(b[:]); err == nil {
		cfg.Matter.Discriminator = int(b[0]&0x0f)<<8 | int(b[1])
	}
	cfg.Matter.Passcode = GeneratePasscode()
	return cfg
}

// Load reads the config file, filling defaults for absent fields.
func Load(path string) (*Config, error) {
	cfg := Default()
	cfg.Path = path
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, err
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("cannot parse %s: %w", path, err)
	}
	cfg.Path = path
	if cfg.Actions == nil {
		cfg.Actions = map[string]*Action{}
	}
	if cfg.Router.PollIntervalSec == 0 {
		cfg.Router.PollIntervalSec = 15
	}
	if cfg.Matter.ControlPort == 0 {
		cfg.Matter.ControlPort = 8790
	}
	if cfg.Web.Auth.Token == "" {
		cfg.Web.Auth.Token = RandomToken(24)
	}
	if cfg.Router.Name == "" {
		cfg.Router.Name = cfg.Matter.DeviceName
	}
	return cfg, nil
}

// Save writes the config atomically with 0600 permissions.
func Save(cfg *Config, path string) error {
	if errs, _ := Validate(cfg); len(errs) > 0 {
		return fmt.Errorf("invalid config: %s", strings.Join(errs, "; "))
	}
	if path == "" {
		path = cfg.Path
	}
	if path == "" {
		path = "config/config.json"
	}
	cfg.Path = path
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp-%d", path, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	_ = os.Chmod(path, 0o600)
	return nil
}

// validateSensorExtract checks the fields that locate and normalize a value in
// a device response. It is shared by sensors and control readback definitions.
func validateSensorExtract(sn *Sensor, where string, addErr func(string, ...any)) {
	format := sn.Format
	if format == "" {
		format = "json"
	}
	switch format {
	case "json":
		if sn.Path == "" {
			addErr("%s.path: required for format=json", where)
		}
	case "text":
		if sn.Regex == "" && sn.Delimiter == "" && sn.Line == 0 {
			addErr("%s: text sensor needs line, delimiter or regex", where)
		}
		if sn.Line < 0 {
			addErr("%s.line: must be >= 0", where)
		}
		if sn.Index < 0 {
			addErr("%s.index: must be >= 0", where)
		}
	default:
		addErr("%s.format: must be json or text", where)
	}
	if sn.Regex != "" {
		if _, err := regexp.Compile(sn.Regex); err != nil {
			addErr("%s.regex: %v", where, err)
		}
	}
	if sn.Min != nil && sn.Max != nil && *sn.Min > *sn.Max {
		addErr("%s: min is greater than max", where)
	}
}

func validateControlCommand(cmd *ControlCommand, where, deviceURL string, addErr func(string, ...any)) {
	if cmd == nil {
		addErr("%s: required", where)
		return
	}
	if strings.TrimSpace(cmd.URL) == "" {
		addErr("%s.url: required", where)
	} else if _, err := cmd.URLFor(deviceURL, true); err != nil {
		addErr("%s.url: %v", where, err)
	}
	method := cmd.HTTPMethod()
	switch method {
	case "GET", "POST":
	default:
		addErr("%s.method: must be GET or POST", where)
	}
	if strings.TrimSpace(cmd.Body) != "" && method != "POST" {
		addErr("%s.body: only allowed with method POST", where)
	}
	for name := range cmd.Headers {
		if !headerNameRe.MatchString(name) {
			addErr("%s.headers: invalid header name %q", where, name)
		}
	}
}

// Validate checks the configuration and returns blocking errors and warnings.
func Validate(cfg *Config) (errors []string, warnings []string) {
	addErr := func(format string, args ...any) { errors = append(errors, fmt.Sprintf(format, args...)) }
	addWarn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	switch cfg.Router.Platform {
	case PlatformAuto, PlatformOpenWrt, PlatformKeenetic, PlatformGeneric:
	default:
		addErr("router.platform: must be auto|openwrt|keenetic|generic")
	}
	if cfg.Router.PollIntervalSec < 1 {
		addErr("router.pollIntervalSec: must be >= 1")
	}
	if cfg.Web.Port < 1 || cfg.Web.Port > 65535 {
		addErr("web.port: must be 1..65535")
	}
	switch cfg.Web.Auth.Mode {
	case "password", "token", "none":
	default:
		addErr("web.auth.mode: must be password|token|none")
	}
	if cfg.Web.Auth.Mode == "token" && cfg.Web.Auth.Token == "" {
		addErr("web.auth.token: required when mode=token")
	}
	if cfg.History.MaxSamples < 0 || cfg.History.MaxSamples > 100000 {
		addErr("history.maxSamples: must be 0..100000")
	}
	if cfg.History.RetainDays < 0 || cfg.History.RetainDays > 3650 {
		addErr("history.retainDays: must be 0..3650")
	}
	if cfg.History.MaxLogBytes < 0 || cfg.History.MaxLogBytes > 64<<20 {
		addErr("history.maxLogBytes: must be 0..67108864")
	}

	m := cfg.Matter
	if m.Enabled {
		if m.Port < 1 || m.Port > 65535 {
			addErr("matter.port: must be 1..65535")
		}
		if m.VendorID < 1 || m.VendorID > 0xfffe {
			addErr("matter.vendorId: must be 1..65534")
		}
		if m.ProductID < 1 || m.ProductID > 0xffff {
			addErr("matter.productId: must be 1..65535")
		}
		if m.Passcode < PasscodeMin || m.Passcode > PasscodeMax {
			addErr("matter.passcode: must be %d..%d", PasscodeMin, PasscodeMax)
		} else if !ValidPasscode(m.Passcode) {
			addErr("matter.passcode: %s is forbidden by the Matter specification", PasscodeString(m.Passcode))
		}
		if m.Discriminator < 0 || m.Discriminator > 4095 {
			addErr("matter.discriminator: must be 0..4095")
		}
		if m.Mode != "sidecar" && m.Mode != "off" {
			addErr("matter.mode: must be sidecar|off")
		}
	}

	seen := map[string]string{}
	claim := func(kind, id string) {
		if !idPattern.MatchString(id) {
			addErr("%s.%s: id must match [a-zA-Z0-9._-]", kind, id)
			return
		}
		if prev, ok := seen[id]; ok {
			addErr("%s.%s: duplicate id (also used by %s)", kind, id, prev)
		}
		seen[id] = kind + "." + id
	}

	for id, a := range cfg.Actions {
		if !idPattern.MatchString(id) {
			addErr("actions.%s: id must match [a-zA-Z0-9._-]", id)
		}
		if a == nil {
			addErr("actions.%s: empty action", id)
			continue
		}
		valid := false
		for _, t := range ActionTypes {
			if a.Type == t {
				valid = true
			}
		}
		if !valid {
			addErr("actions.%s.type: must be one of %s", id, strings.Join(ActionTypes, ", "))
			continue
		}
		switch a.Type {
		case "shell":
			if len(a.Command) == 0 {
				addErr("actions.%s.command: required", id)
			}
		case "http":
			if a.URL == "" {
				addErr("actions.%s.url: required", id)
			}
		case "ubus":
			if a.Method == "" {
				addErr("actions.%s.method: required", id)
			}
		case "rci":
			if a.Path == "" {
				addErr("actions.%s.path: required", id)
			}
		case "sequence":
			if len(a.Steps) == 0 {
				addErr("actions.%s.steps: required", id)
			}
			for _, s := range a.Steps {
				if s.Action != "" {
					if _, ok := cfg.Actions[s.Action]; !ok {
						addErr("actions.%s.steps: unknown action %q", id, s.Action)
					}
				}
			}
		}
	}

	for _, ep := range cfg.Endpoints {
		claim("endpoints", ep.ID)
		valid := false
		for _, t := range EndpointTypes {
			if ep.Type == t {
				valid = true
			}
		}
		if !valid {
			addErr("endpoints.%s.type: must be one of %s", ep.ID, strings.Join(EndpointTypes, ", "))
		}
		if ep.Topic == "" {
			addErr("endpoints.%s.topic: required", ep.ID)
		}
		if ep.Type == "switch" || ep.Type == "outlet" {
			if ep.Write == nil {
				addWarn("endpoints.%s: no write mapping, endpoint is read-only", ep.ID)
			} else if ep.Write.Device != "" || ep.Write.Control != "" {
				if ep.Write.Action != "" {
					addErr("endpoints.%s.write: use either action or device+control, not both", ep.ID)
				}
				if ep.Write.Device == "" || ep.Write.Control == "" {
					addErr("endpoints.%s.write: both device and control are required", ep.ID)
				}
			} else if ep.Write.Action == "" {
				addErr("endpoints.%s.write: action or device+control required", ep.ID)
			} else if _, ok := cfg.Actions[ep.Write.Action]; !ok {
				addErr("endpoints.%s.write: unknown action %q", ep.ID, ep.Write.Action)
			}
		}
	}

	for _, b := range cfg.Buttons {
		claim("buttons", b.ID)
		if _, ok := cfg.Actions[b.Action]; !ok {
			addErr("buttons.%s.action: unknown action %q", b.ID, b.Action)
		}
	}

	for _, f := range cfg.Filters {
		claim("filters", f.ID)
		if f.When.Topic == "" && len(f.When.All) == 0 && len(f.When.Any) == 0 {
			addErr("filters.%s.when: topic or all/any required", f.ID)
		}
		op := f.When.Op
		if op == "" {
			op = "eq"
		}
		validOp := false
		for _, o := range FilterOps {
			if o == op {
				validOp = true
			}
		}
		if !validOp {
			addErr("filters.%s.when.op: must be one of %s", f.ID, strings.Join(FilterOps, ", "))
		}
		if len(f.Do) == 0 {
			addErr("filters.%s.do: at least one step required", f.ID)
		}
		for _, s := range f.Do {
			if s.Action == "" && s.HTTP == nil && s.Set == nil {
				addErr("filters.%s.do: step needs action, http or set", f.ID)
			}
			if s.Action != "" {
				if _, ok := cfg.Actions[s.Action]; !ok {
					addErr("filters.%s.do: unknown action %q", f.ID, s.Action)
				}
			}
		}
	}

	endpointTopics := map[string]string{}
	for _, ep := range cfg.Endpoints {
		if ep.Topic == "" {
			continue
		}
		if prev, ok := endpointTopics[ep.Topic]; ok {
			addErr("endpoints.%s.topic: %q is already used by %s", ep.ID, ep.Topic, prev)
		} else {
			endpointTopics[ep.Topic] = "endpoints." + ep.ID
		}
	}
	sensorTopics := map[string]string{}
	for i := range cfg.Devices {
		d := &cfg.Devices[i]
		claim("devices", d.ID)
		u, err := url.Parse(d.URL)
		if d.URL == "" {
			addErr("devices.%s.url: required", d.ID)
		} else if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			addErr("devices.%s.url: must be an absolute http:// or https:// URL", d.ID)
		}
		switch strings.ToUpper(d.Method) {
		case "", "GET", "POST":
		default:
			addErr("devices.%s.method: must be GET or POST", d.ID)
		}
		if d.IntervalSec != 0 && d.IntervalSec < 5 {
			addErr("devices.%s.intervalSec: must be >= 5", d.ID)
		}
		if d.TimeoutSec != 0 && (d.TimeoutSec < 1 || d.TimeoutSec > 120) {
			addErr("devices.%s.timeoutSec: must be 1..120", d.ID)
		}
		if len(d.Sensors) == 0 && len(d.Controls) == 0 {
			addErr("devices.%s: at least one sensor or control required", d.ID)
		}
		sensorIDs := map[string]bool{}
		for j := range d.Sensors {
			sn := &d.Sensors[j]
			where := fmt.Sprintf("devices.%s.sensors.%s", d.ID, sn.ID)
			if !idPattern.MatchString(sn.ID) {
				addErr("%s: id must match [a-zA-Z0-9._-]", where)
			} else if sensorIDs[sn.ID] {
				addErr("%s: duplicate sensor id", where)
			}
			sensorIDs[sn.ID] = true
			validType := false
			for _, t := range EndpointTypes {
				if sn.Type == t {
					validType = true
				}
			}
			if !validType {
				addErr("%s.type: must be one of %s", where, strings.Join(EndpointTypes, ", "))
			}
			validateSensorExtract(sn, where, addErr)
			topic := sn.TopicFor(d.ID)
			if prev, ok := sensorTopics[topic]; ok {
				addErr("%s.topic: %q is already used by %s", where, topic, prev)
			} else {
				sensorTopics[topic] = where
			}
		}
		controlIDs := map[string]bool{}
		for j := range d.Controls {
			ctrl := &d.Controls[j]
			where := fmt.Sprintf("devices.%s.controls.%s", d.ID, ctrl.ID)
			if !idPattern.MatchString(ctrl.ID) {
				addErr("%s: id must match [a-zA-Z0-9._-]", where)
			} else if sensorIDs[ctrl.ID] {
				addErr("%s: id conflicts with sensor id", where)
			} else if controlIDs[ctrl.ID] {
				addErr("%s: duplicate control id", where)
			}
			controlIDs[ctrl.ID] = true
			validType := false
			for _, t := range ControlTypes {
				if ctrl.Type == t {
					validType = true
				}
			}
			if !validType {
				addErr("%s.type: must be one of %s", where, strings.Join(ControlTypes, ", "))
			}
			topic := ctrl.TopicFor(d.ID)
			if prev, ok := sensorTopics[topic]; ok {
				addErr("%s.topic: %q is already used by %s", where, topic, prev)
			} else {
				sensorTopics[topic] = where
			}
			if ctrl.Read != nil {
				validateSensorExtract(ctrl.Read, where+".read", addErr)
			}
			validateControlCommand(ctrl.On, where+".on", d.URL, addErr)
			validateControlCommand(ctrl.Off, where+".off", d.URL, addErr)
		}
		if !d.IsEnabled() {
			addWarn("devices.%s: disabled, it will not be polled", d.ID)
		}
	}

	// Device writes are only resolvable once the device list is validated.
	for _, ep := range cfg.Endpoints {
		if ep.Write == nil || (ep.Write.Device == "" && ep.Write.Control == "") {
			continue
		}
		if ep.Write.Device == "" || ep.Write.Control == "" {
			continue
		}
		var dev *Device
		for i := range cfg.Devices {
			if cfg.Devices[i].ID == ep.Write.Device {
				dev = &cfg.Devices[i]
				break
			}
		}
		if dev == nil {
			addErr("endpoints.%s.write.device: unknown device %q", ep.ID, ep.Write.Device)
			continue
		}
		var ctrl *Control
		for i := range dev.Controls {
			if dev.Controls[i].ID == ep.Write.Control {
				ctrl = &dev.Controls[i]
				break
			}
		}
		if ctrl == nil {
			addErr("endpoints.%s.write.control: unknown control %q on device %s", ep.ID, ep.Write.Control, dev.ID)
			continue
		}
		if topic := ctrl.TopicFor(dev.ID); ep.Topic != topic {
			addErr("endpoints.%s.topic: must match control topic %q", ep.ID, topic)
		}
	}

	if cfg.Web.Auth.Mode == "password" && cfg.Web.Auth.PasswordHash == "" {
		addWarn("web.auth: password is not set yet, it will be requested on the first panel visit")
	}
	return errors, warnings
}

func RandomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return hex.EncodeToString(b)
}

// Public returns a copy safe to send to the browser (secrets masked).
func Public(cfg *Config) map[string]any {
	data, _ := json.Marshal(cfg)
	var out map[string]any
	_ = json.Unmarshal(data, &out)
	if web, ok := out["web"].(map[string]any); ok {
		if auth, ok := web["auth"].(map[string]any); ok {
			if auth["passwordHash"] != "" {
				auth["passwordHash"] = "***"
			}
			if auth["token"] != "" {
				auth["token"] = "***"
			}
			auth["passwordSet"] = cfg.Web.Auth.PasswordHash != ""
		}
	}
	if r, ok := out["router"].(map[string]any); ok {
		if k, ok := r["keenetic"].(map[string]any); ok && k["password"] != "" {
			k["password"] = "***"
		}
	}
	return out
}
