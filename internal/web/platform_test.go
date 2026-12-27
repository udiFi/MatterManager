package web

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/automation"
	"router-matter/internal/backup"
	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/diagnostics"
	"router-matter/internal/httpengine"
	"router-matter/internal/logging"
	"router-matter/internal/matter"
	"router-matter/internal/netmgr"
	"router-matter/internal/platform"
	"router-matter/internal/plugins"
	"router-matter/internal/relays"
	"router-matter/internal/sensors"
	"router-matter/internal/state"
)

const testMasterToken = "test-master-token"

// platformEnv is a fully wired platform server: real engines, a temporary
// config file and a temporary platform store served over real HTTP.
type platformEnv struct {
	t           *testing.T
	dir         string
	cfgPath     string
	srv         *Server
	ts          *httptest.Server
	db          *platform.Store
	state       *state.Store
	httpEngine  *httpengine.Engine
	relays      *relays.Engine
	sensors     *sensors.Engine
	automation  *automation.Engine
	plugins     *plugins.Engine
	backup      *backup.Manager
	diagnostics *diagnostics.Engine
	devices     *devices.Manager
	matter      *matter.Manager
	sink        *logging.Sink
	log         *logging.Logger
}

func newPlatformEnv(t *testing.T, tweak func(*config.Config)) *platformEnv {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	cfg := config.Default()
	cfg.LogLevel = "error"
	cfg.Web.Auth = config.AuthConfig{Mode: "token", Token: testMasterToken}
	cfg.Matter.Enabled = false
	cfg.Matter.Mode = "off"
	cfg.Endpoints = nil
	cfg.Buttons = nil
	cfg.Devices = nil
	cfg.Filters = nil
	cfg.Actions = map[string]*config.Action{}
	cfg.Path = cfgPath
	if tweak != nil {
		tweak(cfg)
	}
	if errs, _ := config.Validate(cfg); len(errs) > 0 {
		t.Fatalf("test configuration is invalid: %v", errs)
	}
	if err := config.Save(cfg, cfgPath); err != nil {
		t.Fatalf("save test config: %v", err)
	}
	db, err := platform.Open(filepath.Join(dir, "platform.json"))
	if err != nil {
		t.Fatalf("open platform store: %v", err)
	}
	st := state.New()
	sink := logging.NewSink(logging.LevelError)
	log := logging.New(sink, "test")
	engine := httpengine.New()
	dm := devices.NewManagerWithEngine(cfg, st, log, engine)

	var srv *Server
	var rel *relays.Engine
	cfgFn := func() *config.Config { return srv.cfg() }
	runner := actions.New(cfg, st, log)
	sens := sensors.New(st, cfgFn)
	rel = relays.New(cfg, st, dm, db, log)
	auto := automation.New(st, runner, db, cfgFn, log)
	plug := plugins.New(db, log)
	back := backup.New(filepath.Join(dir, "backups"), cfgPath, db.Path(), "test-version")
	back.SetStore(db)
	diag := diagnostics.New(diagnostics.Options{
		Version:    "test-version",
		Started:    time.Now(),
		ConfigPath: cfgPath,
		Config:     cfgFn,
		DataDir:    dir,
		State:      st,
		Platform:   db,
		Devices:    dm,
		HTTP:       engine,
		Backup:     back,
		Sink:       sink,
	})
	nw := netmgr.New()
	mt := matter.New(cfg, st, log)

	reload := func(next *config.Config) error {
		srv.setConfig(next)
		rel.UpdateConfig(next)
		return nil
	}
	// Mirrors app.restoreBackup: restore files, reload config, reload the
	// platform store in place so long-lived engines observe restored data.
	restore := func(name string) (backup.RestoreResult, error) {
		res, err := back.Restore(name)
		if err != nil {
			return res, err
		}
		next, err := config.Load(cfgPath)
		if err != nil {
			return res, err
		}
		next.Path = cfgPath
		srv.setConfig(next)
		rel.UpdateConfig(next)
		if err := db.Reload(); err != nil {
			return res, err
		}
		return res, nil
	}

	srv = New(Options{
		ConfigPath:    cfgPath,
		Config:        cfg,
		Store:         st,
		Actions:       runner,
		Devices:       dm,
		Matter:        mt,
		Sink:          sink,
		Version:       "test-version",
		Reload:        reload,
		Platform:      db,
		HTTP:          engine,
		Sensors:       sens,
		Relays:        rel,
		Automation:    auto,
		Plugins:       plug,
		Backup:        back,
		Diagnostics:   diag,
		Network:       nw,
		RestoreBackup: restore,
	})
	mux := http.NewServeMux()
	srv.registerPlatformRoutes(mux)
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	return &platformEnv{
		t: t, dir: dir, cfgPath: cfgPath, srv: srv, ts: ts, db: db, state: st,
		httpEngine: engine, relays: rel, sensors: sens, automation: auto,
		plugins: plug, backup: back, diagnostics: diag, devices: dm,
		matter: mt, sink: sink, log: log,
	}
}

type apiResponse struct {
	code   int
	body   []byte
	header http.Header
}

func (e *platformEnv) request(method, path, body string, headers map[string]string) apiResponse {
	e.t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, e.ts.URL+path, reader)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read %s %s: %v", method, path, err)
	}
	return apiResponse{code: resp.StatusCode, body: data, header: resp.Header}
}

func (e *platformEnv) master(method, path, body string) apiResponse {
	e.t.Helper()
	return e.request(method, path, body, map[string]string{"Authorization": "Bearer " + testMasterToken})
}

func expectStatus(t *testing.T, r apiResponse, want int) {
	t.Helper()
	if r.code != want {
		t.Fatalf("status = %d, want %d; body: %s", r.code, want, truncate(string(r.body), 600))
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func decodeBody(t *testing.T, r apiResponse) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(r.body, &out); err != nil {
		t.Fatalf("decode response %q: %v", truncate(string(r.body), 300), err)
	}
	return out
}

func asMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, want object: %v", what, v, v)
	}
	return m
}

func asSlice(t *testing.T, v any, what string) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("%s is %T, want array: %v", what, v, v)
	}
	return s
}

// createKey creates an API key through the admin endpoint and returns its id
// and clear-text token.
func (e *platformEnv) createKey(name, role string) (string, string) {
	e.t.Helper()
	r := e.master(http.MethodPost, "/api/platform/api-keys", fmt.Sprintf(`{"name":%q,"role":%q}`, name, role))
	if r.code != http.StatusCreated {
		e.t.Fatalf("create %s key: status %d body %s", role, r.code, r.body)
	}
	out := decodeBody(e.t, r)
	key, _ := out["key"].(string)
	id, _ := asMap(e.t, out["apiKey"], "apiKey")["id"].(string)
	if key == "" || id == "" {
		e.t.Fatalf("create key response incomplete: %s", r.body)
	}
	return id, key
}

func keyHeader(token string) map[string]string {
	return map[string]string{"X-API-Key": token}
}

func waitFor(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

/* ------------------------------------------------------------------- RBAC */

func TestPlatformRBACAndOverview(t *testing.T) {
	env := newPlatformEnv(t, nil)

	// No credentials.
	expectStatus(t, env.request(http.MethodGet, "/api/platform/overview", "", nil), http.StatusUnauthorized)
	// Unknown API key.
	r := env.request(http.MethodGet, "/api/platform/overview", "", map[string]string{"X-API-Key": "rmk_does_not_exist"})
	expectStatus(t, r, http.StatusUnauthorized)
	if out := decodeBody(t, r); out["error"] == nil {
		t.Fatalf("401 response has no error field: %s", r.body)
	}

	// Master token is an admin.
	r = env.master(http.MethodGet, "/api/platform/overview", "")
	expectStatus(t, r, http.StatusOK)
	overview := decodeBody(t, r)
	actor := asMap(t, overview["actor"], "actor")
	if actor["role"] != "admin" || actor["via"] != "token" {
		t.Fatalf("master actor = %v", actor)
	}
	if overview["version"] != "test-version" {
		t.Fatalf("version = %v", overview["version"])
	}
	if overview["platformPath"] != env.db.Path() {
		t.Fatalf("platformPath = %v, want %s", overview["platformPath"], env.db.Path())
	}
	subsystems := asSlice(t, overview["subsystems"], "subsystems")
	wantSubsystems := []string{
		"platform", "security", "matter-core", "matter-bridge", "matter-controller",
		"devices", "sensors", "relays", "automation", "http", "network",
		"diagnostics", "backup", "plugins",
	}
	seen := map[string]bool{}
	for _, raw := range subsystems {
		sub := asMap(t, raw, "subsystem")
		seen[sub["id"].(string)] = true
		if sub["status"] == nil || sub["name"] == nil {
			t.Fatalf("incomplete subsystem: %v", sub)
		}
	}
	for _, id := range wantSubsystems {
		if !seen[id] {
			t.Errorf("overview is missing subsystem %q", id)
		}
	}
	if len(subsystems) != len(wantSubsystems) {
		t.Errorf("overview has %d subsystems, want %d", len(subsystems), len(wantSubsystems))
	}
	counts := asMap(t, overview["counts"], "counts")
	for _, key := range []string{"devices", "endpoints", "buttons", "actions", "filters", "rooms", "templates", "automations", "plugins", "apiKeys", "relayGroups", "sensors", "relays"} {
		if _, ok := counts[key]; !ok {
			t.Errorf("counts is missing %q: %v", key, counts)
		}
	}

	// Keys of every role.
	viewerID, viewerKey := env.createKey("viewer-one", "viewer")
	_, operatorKey := env.createKey("operator-one", "operator")
	_, adminKey := env.createKey("admin-one", "admin")
	if !strings.HasPrefix(viewerKey, "rmk_") {
		t.Fatalf("issued key %q lacks rmk_ prefix", viewerKey)
	}

	// Viewer reads via header, bearer and query string.
	r = env.request(http.MethodGet, "/api/platform/overview", "", keyHeader(viewerKey))
	expectStatus(t, r, http.StatusOK)
	viewerActor := asMap(t, decodeBody(t, r)["actor"], "actor")
	if viewerActor["role"] != "viewer" || viewerActor["via"] != "api-key" {
		t.Fatalf("viewer actor = %v", viewerActor)
	}
	expectStatus(t, env.request(http.MethodGet, "/api/platform/http/stats", "", map[string]string{"Authorization": "Bearer " + viewerKey}), http.StatusOK)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/rooms?api_key="+url.QueryEscape(viewerKey), "", nil), http.StatusOK)

	// Viewer cannot mutate or read credentials.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/rooms", `{"name":"Nope"}`, keyHeader(viewerKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/api-keys", "", keyHeader(viewerKey)), http.StatusForbidden)

	// Operator can mutate operational resources but not admin resources.
	r = env.request(http.MethodPost, "/api/platform/rooms", `{"id":"living","name":"Living"}`, keyHeader(operatorKey))
	expectStatus(t, r, http.StatusCreated)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/api-keys", "", keyHeader(operatorKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups", "", keyHeader(operatorKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins", `{}`, keyHeader(operatorKey)), http.StatusForbidden)

	// Admin key lists keys and never exposes hashes.
	r = env.request(http.MethodGet, "/api/platform/api-keys", "", keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	keysOut := decodeBody(t, r)
	keys := asSlice(t, keysOut["apiKeys"], "apiKeys")
	if len(keys) != 3 {
		t.Fatalf("apiKeys length = %d, want 3", len(keys))
	}
	for _, raw := range keys {
		key := asMap(t, raw, "apiKey")
		if _, leaked := key["hash"]; leaked {
			t.Fatalf("API key hash leaked in list response: %v", key)
		}
		for _, field := range []string{"id", "name", "prefix", "role", "createdAt", "revoked"} {
			if _, ok := key[field]; !ok {
				t.Errorf("apiKey is missing %q: %v", field, key)
			}
		}
	}
	if roles := asSlice(t, keysOut["roles"], "roles"); len(roles) != 3 {
		t.Fatalf("roles = %v", roles)
	}

	// Cross-origin state changes are rejected even with a valid admin key.
	crossOrigin := keyHeader(adminKey)
	crossOrigin["Origin"] = "http://evil.example"
	expectStatus(t, env.request(http.MethodPost, "/api/platform/rooms", `{"id":"evil","name":"Evil"}`, crossOrigin), http.StatusForbidden)
	// The same request from the panel's own origin is accepted.
	sameOrigin := keyHeader(adminKey)
	sameOrigin["Origin"] = env.ts.URL
	expectStatus(t, env.request(http.MethodPost, "/api/platform/rooms", `{"id":"same","name":"Same"}`, sameOrigin), http.StatusCreated)
	// X-Requested-With is the non-browser CSRF marker accepted by sameOrigin.
	xrw := keyHeader(adminKey)
	xrw["X-Requested-With"] = "router-matter"
	xrw["Origin"] = "null"
	expectStatus(t, env.request(http.MethodPost, "/api/platform/rooms", `{"id":"xrw","name":"XRW"}`, xrw), http.StatusCreated)

	// Revocation takes effect immediately.
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/api-keys/"+viewerID, "", keyHeader(adminKey)), http.StatusOK)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/overview", "", keyHeader(viewerKey)), http.StatusUnauthorized)
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/api-keys/does-not-exist", "", keyHeader(adminKey)), http.StatusNotFound)

	// The security journal records key lifecycle and denials, newest first.
	r = env.master(http.MethodGet, "/api/platform/security/events?limit=100", "")
	expectStatus(t, r, http.StatusOK)
	journal := decodeBody(t, r)
	events := asSlice(t, journal["events"], "events")
	kinds := map[string]int{}
	for _, raw := range events {
		ev := asMap(t, raw, "event")
		kinds[ev["kind"].(string)]++
		if _, ok := ev["ok"].(bool); !ok {
			t.Errorf("security event has no ok flag: %v", ev)
		}
	}
	for _, kind := range []string{"api_key_created", "api_key_rejected", "access_denied", "api_key_revoked"} {
		if kinds[kind] == 0 {
			t.Errorf("security journal lacks %q: %v", kind, kinds)
		}
	}
	if total, _ := journal["total"].(float64); int(total) < len(events) {
		t.Errorf("journal total %v is less than returned %d", journal["total"], len(events))
	}
	// Limit parameter is honoured.
	r = env.master(http.MethodGet, "/api/platform/security/events?limit=2", "")
	expectStatus(t, r, http.StatusOK)
	if got := len(asSlice(t, decodeBody(t, r)["events"], "events")); got != 2 {
		t.Errorf("limit=2 returned %d events", got)
	}
}

func TestPlatformAPIKeyValidationAndExpiry(t *testing.T) {
	env := newPlatformEnv(t, nil)

	expectStatus(t, env.master(http.MethodPost, "/api/platform/api-keys", `{"name":"","role":"viewer"}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/api-keys", `{"name":"x","role":"root"}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/api-keys", `{"name":"x","role":"viewer","expiresAt":1}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/api-keys", `not json`), http.StatusBadRequest)

	// Empty role defaults to viewer.
	r := env.master(http.MethodPost, "/api/platform/api-keys", `{"name":"default-role"}`)
	expectStatus(t, r, http.StatusCreated)
	out := decodeBody(t, r)
	keyInfo := asMap(t, out["apiKey"], "apiKey")
	if keyInfo["role"] != "viewer" {
		t.Fatalf("default role = %v, want viewer", keyInfo["role"])
	}
	token := out["key"].(string)
	if keyInfo["prefix"] != token[:12] {
		t.Fatalf("prefix = %v, want %q", keyInfo["prefix"], token[:12])
	}

	// The clear-text key must never be persisted.
	raw, err := os.ReadFile(env.db.Path())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatal("clear-text API key was written to platform.json")
	}
	if !strings.Contains(string(raw), platform.HashAPIKey(token)) {
		t.Fatal("platform.json does not contain the key hash")
	}

	// First use stamps LastUsedAt.
	expectStatus(t, env.request(http.MethodGet, "/api/platform/rooms", "", keyHeader(token)), http.StatusOK)
	for _, key := range env.db.Snapshot().APIKeys {
		if key.Prefix == token[:12] && key.LastUsedAt == 0 {
			t.Fatal("LastUsedAt was not updated on first use")
		}
	}

	// Expiring key: valid now, rejected after the deadline.
	expires := time.Now().Add(120 * time.Millisecond).UnixMilli()
	r = env.master(http.MethodPost, "/api/platform/api-keys", fmt.Sprintf(`{"name":"short","role":"viewer","expiresAt":%d}`, expires))
	expectStatus(t, r, http.StatusCreated)
	shortKey := decodeBody(t, r)["key"].(string)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/rooms", "", keyHeader(shortKey)), http.StatusOK)
	time.Sleep(160 * time.Millisecond)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/rooms", "", keyHeader(shortKey)), http.StatusUnauthorized)
}

/* ------------------------------------------- Devices, rooms, templates */

func TestPlatformDevicesRoomsTemplates(t *testing.T) {
	env := newPlatformEnv(t, nil)

	// Built-in templates are listed and flagged.
	r := env.master(http.MethodGet, "/api/platform/templates", "")
	expectStatus(t, r, http.StatusOK)
	templates := asSlice(t, decodeBody(t, r)["templates"], "templates")
	builtinCount := 0
	for _, raw := range templates {
		item := asMap(t, raw, "template")
		if item["builtin"] == true {
			builtinCount++
		}
	}
	builtins := platform.BuiltinTemplates()
	if builtinCount != len(builtins) {
		t.Fatalf("builtin template count = %d, want %d", builtinCount, len(builtins))
	}

	/* Rooms */
	expectStatus(t, env.master(http.MethodPost, "/api/platform/rooms", `{"id":"living","name":"Living","icon":"sofa"}`), http.StatusCreated)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/rooms", `{"id":"living","name":"Dup"}`), http.StatusConflict)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/rooms", `{"id":"bad id","name":"Bad"}`), http.StatusBadRequest)
	// A missing name is rejected; an omitted id is generated.
	expectStatus(t, env.master(http.MethodPost, "/api/platform/rooms", `{"id":"noname"}`), http.StatusBadRequest)

	r = env.master(http.MethodPost, "/api/platform/rooms", `{"name":"Auto room"}`)
	expectStatus(t, r, http.StatusCreated)
	autoRoom := asMap(t, decodeBody(t, r)["room"], "room")
	autoID, _ := autoRoom["id"].(string)
	if !strings.HasPrefix(autoID, "room_") {
		t.Fatalf("auto room id = %q", autoID)
	}
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/rooms/"+autoID, ""), http.StatusOK)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/rooms/"+autoID, ""), http.StatusNotFound)

	expectStatus(t, env.master(http.MethodPut, "/api/platform/rooms/living", `{"notes":"main room"}`), http.StatusOK)
	r = env.master(http.MethodGet, "/api/platform/rooms", "")
	expectStatus(t, r, http.StatusOK)
	rooms := asSlice(t, decodeBody(t, r)["rooms"], "rooms")
	if len(rooms) != 1 {
		t.Fatalf("rooms = %v", rooms)
	}
	living := asMap(t, asMap(t, rooms[0], "room item")["room"], "room")
	if living["notes"] != "main room" || living["icon"] != "sofa" {
		t.Fatalf("partial room update did not preserve fields: %v", living)
	}
	expectStatus(t, env.master(http.MethodPut, "/api/platform/rooms/living", `{"name":"  "}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPut, "/api/platform/rooms/missing", `{"name":"X"}`), http.StatusNotFound)

	/* Devices */
	deviceBody := `{"id":"shelly","name":"Shelly","url":"http://192.0.2.10/status",
		"sensors":[
			{"id":"temp","name":"Temperature","type":"temperature","unit":"celsius","format":"json","path":"temperature"},
			{"id":"hum","type":"humidity","unit":"percent","format":"json","path":"humidity"}
		],
		"controls":[
			{"id":"relay0","name":"Relay 0","type":"switch","on":{"url":"/relay/on","method":"POST"},"off":{"url":"/relay/off","method":"POST"}}
		]}`
	r = env.master(http.MethodPost, "/api/platform/devices", deviceBody)
	expectStatus(t, r, http.StatusCreated)
	createdDevice := asMap(t, decodeBody(t, r)["device"], "device")
	if createdDevice["id"] != "shelly" {
		t.Fatalf("created device = %v", createdDevice)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/devices", deviceBody), http.StatusConflict)
	// Invalid definition: missing URL and sensor path.
	r = env.master(http.MethodPost, "/api/platform/devices", `{"id":"bad","sensors":[{"id":"s","type":"temperature","format":"json"}]}`)
	expectStatus(t, r, http.StatusBadRequest)
	if details, _ := decodeBody(t, r)["details"].([]any); len(details) == 0 {
		t.Fatalf("validation error carries no details: %s", r.body)
	}
	// Auto-generated device id.
	r = env.master(http.MethodPost, "/api/platform/devices", `{"name":"Auto","url":"http://192.0.2.11/status","sensors":[{"id":"v","type":"number","format":"json","path":"v"}]}`)
	expectStatus(t, r, http.StatusCreated)
	autoDeviceID, _ := asMap(t, decodeBody(t, r)["device"], "device")["id"].(string)
	if !strings.HasPrefix(autoDeviceID, "dev_") {
		t.Fatalf("auto device id = %q", autoDeviceID)
	}
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/devices/"+autoDeviceID, ""), http.StatusOK)

	r = env.master(http.MethodGet, "/api/platform/devices", "")
	expectStatus(t, r, http.StatusOK)
	list := decodeBody(t, r)
	devicesList := asSlice(t, list["devices"], "devices")
	if len(devicesList) != 1 {
		t.Fatalf("devices = %v", devicesList)
	}
	if _, ok := asMap(t, devicesList[0], "device item")["meta"]; !ok {
		t.Fatal("device item has no meta")
	}
	if got := asSlice(t, list["templates"], "templates"); len(got) != len(builtins) {
		t.Errorf("devices response templates = %d, want %d", len(got), len(builtins))
	}

	// Device metadata.
	r = env.master(http.MethodPatch, "/api/platform/devices/shelly/meta", `{"roomId":"living","tags":["garage","main"],"notes":"n","favorite":true,"driver":"http"}`)
	expectStatus(t, r, http.StatusOK)
	meta := asMap(t, decodeBody(t, r)["meta"], "meta")
	if meta["roomId"] != "living" || meta["favorite"] != true || meta["driver"] != "http" {
		t.Fatalf("meta = %v", meta)
	}
	if tags := asSlice(t, meta["tags"], "tags"); len(tags) != 2 {
		t.Fatalf("tags = %v", tags)
	}
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/devices/shelly/meta", `{"roomId":"nowhere"}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/devices/missing/meta", `{}`), http.StatusNotFound)

	r = env.master(http.MethodGet, "/api/platform/devices/shelly", "")
	expectStatus(t, r, http.StatusOK)
	view := decodeBody(t, r)
	if asMap(t, view["device"], "device")["id"] != "shelly" || asMap(t, view["meta"], "meta")["roomId"] != "living" {
		t.Fatalf("device view = %v", view)
	}
	if status := asSlice(t, decodeBody(t, env.master(http.MethodGet, "/api/platform/rooms", ""))["rooms"], "rooms")[0]; asMap(t, status, "room item")["devices"] != float64(1) {
		t.Fatalf("room device count = %v, want 1", asMap(t, status, "room item")["devices"])
	}
	expectStatus(t, env.master(http.MethodGet, "/api/platform/devices/missing", ""), http.StatusNotFound)

	// Update replaces the definition but the id cannot change.
	updated := strings.Replace(deviceBody, `"name":"Shelly"`, `"name":"Shelly Plus"`, 1)
	r = env.master(http.MethodPut, "/api/platform/devices/shelly", updated)
	expectStatus(t, r, http.StatusOK)
	if asMap(t, decodeBody(t, r)["device"], "device")["name"] != "Shelly Plus" {
		t.Fatalf("device was not updated: %s", r.body)
	}
	expectStatus(t, env.master(http.MethodPut, "/api/platform/devices/shelly", strings.Replace(deviceBody, `"id":"shelly"`, `"id":"other"`, 1)), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPut, "/api/platform/devices/missing", strings.Replace(deviceBody, `"id":"shelly"`, `"id":"missing"`, 1)), http.StatusNotFound)

	/* User templates */
	tplBody := `{"id":"my-tpl","name":"My template","description":"test","definition":{"id":"tpl_dev","name":"Template device","url":"http://192.0.2.20/state",
		"sensors":[{"id":"temp","type":"temperature","format":"json","path":"temp"}]}}`
	r = env.master(http.MethodPost, "/api/platform/templates", tplBody)
	expectStatus(t, r, http.StatusCreated)
	tpl := asMap(t, decodeBody(t, r)["template"], "template")
	if tpl["id"] != "my-tpl" || tpl["createdAt"] == nil {
		t.Fatalf("template = %v", tpl)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates", tplBody), http.StatusConflict)
	// Reserved built-in id.
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates", strings.Replace(tplBody, `"my-tpl"`, `"builtin-generic-json"`, 1)), http.StatusConflict)
	// Invalid definition (bad sensor format).
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates", `{"id":"broken","name":"Broken","definition":{"sensors":[{"id":"s","type":"temperature","format":"xml"}]}}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates", `{"id":"nameless","definition":{}}`), http.StatusBadRequest)

	// Built-ins are read-only.
	expectStatus(t, env.master(http.MethodPut, "/api/platform/templates/builtin-generic-json", tplBody), http.StatusConflict)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/templates/builtin-generic-json", ""), http.StatusConflict)

	r = env.master(http.MethodPut, "/api/platform/templates/my-tpl", strings.Replace(tplBody, `"My template"`, `"Renamed template"`, 1))
	expectStatus(t, r, http.StatusOK)
	renamed := asMap(t, decodeBody(t, r)["template"], "template")
	if renamed["name"] != "Renamed template" || renamed["createdAt"] != tpl["createdAt"] {
		t.Fatalf("updated template = %v", renamed)
	}
	expectStatus(t, env.master(http.MethodPut, "/api/platform/templates/missing", tplBody), http.StatusNotFound)

	// Instantiate devices from built-in and user templates.
	r = env.master(http.MethodPost, "/api/platform/templates/builtin-generic-json/devices", `{"id":"from_builtin","url":"http://192.0.2.30/status"}`)
	expectStatus(t, r, http.StatusCreated)
	fromBuiltin := decodeBody(t, r)
	if asMap(t, fromBuiltin["device"], "device")["id"] != "from_builtin" || fromBuiltin["template"] != "builtin-generic-json" {
		t.Fatalf("device from builtin = %v", fromBuiltin)
	}
	r = env.master(http.MethodPost, "/api/platform/templates/my-tpl/devices", `{"id":"from_my","name":"From my template"}`)
	expectStatus(t, r, http.StatusCreated)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates/my-tpl/devices", `{"id":"from_my"}`), http.StatusConflict)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates/missing/devices", `{"id":"x","url":"http://192.0.2.31/"}`), http.StatusNotFound)

	// A template without a default URL requires one at instantiation.
	noURL := `{"id":"no-url","name":"No URL","definition":{"id":"x","name":"X","sensors":[{"id":"v","type":"number","format":"json","path":"v"}]}}`
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates", noURL), http.StatusCreated)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates/no-url/devices", `{"id":"needs_url"}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/templates/no-url/devices", `{"id":"has_url","url":"http://192.0.2.32/status"}`), http.StatusCreated)

	r = env.master(http.MethodGet, "/api/platform/templates", "")
	expectStatus(t, r, http.StatusOK)
	foundUser := map[string]bool{}
	for _, raw := range asSlice(t, decodeBody(t, r)["templates"], "templates") {
		item := asMap(t, raw, "template item")
		if item["builtin"] == false {
			foundUser[asMap(t, item["template"], "template")["id"].(string)] = true
		}
	}
	if !foundUser["my-tpl"] || !foundUser["no-url"] {
		t.Fatalf("user templates missing from list: %v", foundUser)
	}
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/templates/my-tpl", ""), http.StatusOK)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/templates/my-tpl", ""), http.StatusNotFound)

	// Devices referenced by Matter endpoints cannot be deleted.
	next, err := env.srv.cloneConfig()
	if err != nil {
		t.Fatal(err)
	}
	next.Endpoints = []config.Endpoint{{
		ID: "ep_shelly", Type: "switch", Name: "Shelly relay", Topic: "router.ext.shelly.relay0",
		Write: &config.WriteRef{Device: "shelly", Control: "relay0"},
	}}
	if errs, _ := config.Validate(next); len(errs) > 0 {
		t.Fatalf("endpoint config invalid: %v", errs)
	}
	if err := config.Save(next, env.cfgPath); err != nil {
		t.Fatal(err)
	}
	env.srv.setConfig(next)
	r = env.master(http.MethodDelete, "/api/platform/devices/shelly", "")
	expectStatus(t, r, http.StatusConflict)
	conflict := decodeBody(t, r)
	if refs := asSlice(t, conflict["endpoints"], "endpoints"); len(refs) != 1 || refs[0] != "ep_shelly" {
		t.Fatalf("conflict endpoints = %v", conflict)
	}
	expectStatus(t, env.master(http.MethodGet, "/api/platform/devices/shelly", ""), http.StatusOK)

	next.Endpoints = nil
	if err := config.Save(next, env.cfgPath); err != nil {
		t.Fatal(err)
	}
	env.srv.setConfig(next)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/devices/shelly", ""), http.StatusOK)
	expectStatus(t, env.master(http.MethodGet, "/api/platform/devices/shelly", ""), http.StatusNotFound)
	if _, exists := env.db.Snapshot().DeviceMeta["shelly"]; exists {
		t.Fatal("device metadata survived device deletion")
	}

	// Deleting a room unassigns its devices.
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/devices/from_builtin/meta", `{"roomId":"living"}`), http.StatusOK)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/rooms/living", ""), http.StatusOK)
	if got := env.db.Snapshot().DeviceMeta["from_builtin"].RoomID; got != "" {
		t.Fatalf("deleted room still assigned to device: %q", got)
	}
}

/* --------------------------------------------------- Sensors and relays */

func relayTestConfig(t *testing.T, targetURL string) func(*config.Config) {
	t.Helper()
	return func(cfg *config.Config) {
		cfg.Devices = []config.Device{{
			ID:   "shelly",
			Name: "Shelly",
			URL:  targetURL + "/status",
			Sensors: []config.Sensor{
				{ID: "temp", Name: "Temperature", Type: "temperature", Unit: "celsius", Format: "json", Path: "temperature"},
				{ID: "hum", Name: "Humidity", Type: "humidity", Unit: "percent", Format: "json", Path: "humidity"},
			},
			Controls: []config.Control{{
				ID: "relay0", Name: "Relay 0", Type: "switch",
				On:  &config.ControlCommand{URL: "/relay/on", Method: "POST"},
				Off: &config.ControlCommand{URL: "/relay/off", Method: "POST"},
			}},
		}}
	}
}

func TestPlatformSensors(t *testing.T) {
	env := newPlatformEnv(t, relayTestConfig(t, "http://192.0.2.10"))

	// Live value is reported once the state topic exists.
	env.state.Set("router.ext.shelly.temp", 21.5, "test")
	r := env.master(http.MethodGet, "/api/platform/sensors", "")
	expectStatus(t, r, http.StatusOK)
	sensorsList := asSlice(t, decodeBody(t, r)["sensors"], "sensors")
	if len(sensorsList) != 2 {
		t.Fatalf("sensors = %v", sensorsList)
	}
	// The engine lists sensors sorted by sensor id, so hum precedes temp.
	// Find the temp sensor by id rather than relying on list position.
	findTemp := func() map[string]any {
		t.Helper()
		rr := env.master(http.MethodGet, "/api/platform/sensors", "")
		expectStatus(t, rr, http.StatusOK)
		for _, raw := range asSlice(t, decodeBody(t, rr)["sensors"], "sensors") {
			info := asMap(t, asMap(t, raw, "sensor item")["sensor"], "sensor")
			if info["device"] == "shelly" && info["sensor"] == "temp" {
				return info
			}
		}
		t.Fatalf("temp sensor missing from list: %s", rr.body)
		return nil
	}
	order := make([]string, 0, len(sensorsList))
	for _, raw := range sensorsList {
		order = append(order, asMap(t, asMap(t, raw, "sensor item")["sensor"], "sensor")["sensor"].(string))
	}
	if strings.Join(order, ",") != "hum,temp" {
		t.Errorf("sensor order = %v, want sorted by sensor id [hum temp]", order)
	}
	first := findTemp()
	if first["known"] != true || first["value"] != 21.5 || first["type"] != "temperature" || first["topic"] != "router.ext.shelly.temp" {
		t.Fatalf("sensor info = %v", first)
	}

	// Calibration patch persists through the normal config pipeline.
	r = env.master(http.MethodPatch, "/api/platform/sensors/shelly/temp", `{"scale":2,"offset":1,"min":-50,"max":150,"fractionDigits":2,"unit":"kelvin","name":"T"}`)
	expectStatus(t, r, http.StatusOK)
	patched := asMap(t, decodeBody(t, r)["sensor"], "sensor")
	if patched["scale"] != float64(2) || patched["offset"] != float64(1) || patched["unit"] != "kelvin" || patched["name"] != "T" {
		t.Fatalf("patched sensor = %v", patched)
	}
	persisted, err := config.Load(env.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	sn := persisted.Devices[0].Sensors[0]
	if sn.Scale != 2 || sn.Offset != 1 || sn.Unit != "kelvin" || sn.Fraction != 2 || sn.Min == nil || *sn.Min != -50 || sn.Max == nil || *sn.Max != 150 {
		t.Fatalf("persisted sensor = %+v", sn)
	}
	// The live engine view must see the reloaded config.
	again := findTemp()
	if again["scale"] != float64(2) || again["offset"] != float64(1) || again["min"] != float64(-50) || again["max"] != float64(150) || again["fractionDigits"] != float64(2) || again["unit"] != "kelvin" || again["name"] != "T" {
		t.Fatalf("engine did not pick up sensor patch: %v", again)
	}
	// The hum sensor was not touched by the patch.
	for _, raw := range asSlice(t, decodeBody(t, env.master(http.MethodGet, "/api/platform/sensors", ""))["sensors"], "sensors") {
		info := asMap(t, asMap(t, raw, "sensor item")["sensor"], "sensor")
		if info["sensor"] == "hum" && (info["scale"] != float64(0) || info["unit"] != "percent") {
			t.Fatalf("hum sensor changed unexpectedly: %v", info)
		}
	}
	// A patch with only min > max is rejected and leaves the sensor intact.
	r = env.master(http.MethodPatch, "/api/platform/sensors/shelly/temp", `{"min":10,"max":5}`)
	expectStatus(t, r, http.StatusBadRequest)
	if got := findTemp(); got["min"] != float64(-50) || got["max"] != float64(150) {
		t.Fatalf("rejected patch changed the sensor: %v", got)
	}
	// A patch may move both bounds together (min=10, max=5 given min=10 first
	// is invalid, but raising the max in the same patch validates the result).
	r = env.master(http.MethodPatch, "/api/platform/sensors/shelly/temp", `{"min":10,"max":25}`)
	expectStatus(t, r, http.StatusOK)
	if got := findTemp(); got["min"] != float64(10) || got["max"] != float64(25) {
		t.Fatalf("bounds patch = %v", got)
	}
	// Only min equal to max is allowed (a single-point range).
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/sensors/shelly/temp", `{"min":15,"max":15}`), http.StatusOK)
	// Unknown fields are ignored; an empty patch is a no-op.
	r = env.master(http.MethodPatch, "/api/platform/sensors/shelly/temp", `{"unknownField":true}`)
	expectStatus(t, r, http.StatusOK)
	if got := findTemp(); got["min"] != float64(15) || got["max"] != float64(15) || got["scale"] != float64(2) {
		t.Fatalf("empty patch changed the sensor: %v", got)
	}
	// Unknown sensor / malformed body.
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/sensors/shelly/missing", `{"scale":2}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/sensors/missing/temp", `{"scale":2}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPatch, "/api/platform/sensors/shelly/temp", `{bad`), http.StatusBadRequest)

	// History via device+sensor and via topic.
	for _, v := range []float64{20, 21, 22, 23} {
		env.state.Set("router.ext.shelly.temp", v, "test")
	}
	r = env.master(http.MethodGet, "/api/platform/sensors/history?device=shelly&sensor=temp&maxPoints=100", "")
	expectStatus(t, r, http.StatusOK)
	history := decodeBody(t, r)
	if history["topic"] != "router.ext.shelly.temp" {
		t.Fatalf("history topic = %v", history["topic"])
	}
	samples := asSlice(t, history["samples"], "samples")
	if len(samples) == 0 {
		t.Fatalf("history has no samples: %v", history)
	}
	if history["stats"] == nil {
		t.Fatalf("history has no stats: %v", history)
	}
	r = env.master(http.MethodGet, "/api/platform/sensors/history?topic=router.ext.shelly.temp&maxPoints=2", "")
	expectStatus(t, r, http.StatusOK)
	downsampled := decodeBody(t, r)
	if got := len(asSlice(t, downsampled["samples"], "samples")); got > 2 {
		t.Fatalf("downsampled samples = %d, want <= 2", got)
	}
	expectStatus(t, env.master(http.MethodGet, "/api/platform/sensors/history?topic=router.ext.shelly.temp&maxPoints=0", ""), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodGet, "/api/platform/sensors/history?topic=router.ext.shelly.temp&maxPoints=5001", ""), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodGet, "/api/platform/sensors/history", ""), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodGet, "/api/platform/sensors/history?device=shelly&sensor=missing", ""), http.StatusNotFound)
}

func TestPlatformRelaysAndGroups(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	var fail atomic.Bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	lastRequest := func() string {
		mu.Lock()
		defer mu.Unlock()
		if len(requests) == 0 {
			return ""
		}
		return requests[len(requests)-1]
	}
	requestCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(requests)
	}
	env := newPlatformEnv(t, relayTestConfig(t, target.URL))

	r := env.master(http.MethodGet, "/api/platform/relays", "")
	expectStatus(t, r, http.StatusOK)
	list := decodeBody(t, r)
	relayList := asSlice(t, list["relays"], "relays")
	if len(relayList) != 1 {
		t.Fatalf("relays = %v", relayList)
	}
	relay := asMap(t, relayList[0], "relay")
	if relay["device"] != "shelly" || relay["control"] != "relay0" || relay["on"] != false || relay["known"] != false {
		t.Fatalf("relay info = %v", relay)
	}
	if groups := asSlice(t, list["groups"], "groups"); len(groups) != 0 {
		t.Fatalf("groups = %v", groups)
	}

	// Set by boolean flag.
	r = env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/set", `{"on":true}`)
	expectStatus(t, r, http.StatusOK)
	if out := decodeBody(t, r); out["ok"] != true || out["value"] != true {
		t.Fatalf("set response = %v", out)
	}
	if lastRequest() != "POST /relay/on" {
		t.Fatalf("last request = %q, want POST /relay/on", lastRequest())
	}
	if v, ok := env.state.Get("router.ext.shelly.relay0"); !ok || v != true {
		t.Fatalf("state after ON = %v (%v)", v, ok)
	}
	// Set by textual value.
	r = env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/set", `{"value":"off"}`)
	expectStatus(t, r, http.StatusOK)
	if lastRequest() != "POST /relay/off" {
		t.Fatalf("last request = %q, want POST /relay/off", lastRequest())
	}
	if v, _ := env.state.Get("router.ext.shelly.relay0"); v != false {
		t.Fatalf("state after OFF = %v", v)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/set", `{"value":"maybe"}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/set", `{}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/set", `{bad`), http.StatusBadRequest)

	// Toggle flips the current state.
	r = env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/toggle", "")
	expectStatus(t, r, http.StatusOK)
	if out := decodeBody(t, r); out["value"] != true || out["ok"] != true {
		t.Fatalf("toggle response = %v", out)
	}
	if lastRequest() != "POST /relay/on" {
		t.Fatalf("toggle request = %q, want POST /relay/on", lastRequest())
	}
	if v, _ := env.state.Get("router.ext.shelly.relay0"); v != true {
		t.Fatalf("state after toggle = %v, want true", v)
	}

	// Unknown relay/control.
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/shelly/missing/set", `{"on":true}`), http.StatusNotFound)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/missing/relay0/set", `{"on":true}`), http.StatusNotFound)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/shelly/missing/toggle", ""), http.StatusNotFound)

	// Upstream failure: 502 and state is not changed.
	fail.Store(true)
	before := requestCount()
	r = env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/set", `{"on":false}`)
	expectStatus(t, r, http.StatusBadGateway)
	if out := decodeBody(t, r); out["ok"] != false || out["error"] == nil {
		t.Fatalf("failed set response = %v", out)
	}
	if v, _ := env.state.Get("router.ext.shelly.relay0"); v != true {
		t.Fatalf("failed set changed state to %v", v)
	}
	if requestCount() == before {
		t.Fatal("failed set did not reach the device")
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relays/shelly/relay0/toggle", ""), http.StatusBadGateway)
	if v, _ := env.state.Get("router.ext.shelly.relay0"); v != true {
		t.Fatalf("failed toggle changed state to %v", v)
	}
	fail.Store(false)

	/* Relay groups */
	groupBody := `{"id":"all","name":"All relays","members":[{"device":"shelly","control":"relay0"}]}`
	r = env.master(http.MethodPost, "/api/platform/relay-groups", groupBody)
	expectStatus(t, r, http.StatusCreated)
	if group := asMap(t, decodeBody(t, r)["group"], "group"); group["id"] != "all" || group["createdAt"] == nil {
		t.Fatalf("group = %v", group)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups", groupBody), http.StatusConflict)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups", `{"id":"bad id","members":[{"device":"shelly","control":"relay0"}]}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups", `{"id":"empty","members":[]}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups", `{"id":"ghost","members":[{"device":"shelly","control":"missing"}]}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups", `{bad`), http.StatusBadRequest)

	r = env.master(http.MethodGet, "/api/platform/relay-groups", "")
	expectStatus(t, r, http.StatusOK)
	if groups := asSlice(t, decodeBody(t, r)["groups"], "groups"); len(groups) != 1 {
		t.Fatalf("groups = %v", groups)
	}
	// GET /api/platform/relays also embeds groups.
	if groups := asSlice(t, decodeBody(t, env.master(http.MethodGet, "/api/platform/relays", ""))["groups"], "groups"); len(groups) != 1 {
		t.Fatalf("relays response groups = %v", groups)
	}

	// Explicit ON for the whole group.
	env.state.Set("router.ext.shelly.relay0", false, "test")
	r = env.master(http.MethodPost, "/api/platform/relay-groups/all/switch", `{"on":true}`)
	expectStatus(t, r, http.StatusOK)
	out := decodeBody(t, r)
	results := asSlice(t, out["results"], "results")
	if out["ok"] != true || out["value"] != true || len(results) != 1 || asMap(t, results[0], "result")["ok"] != true {
		t.Fatalf("group switch = %v", out)
	}
	if lastRequest() != "POST /relay/on" {
		t.Fatalf("group switch request = %q", lastRequest())
	}
	// Value form OFF.
	r = env.master(http.MethodPost, "/api/platform/relay-groups/all/switch", `{"value":"off"}`)
	expectStatus(t, r, http.StatusOK)
	if out := decodeBody(t, r); out["value"] != false || lastRequest() != "POST /relay/off" {
		t.Fatalf("group switch off = %v, last %q", out, lastRequest())
	}
	// Empty body toggles relative to the first member's current state.
	r = env.master(http.MethodPost, "/api/platform/relay-groups/all/switch", "")
	expectStatus(t, r, http.StatusOK)
	if out := decodeBody(t, r); out["value"] != true || lastRequest() != "POST /relay/on" {
		t.Fatalf("group toggle = %v, last %q", out, lastRequest())
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups/all/switch", `{"value":"bogus"}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/relay-groups/missing/switch", `{"on":true}`), http.StatusNotFound)

	// Partial failure: 502 and per-member error details.
	fail.Store(true)
	r = env.master(http.MethodPost, "/api/platform/relay-groups/all/switch", `{"on":false}`)
	expectStatus(t, r, http.StatusBadGateway)
	fail.Store(false)
	if out := decodeBody(t, r); out["ok"] != false {
		t.Fatalf("failed group switch = %v", out)
	}

	// Update and validation.
	r = env.master(http.MethodPut, "/api/platform/relay-groups/all", `{"name":"Everything","members":[{"device":"shelly","control":"relay0"}]}`)
	expectStatus(t, r, http.StatusOK)
	updated := asMap(t, decodeBody(t, r)["group"], "group")
	if updated["name"] != "Everything" || updated["id"] != "all" {
		t.Fatalf("updated group = %v", updated)
	}
	expectStatus(t, env.master(http.MethodPut, "/api/platform/relay-groups/all", `{"name":"Empty","members":[]}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPut, "/api/platform/relay-groups/missing", groupBody), http.StatusNotFound)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/relay-groups/all", ""), http.StatusOK)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/relay-groups/all", ""), http.StatusNotFound)
}

/* ---------------------------------------------------------- Automation */

func TestPlatformAutomation(t *testing.T) {
	env := newPlatformEnv(t, func(cfg *config.Config) {
		cfg.Devices = []config.Device{{
			ID: "shelly", URL: "http://192.0.2.10/status",
			Controls: []config.Control{{
				ID: "relay0", Type: "switch",
				On:  &config.ControlCommand{URL: "/on"},
				Off: &config.ControlCommand{URL: "/off"},
			}},
		}}
	})
	env.automation.Start()
	t.Cleanup(env.automation.Stop)

	autoBody := `{"id":"auto1","name":"Relay on marks flag","enabled":true,
		"triggers":[{"type":"state","condition":{"topic":"router.ext.shelly.relay0","op":"eq","value":true}}],
		"do":[{"set":{"topic":"test.auto.result","value":"ran"}}]}`
	r := env.master(http.MethodPost, "/api/platform/automations", autoBody)
	expectStatus(t, r, http.StatusCreated)
	created := asMap(t, decodeBody(t, r)["automation"], "automation")
	if created["id"] != "auto1" || created["createdAt"] == nil || created["runCount"] != nil {
		t.Fatalf("created automation = %v", created)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/automations", autoBody), http.StatusConflict)

	// Validation failures.
	invalid := []string{
		`{"id":"v1","triggers":[],"do":[{"set":{"topic":"t"}}]}`,
		`{"id":"v2","triggers":[{"type":"webhook"}],"do":[{"set":{"topic":"t"}}]}`,
		`{"id":"v3","triggers":[{"type":"state"}],"do":[{"set":{"topic":"t"}}]}`,
		`{"id":"v4","triggers":[{"type":"state","condition":{"topic":"a","op":"bogus"}}],"do":[{"set":{"topic":"t"}}]}`,
		`{"id":"v5","triggers":[{"type":"state","condition":{"topic":"a"}}],"do":[]}`,
		`{"id":"v6","triggers":[{"type":"state","condition":{"topic":"a"}}],"do":[{"action":"missing"}]}`,
		`{"id":"v7","triggers":[{"type":"state","condition":{"topic":"a"}}],"do":[{"set":{"topic":"t"},"action":"x"}]}`,
		`{"id":"v8","triggers":[{"type":"schedule","at":"25:00"}],"do":[{"set":{"topic":"t"}}]}`,
		`{"id":"v9","triggers":[{"type":"schedule","everySec":30,"at":"10:00"}],"do":[{"set":{"topic":"t"}}]}`,
		`{"id":"bad id","triggers":[{"type":"schedule","everySec":60}],"do":[{"set":{"topic":"t"}}]}`,
		`{bad`,
	}
	for _, body := range invalid {
		r := env.master(http.MethodPost, "/api/platform/automations", body)
		if r.code != http.StatusBadRequest {
			t.Errorf("invalid automation %s: status = %d, want 400 (%s)", body, r.code, r.body)
		}
	}

	// A schedule automation can be stored alongside.
	r = env.master(http.MethodPost, "/api/platform/automations", `{"id":"hourly","name":"Hourly","enabled":true,"triggers":[{"type":"schedule","everySec":3600}],"do":[{"set":{"topic":"test.hourly","value":1}}]}`)
	expectStatus(t, r, http.StatusCreated)

	r = env.master(http.MethodGet, "/api/platform/automations", "")
	expectStatus(t, r, http.StatusOK)
	if got := len(asSlice(t, decodeBody(t, r)["automations"], "automations")); got != 2 {
		t.Fatalf("automations = %d, want 2", got)
	}

	// Manual run.
	r = env.master(http.MethodPost, "/api/platform/automations/auto1/run", "")
	expectStatus(t, r, http.StatusOK)
	run := decodeBody(t, r)
	if run["ok"] != true || run["automationId"] != "auto1" || run["trigger"] != "manual" {
		t.Fatalf("manual run = %v", run)
	}
	if steps := asSlice(t, run["steps"], "steps"); len(steps) != 1 {
		t.Fatalf("manual run steps = %v", run["steps"])
	}
	if v, ok := env.state.Get("test.auto.result"); !ok || v != "ran" {
		t.Fatalf("manual run did not execute steps: %v (%v)", v, ok)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/automations/missing/run", ""), http.StatusNotFound)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/automations/hourly/run", ""), http.StatusOK)
	if v, _ := env.state.Get("test.hourly"); v != float64(1) && v != int64(1) && v != 1 {
		t.Fatalf("hourly manual run value = %v (%T)", v, v)
	}

	r = env.master(http.MethodGet, "/api/platform/automations/runs?limit=10", "")
	expectStatus(t, r, http.StatusOK)
	runs := asSlice(t, decodeBody(t, r)["runs"], "runs")
	if len(runs) < 2 {
		t.Fatalf("runs = %v, want at least 2", runs)
	}

	// State trigger: setting the relay topic to true fires the automation.
	env.state.Delete("test.auto.result")
	env.state.Set("router.ext.shelly.relay0", true, "test")
	waitFor(t, 2*time.Second, "state-triggered automation", func() bool {
		v, ok := env.state.Get("test.auto.result")
		return ok && v == "ran"
	})
	// Condition not matching (false) must not fire.
	env.state.Delete("test.auto.result")
	env.state.Set("router.ext.shelly.relay0", false, "test")
	time.Sleep(80 * time.Millisecond)
	if v, ok := env.state.Get("test.auto.result"); ok {
		t.Fatalf("automation fired on non-matching state: %v", v)
	}

	// Update keeps runtime statistics and re-validates.
	updatedBody := strings.Replace(autoBody, `"Relay on marks flag"`, `"Renamed"`, 1)
	r = env.master(http.MethodPut, "/api/platform/automations/auto1", updatedBody)
	expectStatus(t, r, http.StatusOK)
	updated := asMap(t, decodeBody(t, r)["automation"], "automation")
	if updated["name"] != "Renamed" || updated["createdAt"] != created["createdAt"] {
		t.Fatalf("updated automation = %v", updated)
	}
	if count, _ := updated["runCount"].(float64); count < 1 {
		t.Fatalf("update lost run statistics: %v", updated)
	}
	expectStatus(t, env.master(http.MethodPut, "/api/platform/automations/auto1", `{"triggers":[],"do":[]}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPut, "/api/platform/automations/missing", updatedBody), http.StatusNotFound)

	expectStatus(t, env.master(http.MethodDelete, "/api/platform/automations/auto1", ""), http.StatusOK)
	expectStatus(t, env.master(http.MethodDelete, "/api/platform/automations/auto1", ""), http.StatusNotFound)
	r = env.master(http.MethodGet, "/api/platform/automations", "")
	expectStatus(t, r, http.StatusOK)
	if got := len(asSlice(t, decodeBody(t, r)["automations"], "automations")); got != 1 {
		t.Fatalf("automations after delete = %d, want 1", got)
	}
}

/* ---------------------------------------------------------- HTTP Engine */

func TestPlatformHTTPEngine(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"method":%q,"path":%q,"body":%q,"header":%q}`, r.Method, r.URL.Path, string(body), r.Header.Get("X-Probe"))
	}))
	defer target.Close()
	env := newPlatformEnv(t, nil)

	// Synchronous request.
	r := env.master(http.MethodPost, "/api/platform/http/request", fmt.Sprintf(`{"method":"POST","url":%q,"headers":{"X-Probe":"yes"},"body":{"n":1},"timeoutMs":3000}`, target.URL+"/echo"))
	expectStatus(t, r, http.StatusOK)
	resp := decodeBody(t, r)
	if resp["status"] != float64(200) || resp["ok"] != true || resp["attempts"] != float64(1) {
		t.Fatalf("http response = %v", resp)
	}
	jsonBody := asMap(t, resp["json"], "json")
	if jsonBody["method"] != "POST" || jsonBody["path"] != "/echo" || jsonBody["header"] != "yes" || !strings.Contains(jsonBody["body"].(string), `"n":1`) {
		t.Fatalf("echoed request = %v", jsonBody)
	}

	// Failing upstream is reported in the response, not as a server error.
	r = env.master(http.MethodPost, "/api/platform/http/request", fmt.Sprintf(`{"url":%q,"timeoutMs":2000}`, target.URL+"/echo"))
	expectStatus(t, r, http.StatusOK)
	if got := decodeBody(t, r); got["ok"] != true {
		t.Fatalf("default GET request failed: %v", got)
	}
	r = env.master(http.MethodPost, "/api/platform/http/request", `{"url":"http://127.0.0.1:1/","timeoutMs":500}`)
	expectStatus(t, r, http.StatusOK)
	if got := decodeBody(t, r); got["ok"] != false || got["error"] == nil {
		t.Fatalf("unreachable upstream = %v", got)
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/http/request", `{bad`), http.StatusBadRequest)

	// Queue stats before enqueue.
	var beforeStats map[string]any
	r = env.master(http.MethodGet, "/api/platform/http/stats", "")
	expectStatus(t, r, http.StatusOK)
	beforeStats = decodeBody(t, r)
	beforeRequests, _ := beforeStats["requests"].(float64)
	if beforeRequests < 2 {
		t.Fatalf("stats requests = %v, want >= 2", beforeStats["requests"])
	}

	// Enqueue a job on a named queue.
	r = env.master(http.MethodPost, "/api/platform/http/jobs", fmt.Sprintf(`{"queue":"probe_q","workers":2,"request":{"url":%q,"headers":{"X-Probe":"job"}}}`, target.URL+"/job"))
	expectStatus(t, r, http.StatusAccepted)
	job := decodeBody(t, r)
	jobID, _ := job["id"].(string)
	if jobID == "" || job["queue"] != "probe_q" {
		t.Fatalf("enqueued job = %v", job)
	}
	var finished map[string]any
	waitFor(t, 3*time.Second, "HTTP job completion", func() bool {
		r := env.master(http.MethodGet, "/api/platform/http/jobs/"+jobID, "")
		if r.code != http.StatusOK {
			return false
		}
		finished = decodeBody(t, r)
		return finished["status"] == "done" || finished["status"] == "failed"
	})
	if finished["status"] != "done" {
		t.Fatalf("job finished with %v", finished)
	}
	jobResp := asMap(t, finished["response"], "job response")
	if jobResp["ok"] != true {
		t.Fatalf("job response = %v", jobResp)
	}
	if echoed := asMap(t, jobResp["json"], "job json"); echoed["header"] != "job" {
		t.Fatalf("job did not use its headers: %v", echoed)
	}

	// Jobs list, queue stats, unknown job and invalid queue names.
	r = env.master(http.MethodGet, "/api/platform/http/jobs?limit=10", "")
	expectStatus(t, r, http.StatusOK)
	jobsOut := decodeBody(t, r)
	if jobs := asSlice(t, jobsOut["jobs"], "jobs"); len(jobs) == 0 {
		t.Fatalf("jobs list is empty: %v", jobsOut)
	}
	foundQueue := false
	for _, raw := range asSlice(t, jobsOut["queues"], "queues") {
		q := asMap(t, raw, "queue")
		if q["name"] == "probe_q" {
			foundQueue = true
			if q["workers"] != float64(2) {
				t.Errorf("queue workers = %v, want 2", q["workers"])
			}
		}
	}
	if !foundQueue {
		t.Fatalf("queue stats lack probe_q: %v", jobsOut["queues"])
	}
	r = env.master(http.MethodGet, "/api/platform/http/stats", "")
	expectStatus(t, r, http.StatusOK)
	statsAfter := decodeBody(t, r)
	if after, _ := statsAfter["requests"].(float64); after <= beforeRequests {
		t.Errorf("stats requests did not grow: before %v after %v", beforeRequests, statsAfter["requests"])
	}
	if len(asSlice(t, statsAfter["queues"], "queues")) == 0 {
		t.Errorf("stats queues is empty: %v", statsAfter["queues"])
	}
	expectStatus(t, env.master(http.MethodGet, "/api/platform/http/jobs/job_missing", ""), http.StatusNotFound)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/http/jobs", fmt.Sprintf(`{"queue":"bad queue!","request":{"url":%q}}`, target.URL)), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/http/jobs", `{"queue":"q1","request":{"url":""}}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/http/jobs", `{bad`), http.StatusBadRequest)
}

/* ------------------------------------ Diagnostics, backups and plugins */

func TestPlatformDiagnostics(t *testing.T) {
	env := newPlatformEnv(t, nil)
	_, operatorKey := env.createKey("op", "operator")
	_, viewerKey := env.createKey("view", "viewer")
	env.log.Errorf("diagnostic probe %d", 42)
	env.sink.SetLevel(logging.LevelDebug)
	env.log.Debugf("debug line")

	r := env.master(http.MethodGet, "/api/platform/diagnostics/health", "")
	expectStatus(t, r, http.StatusOK)
	health := decodeBody(t, r)
	if health["version"] != "test-version" {
		t.Fatalf("health version = %v", health["version"])
	}
	if _, ok := health["checks"].([]any); !ok {
		t.Fatalf("health has no checks: %v", health)
	}

	r = env.master(http.MethodGet, "/api/platform/diagnostics/system", "")
	expectStatus(t, r, http.StatusOK)
	system := decodeBody(t, r)
	if system["version"] != "test-version" || system["os"] == "" || system["arch"] == "" {
		t.Fatalf("system info = %v", system)
	}
	if _, ok := system["memory"].(map[string]any); !ok {
		t.Fatalf("system info lacks memory: %v", system)
	}
	if system["platformPath"] != env.db.Path() || system["configPath"] != env.cfgPath {
		t.Fatalf("system paths = %v / %v", system["platformPath"], system["configPath"])
	}

	// Self-test requires operator or higher and leaves no probe topic behind.
	expectStatus(t, env.request(http.MethodGet, "/api/platform/diagnostics/selftest", "", keyHeader(viewerKey)), http.StatusForbidden)
	r = env.request(http.MethodGet, "/api/platform/diagnostics/selftest", "", keyHeader(operatorKey))
	expectStatus(t, r, http.StatusOK)
	selftest := decodeBody(t, r)
	if selftest["ok"] != true {
		t.Fatalf("self-test failed: %v", selftest)
	}
	if _, exists := env.state.Get("router.system.selftest"); exists {
		t.Fatal("self-test probe topic was not cleaned up")
	}

	// Logs: plain, filtered and matter variants.
	r = env.master(http.MethodGet, "/api/platform/diagnostics/logs?limit=20", "")
	expectStatus(t, r, http.StatusOK)
	logs := asSlice(t, decodeBody(t, r)["logs"], "logs")
	if len(logs) == 0 {
		t.Fatal("diagnostics logs are empty after logging an error")
	}
	joined, _ := json.Marshal(logs)
	if !strings.Contains(string(joined), "diagnostic probe 42") {
		t.Fatalf("logs do not contain the probe entry: %s", joined)
	}
	r = env.master(http.MethodGet, "/api/platform/diagnostics/logs?source=matter", "")
	expectStatus(t, r, http.StatusOK)
	if _, ok := decodeBody(t, r)["matter"]; !ok {
		t.Fatalf("matter logs response = %s", r.body)
	}
	r = env.master(http.MethodGet, "/api/platform/diagnostics/logs?source=all&limit=5", "")
	expectStatus(t, r, http.StatusOK)
	all := decodeBody(t, r)
	if len(asSlice(t, all["logs"], "logs")) > 5 {
		t.Fatalf("limit=5 was not applied: %d entries", len(all["logs"].([]any)))
	}
	if _, ok := all["matter"]; !ok {
		t.Fatalf("source=all lacks matter logs: %s", r.body)
	}

	// Report export.
	r = env.master(http.MethodGet, "/api/platform/diagnostics/report", "")
	expectStatus(t, r, http.StatusOK)
	if cd := r.header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".json") {
		t.Fatalf("report Content-Disposition = %q", cd)
	}
	if ct := r.header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("report Content-Type = %q", ct)
	}
	var report map[string]any
	if err := json.Unmarshal(r.body, &report); err != nil {
		t.Fatalf("report is not JSON: %v", err)
	}
	for _, key := range []string{"generatedAt", "version", "health", "system", "logs", "matterLogs"} {
		if _, ok := report[key]; !ok {
			t.Errorf("report lacks %q", key)
		}
	}
}

func TestPlatformBackups(t *testing.T) {
	env := newPlatformEnv(t, nil)
	_, operatorKey := env.createKey("op", "operator")
	_, viewerKey := env.createKey("view", "viewer")
	_, adminKey := env.createKey("adm", "admin")

	// Seed platform data so the backup has something to restore.
	expectStatus(t, env.master(http.MethodPost, "/api/platform/rooms", `{"id":"before","name":"Before backup"}`), http.StatusCreated)

	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups", "", keyHeader(operatorKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups", "", keyHeader(viewerKey)), http.StatusForbidden)
	r := env.request(http.MethodPost, "/api/platform/backups", "", keyHeader(adminKey))
	expectStatus(t, r, http.StatusCreated)
	created := asMap(t, decodeBody(t, r)["backup"], "backup")
	name, _ := created["name"].(string)
	if !strings.HasSuffix(name, ".tar.gz") || created["valid"] != true || created["size"] == float64(0) {
		t.Fatalf("created backup = %v", created)
	}
	files := asSlice(t, created["files"], "files")
	fileNames := map[string]bool{}
	for _, raw := range files {
		entry := asMap(t, raw, "file")
		fileNames[entry["name"].(string)] = true
	}
	if !fileNames["config/config.json"] || !fileNames["platform/platform.json"] {
		t.Fatalf("backup files = %v", fileNames)
	}

	// List is available to viewers.
	r = env.request(http.MethodGet, "/api/platform/backups", "", keyHeader(viewerKey))
	expectStatus(t, r, http.StatusOK)
	listOut := decodeBody(t, r)
	if listOut["dir"] == "" {
		t.Fatalf("backups dir is empty: %v", listOut)
	}
	found := false
	for _, raw := range asSlice(t, listOut["backups"], "backups") {
		if asMap(t, raw, "backup")["name"] == name {
			found = true
		}
	}
	if !found {
		t.Fatalf("created backup %q is missing from list: %v", name, listOut["backups"])
	}
	// Invalid archives on disk are reported, not hidden.
	backupDir := env.backup.Dir()
	if err := os.WriteFile(filepath.Join(backupDir, "junk.tar.gz"), []byte("not a tar"), 0o600); err != nil {
		t.Fatal(err)
	}
	r = env.master(http.MethodGet, "/api/platform/backups", "")
	expectStatus(t, r, http.StatusOK)
	for _, raw := range asSlice(t, decodeBody(t, r)["backups"], "backups") {
		meta := asMap(t, raw, "backup")
		if meta["name"] == "junk.tar.gz" && meta["valid"] != false {
			t.Fatalf("junk archive reported as valid: %v", meta)
		}
	}
	_ = os.Remove(filepath.Join(backupDir, "junk.tar.gz"))

	// Download is admin-only and returns the stored archive.
	expectStatus(t, env.request(http.MethodGet, "/api/platform/backups/"+name+"/download", "", keyHeader(viewerKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/backups/"+name+"/download", "", keyHeader(operatorKey)), http.StatusForbidden)
	r = env.request(http.MethodGet, "/api/platform/backups/"+name+"/download", "", keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	if cd := r.header.Get("Content-Disposition"); !strings.Contains(cd, name) {
		t.Fatalf("download Content-Disposition = %q", cd)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/gzip" {
		t.Fatalf("download Content-Type = %q", ct)
	}
	onDisk, err := os.ReadFile(filepath.Join(backupDir, name))
	if err != nil {
		t.Fatal(err)
	}
	if string(onDisk) != string(r.body) {
		t.Fatalf("downloaded archive differs from disk (%d vs %d bytes)", len(r.body), len(onDisk))
	}
	expectStatus(t, env.master(http.MethodGet, "/api/platform/backups/missing.tar.gz/download", ""), http.StatusNotFound)
	expectStatus(t, env.master(http.MethodGet, "/api/platform/backups/evil.txt/download", ""), http.StatusNotFound)

	// Mutate both files after the backup.
	expectStatus(t, env.master(http.MethodPost, "/api/platform/rooms", `{"id":"after","name":"After backup"}`), http.StatusCreated)
	next, err := env.srv.cloneConfig()
	if err != nil {
		t.Fatal(err)
	}
	next.Router.Name = "changed-after-backup"
	if err := config.Save(next, env.cfgPath); err != nil {
		t.Fatal(err)
	}
	env.srv.setConfig(next)

	// Restore is admin-only.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups/"+name+"/restore", "", keyHeader(operatorKey)), http.StatusForbidden)

	r = env.request(http.MethodPost, "/api/platform/backups/"+name+"/restore", "", keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	out := decodeBody(t, r)
	result := asMap(t, out["result"], "result")
	if result["platformRestored"] != true {
		t.Fatalf("restore result = %v", result)
	}
	restoredFiles := map[string]bool{}
	for _, raw := range asSlice(t, result["files"], "files") {
		restoredFiles[raw.(string)] = true
	}
	if !restoredFiles["config/config.json"] || !restoredFiles["platform/platform.json"] {
		t.Fatalf("restored files = %v", restoredFiles)
	}
	// Config was reloaded by the callback.
	if got := env.srv.cfg().Router.Name; got == "changed-after-backup" {
		t.Fatalf("config was not reloaded after restore (name=%q)", got)
	}
	// Platform store was reloaded in place: the post-backup room is gone and
	// the pre-backup room is back in the same store instance.
	snap := env.db.Snapshot()
	roomIDs := map[string]bool{}
	for _, room := range snap.Rooms {
		roomIDs[room.ID] = true
	}
	if roomIDs["after"] || !roomIDs["before"] {
		t.Fatalf("platform store was not restored in place: %v", roomIDs)
	}
	// A pre-restore copy of the previous files exists next to the originals.
	entries, err := os.ReadDir(env.dir)
	if err != nil {
		t.Fatal(err)
	}
	preRestore := 0
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".pre-restore-") {
			preRestore++
		}
	}
	if preRestore == 0 {
		t.Fatal("restore did not keep pre-restore copies")
	}
	expectStatus(t, env.master(http.MethodPost, "/api/platform/backups/missing.tar.gz/restore", ""), http.StatusNotFound)

	// Import round-trips the archive under a chosen name.
	r = env.request(http.MethodPost, "/api/platform/backups/import?name=imported-one.tar.gz", string(onDisk), map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": adminKey,
	})
	expectStatus(t, r, http.StatusCreated)
	imported := asMap(t, decodeBody(t, r)["backup"], "backup")
	if imported["name"] != "imported-one.tar.gz" || imported["imported"] != true || imported["valid"] != true {
		t.Fatalf("imported backup = %v", imported)
	}
	// Importing the same name again picks a fresh unique name.
	r = env.request(http.MethodPost, "/api/platform/backups/import?name=imported-one.tar.gz", string(onDisk), map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": adminKey,
	})
	expectStatus(t, r, http.StatusCreated)
	second := asMap(t, decodeBody(t, r)["backup"], "backup")
	if second["name"] == "imported-one.tar.gz" {
		t.Fatalf("duplicate import overwrote the existing archive")
	}
	// X-Backup-Name header and default generated name.
	r = env.request(http.MethodPost, "/api/platform/backups/import", string(onDisk), map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": adminKey, "X-Backup-Name": "header-name.tar.gz",
	})
	expectStatus(t, r, http.StatusCreated)
	if got := asMap(t, decodeBody(t, r)["backup"], "backup")["name"]; got != "header-name.tar.gz" {
		t.Fatalf("X-Backup-Name produced %v", got)
	}
	r = env.request(http.MethodPost, "/api/platform/backups/import", string(onDisk), map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": adminKey,
	})
	expectStatus(t, r, http.StatusCreated)
	if got := asMap(t, decodeBody(t, r)["backup"], "backup")["name"].(string); !strings.HasPrefix(got, "imported-") {
		t.Fatalf("default import name = %q", got)
	}
	// A traversal-ish name is not trusted and falls back to a generated name.
	r = env.request(http.MethodPost, "/api/platform/backups/import?name=../evil.tar.gz", string(onDisk), map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": adminKey,
	})
	expectStatus(t, r, http.StatusCreated)
	if got := asMap(t, decodeBody(t, r)["backup"], "backup")["name"].(string); got == "../evil.tar.gz" || strings.Contains(got, "..") {
		t.Fatalf("unsafe import name accepted: %q", got)
	}
	// Garbage and empty uploads are rejected.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups/import?name=bad.tar.gz", "not a tar archive", map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": adminKey,
	}), http.StatusBadRequest)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups/import?name=empty.tar.gz", "", map[string]string{
		"X-API-Key": adminKey,
	}), http.StatusBadRequest)
	// Import is admin-only.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/backups/import?name=x.tar.gz", string(onDisk), map[string]string{
		"Content-Type": "application/gzip", "X-API-Key": operatorKey,
	}), http.StatusForbidden)

	// Delete is admin-only.
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/backups/imported-one.tar.gz", "", keyHeader(viewerKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/backups/imported-one.tar.gz", "", keyHeader(adminKey)), http.StatusOK)
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/backups/imported-one.tar.gz", "", keyHeader(adminKey)), http.StatusNotFound)
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/backups/evil.txt", "", keyHeader(adminKey)), http.StatusNotFound)
}

func TestPlatformBackupSettings(t *testing.T) {
	env := newPlatformEnv(t, nil)
	_, operatorKey := env.createKey("op", "operator")
	_, viewerKey := env.createKey("view", "viewer")
	_, adminKey := env.createKey("adm", "admin")

	// Defaults are visible to viewers together with the backup list.
	r := env.request(http.MethodGet, "/api/platform/backups", "", keyHeader(viewerKey))
	expectStatus(t, r, http.StatusOK)
	settings := asMap(t, decodeBody(t, r)["settings"], "settings")
	if settings["auto"] != false || settings["intervalHours"] != float64(24) || settings["keep"] != float64(10) {
		t.Fatalf("default backup settings = %v", settings)
	}

	body := `{"auto":true,"intervalHours":6,"keep":5}`
	for _, key := range []string{viewerKey, operatorKey} {
		expectStatus(t, env.request(http.MethodPut, "/api/platform/backups/settings", body, keyHeader(key)), http.StatusForbidden)
	}
	// Invalid values are rejected.
	expectStatus(t, env.master(http.MethodPut, "/api/platform/backups/settings", `{"auto":true,"intervalHours":0,"keep":5}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPut, "/api/platform/backups/settings", `{"auto":true,"intervalHours":24,"keep":0}`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPut, "/api/platform/backups/settings", `not json`), http.StatusBadRequest)

	r = env.request(http.MethodPut, "/api/platform/backups/settings", body, keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	out := asMap(t, decodeBody(t, r)["settings"], "settings")
	if out["auto"] != true || out["intervalHours"] != float64(6) || out["keep"] != float64(5) || out["nextAutoAt"] == nil {
		t.Fatalf("updated settings response = %v", out)
	}
	stored := env.db.Snapshot().Backup
	if !stored.Auto || stored.IntervalHours != 6 || stored.Keep != 5 {
		t.Fatalf("persisted settings = %+v", stored)
	}
	// A partial update keeps omitted fields.
	r = env.master(http.MethodPut, "/api/platform/backups/settings", `{"keep":7}`)
	expectStatus(t, r, http.StatusOK)
	out = asMap(t, decodeBody(t, r)["settings"], "settings")
	if out["auto"] != true || out["intervalHours"] != float64(6) || out["keep"] != float64(7) {
		t.Fatalf("partial update = %v", out)
	}
	foundAudit := false
	for _, ev := range env.db.Snapshot().SecurityLog {
		if ev.Kind == "backup_settings_updated" && ev.OK {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Fatal("backup_settings_updated was not logged")
	}
}

// TestPluginHelperProcess is not a real test: it is re-executed as the plugin
// executable by the Plugin System tests. It reads the JSON payload from stdin
// and writes a JSON result to stdout.
func TestPluginHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_PLUGIN_HELPER") != "1" {
		return
	}
	var payload map[string]any
	_ = json.NewDecoder(os.Stdin).Decode(&payload)
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"greeting": "hello",
		"echo":     payload,
		"envSeen":  os.Getenv("PLUGIN_SECRET"),
	})
	os.Exit(0)
}

func TestPlatformPlugins(t *testing.T) {
	env := newPlatformEnv(t, nil)
	_, operatorKey := env.createKey("op", "operator")
	_, viewerKey := env.createKey("view", "viewer")
	_, adminKey := env.createKey("adm", "admin")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	commandJSON, _ := json.Marshal([]string{exe, "-test.run=^TestPluginHelperProcess$"})
	pluginBody := func(id string, enabled bool) string {
		return fmt.Sprintf(`{"id":%q,"name":"Echo plugin","command":%s,"env":{"GO_WANT_PLUGIN_HELPER":"1","PLUGIN_SECRET":"top-secret"},"timeoutMs":15000,"enabled":%v}`, id, commandJSON, enabled)
	}

	// Plugin administration is admin-only.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins", pluginBody("echo", true), keyHeader(operatorKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins", pluginBody("echo", true), keyHeader(viewerKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/plugins/history", "", keyHeader(operatorKey)), http.StatusForbidden)

	// Creating through the admin key.
	r := env.request(http.MethodPost, "/api/platform/plugins", pluginBody("echo", true), keyHeader(adminKey))
	expectStatus(t, r, http.StatusCreated)
	created := asMap(t, decodeBody(t, r)["plugin"], "plugin")
	if created["id"] != "echo" || created["timeoutMs"] != float64(15000) || created["createdAt"] == nil {
		t.Fatalf("created plugin = %v", created)
	}
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins", pluginBody("echo", true), keyHeader(adminKey)), http.StatusConflict)

	// Validation.
	invalid := []string{
		`{"id":"nocommand","enabled":true}`,
		`{"id":"badtimeout","command":["x"],"timeoutMs":50,"enabled":true}`,
		`{"id":"badenv","command":["x"],"env":{"BAD NAME":"1"},"enabled":true}`,
		`{"id":"bad id","command":["x"],"enabled":true}`,
		`{bad`,
	}
	for _, body := range invalid {
		if r := env.request(http.MethodPost, "/api/platform/plugins", body, keyHeader(adminKey)); r.code != http.StatusBadRequest {
			t.Errorf("invalid plugin %s: status = %d, want 400 (%s)", body, r.code, r.body)
		}
	}
	// Disabled plugin.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins", pluginBody("asleep", false), keyHeader(adminKey)), http.StatusCreated)

	// Env is redacted for non-admins but visible to admins.
	r = env.request(http.MethodGet, "/api/platform/plugins", "", keyHeader(viewerKey))
	expectStatus(t, r, http.StatusOK)
	listed := asSlice(t, decodeBody(t, r)["plugins"], "plugins")
	if len(listed) != 2 {
		t.Fatalf("plugins list = %v", listed)
	}
	for _, raw := range listed {
		item := asMap(t, raw, "plugin item")
		p := asMap(t, item["plugin"], "plugin")
		envMap := asMap(t, p["env"], "env")
		if envMap["PLUGIN_SECRET"] != "***" || envMap["GO_WANT_PLUGIN_HELPER"] != "***" {
			t.Fatalf("plugin env not redacted for non-admin: %v", envMap)
		}
		if item["stats"] == nil {
			t.Fatalf("plugin item has no stats: %v", item)
		}
	}
	r = env.request(http.MethodGet, "/api/platform/plugins/echo", "", keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	if got := asMap(t, asMap(t, decodeBody(t, r)["plugin"], "plugin")["env"], "env")["PLUGIN_SECRET"]; got != "top-secret" {
		t.Fatalf("admin does not see plugin env: %v", got)
	}
	expectStatus(t, env.request(http.MethodGet, "/api/platform/plugins/missing", "", keyHeader(adminKey)), http.StatusNotFound)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/plugins/echo", "", keyHeader(viewerKey)), http.StatusForbidden)

	// Invoke the helper process.
	r = env.request(http.MethodPost, "/api/platform/plugins/echo/invoke", `{"payload":{"n":7,"text":"hi"},"timeoutMs":10000}`, keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	inv := decodeBody(t, r)
	if inv["ok"] != true || inv["pluginId"] != "echo" || inv["exitCode"] != float64(0) {
		t.Fatalf("invocation = %v", inv)
	}
	output := asMap(t, inv["output"], "output")
	if output["greeting"] != "hello" || output["envSeen"] != "top-secret" {
		t.Fatalf("plugin output = %v", output)
	}
	echo := asMap(t, output["echo"], "echo")
	if echo["n"] != float64(7) || echo["text"] != "hi" {
		t.Fatalf("plugin echo payload = %v", echo)
	}
	if id, _ := inv["id"].(string); id == "" {
		t.Fatalf("invocation has no id: %v", inv)
	}
	// Plugin errors.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins/missing/invoke", `{}`, keyHeader(adminKey)), http.StatusNotFound)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins/asleep/invoke", `{}`, keyHeader(adminKey)), http.StatusConflict)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins/echo/invoke", `{"payload":{},"timeoutMs":50}`, keyHeader(adminKey)), http.StatusBadRequest)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins/echo/invoke", `{bad`, keyHeader(adminKey)), http.StatusBadRequest)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins/echo/invoke", `{}`, keyHeader(operatorKey)), http.StatusForbidden)

	// History and stats.
	r = env.request(http.MethodGet, "/api/platform/plugins/history?limit=10", "", keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	histOut := decodeBody(t, r)
	history := asSlice(t, histOut["history"], "history")
	if len(history) != 1 || asMap(t, history[0], "invocation")["pluginId"] != "echo" {
		t.Fatalf("plugin history = %v", history)
	}
	stats := asMap(t, histOut["stats"], "stats")
	echoStats := asMap(t, stats["echo"], "echo stats")
	if echoStats["invocations"] != float64(1) || echoStats["failures"] != float64(0) || echoStats["lastOk"] != true {
		t.Fatalf("echo stats = %v", echoStats)
	}

	// Update.
	updateBody := fmt.Sprintf(`{"name":"Echo v2","command":%s,"env":{"GO_WANT_PLUGIN_HELPER":"1"},"timeoutMs":20000,"enabled":true}`, commandJSON)
	r = env.request(http.MethodPut, "/api/platform/plugins/echo", updateBody, keyHeader(adminKey))
	expectStatus(t, r, http.StatusOK)
	if got := asMap(t, decodeBody(t, r)["plugin"], "plugin")["name"]; got != "Echo v2" {
		t.Fatalf("updated plugin name = %v", got)
	}
	expectStatus(t, env.request(http.MethodPut, "/api/platform/plugins/missing", updateBody, keyHeader(adminKey)), http.StatusNotFound)
	expectStatus(t, env.request(http.MethodPut, "/api/platform/plugins/echo", `{"name":"x","command":[]}`, keyHeader(adminKey)), http.StatusBadRequest)

	// Delete.
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/plugins/echo", "", keyHeader(operatorKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/plugins/echo", "", keyHeader(adminKey)), http.StatusOK)
	expectStatus(t, env.request(http.MethodDelete, "/api/platform/plugins/echo", "", keyHeader(adminKey)), http.StatusNotFound)
	expectStatus(t, env.request(http.MethodPost, "/api/platform/plugins/echo/invoke", `{}`, keyHeader(adminKey)), http.StatusNotFound)
}

/* ----------------------------------------------------- Matter controller */

func TestPlatformMatterStatusAndControllerProxy(t *testing.T) {
	env := newPlatformEnv(t, nil)
	_, viewerKey := env.createKey("view", "viewer")

	r := env.master(http.MethodGet, "/api/platform/matter/status", "")
	expectStatus(t, r, http.StatusOK)
	status := decodeBody(t, r)
	if status["enabled"] != false || status["mode"] != "off" {
		t.Fatalf("matter status = %v", status)
	}
	cfgView := asMap(t, status["config"], "config")
	passcode, _ := cfgView["passcode"].(float64)
	if passcode == 0 || cfgView["deviceName"] == nil || cfgView["endpoints"] != float64(0) {
		t.Fatalf("matter config view = %v", cfgView)
	}
	mgrStatus := asMap(t, status["status"], "status")
	if mgrStatus["running"] != false || mgrStatus["state"] != "stopped" {
		t.Fatalf("manager status = %v", mgrStatus)
	}

	// Sidecar disabled/not running: controller proxy reports 503.
	expectStatus(t, env.master(http.MethodGet, "/api/platform/matter/controller/nodes", ""), http.StatusServiceUnavailable)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/matter/controller/discover", `{}`), http.StatusServiceUnavailable)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/matter/controller/commission", `{}`), http.StatusServiceUnavailable)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/matter/controller/decommission", `{}`), http.StatusServiceUnavailable)
	// Malformed JSON is rejected before reaching the sidecar.
	expectStatus(t, env.master(http.MethodPost, "/api/platform/matter/controller/discover", `{bad`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/matter/controller/commission", `{bad`), http.StatusBadRequest)
	expectStatus(t, env.master(http.MethodPost, "/api/platform/matter/controller/decommission", `{bad`), http.StatusBadRequest)
	// Viewers cannot drive controller operations.
	expectStatus(t, env.request(http.MethodPost, "/api/platform/matter/controller/discover", `{}`, keyHeader(viewerKey)), http.StatusForbidden)
	expectStatus(t, env.request(http.MethodGet, "/api/platform/matter/controller/nodes", "", keyHeader(viewerKey)), http.StatusServiceUnavailable)

	// Without a matter manager the routes also degrade to 503 instead of panicking.
	bare := New(Options{Config: env.srv.cfg()})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/platform/matter/controller/nodes", nil)
	bare.handleControllerNodes(rec, req, platformActor{Role: roleAdmin})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil matter manager status = %d, want 503", rec.Code)
	}
}
