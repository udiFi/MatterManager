package web

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/platform"
)

// platformRole is one of the three access levels of the platform API.
type platformRole string

const (
	roleViewer   platformRole = "viewer"
	roleOperator platformRole = "operator"
	roleAdmin    platformRole = "admin"
)

func roleRank(r platformRole) int {
	switch r {
	case roleAdmin:
		return 3
	case roleOperator:
		return 2
	case roleViewer:
		return 1
	default:
		return 0
	}
}

func normalizeRole(raw string) platformRole {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(roleAdmin):
		return roleAdmin
	case string(roleOperator):
		return roleOperator
	case string(roleViewer):
		return roleViewer
	default:
		return roleViewer
	}
}

// platformActor identifies who is calling a platform endpoint and with what
// privileges. The master token and password sessions are always admin; API
// keys carry their own role.
type platformActor struct {
	Role  platformRole
	Name  string
	KeyID string
	Via   string
}

// extractAPIKey returns a platform API key from the request headers or query.
func extractAPIKey(r *http.Request) string {
	if key := strings.TrimSpace(r.Header.Get("X-API-Key")); key != "" {
		return key
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		key := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		if strings.HasPrefix(key, "rmk_") {
			return key
		}
	}
	if key := strings.TrimSpace(r.URL.Query().Get("api_key")); key != "" {
		return key
	}
	if key := strings.TrimSpace(r.URL.Query().Get("token")); strings.HasPrefix(key, "rmk_") {
		return key
	}
	return ""
}

// platformActorFor resolves the caller. Unlike authenticate it also accepts
// role-scoped API keys, which is required by the platform API and WebSocket.
func (s *Server) platformActorFor(r *http.Request) (platformActor, bool) {
	cfg := s.cfg()
	if cfg == nil {
		return platformActor{}, false
	}
	auth := cfg.Web.Auth
	if token := extractToken(r); token != "" && auth.Token != "" && constantTimeEqual(token, auth.Token) {
		return platformActor{Role: roleAdmin, Name: "token", Via: "token"}, true
	}
	if key := extractAPIKey(r); key != "" {
		if s.opts.Platform == nil {
			return platformActor{}, false
		}
		now := time.Now().UnixMilli()
		hash := platform.HashAPIKey(key)
		var found *platform.APIKey
		for _, candidate := range s.opts.Platform.Snapshot().APIKeys {
			if candidate.Revoked {
				continue
			}
			if candidate.ExpiresAt > 0 && now > candidate.ExpiresAt {
				continue
			}
			if subtle.ConstantTimeCompare([]byte(hash), []byte(candidate.Hash)) == 1 {
				copied := candidate
				found = &copied
				break
			}
		}
		if found == nil {
			return platformActor{}, false
		}
		if now-found.LastUsedAt > 60_000 {
			id := found.ID
			_ = s.opts.Platform.Update(func(d *platform.Data) error {
				for i := range d.APIKeys {
					if d.APIKeys[i].ID == id {
						d.APIKeys[i].LastUsedAt = now
					}
				}
				return nil
			})
		}
		return platformActor{Role: normalizeRole(found.Role), Name: "key:" + found.ID, KeyID: found.ID, Via: "api-key"}, true
	}
	if auth.Mode == "password" {
		if cookie, err := r.Cookie("rm_session"); err == nil {
			if sess, ok := s.auth.Get(cookie.Value); ok {
				return platformActor{Role: roleAdmin, Name: sess.User, Via: "session"}, true
			}
		}
	}
	if auth.Mode == "none" {
		return platformActor{Role: roleAdmin, Name: "anonymous", Via: "none"}, true
	}
	return platformActor{}, false
}

// platform wraps a handler with authentication, role checks and CSRF
// protection for state-changing requests.
func (s *Server) platform(min platformRole, next func(http.ResponseWriter, *http.Request, platformActor)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, ok := s.platformActorFor(r)
		if !ok {
			if extractAPIKey(r) != "" {
				s.recordSecurity(r, "api_key_rejected", "unknown", "invalid or expired API key", false)
			}
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.sameOrigin(r) {
			writeError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		if roleRank(actor.Role) < roleRank(min) {
			s.recordSecurity(r, "access_denied", actor.Name,
				fmt.Sprintf("%s %s requires role %s", r.Method, r.URL.Path, min), false)
			writeError(w, http.StatusForbidden, "insufficient role: "+string(min)+" required")
			return
		}
		next(w, r, actor)
	}
}

// recordSecurity appends an entry to the persistent security journal.
func (s *Server) recordSecurity(r *http.Request, kind, actor, detail string, ok bool) {
	if s.opts.Platform == nil {
		return
	}
	event := platform.SecurityEvent{
		TS:     time.Now().UnixMilli(),
		Kind:   kind,
		Actor:  actor,
		Remote: clientIP(r),
		Detail: detail,
		OK:     ok,
	}
	if err := s.opts.Platform.AppendSecurityEvent(event); err == nil {
		s.hub.Publish("audit", event)
	}
}

// platformChanged notifies WebSocket/SSE clients about a platform mutation.
func (s *Server) platformChanged(kind, detail string) {
	s.hub.Publish("platform", map[string]any{
		"kind":   kind,
		"detail": detail,
		"ts":     time.Now().UnixMilli(),
	})
}

func (s *Server) platformSnapshot() platform.Data {
	if s.opts.Platform == nil {
		return platform.Data{DeviceMeta: map[string]platform.DeviceMeta{}, Controller: map[string]string{}}
	}
	return s.opts.Platform.Snapshot()
}

// saveConfig validates, persists and applies a new configuration.
func (s *Server) saveConfig(w http.ResponseWriter, next *config.Config) bool {
	cur := s.cfg()
	if cur == nil {
		writeError(w, http.StatusInternalServerError, "configuration is not loaded")
		return false
	}
	next.Path = cur.Path
	errs, warnings := config.Validate(next)
	if len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"error": "validation failed", "details": errs, "warnings": warnings,
		})
		return false
	}
	if err := config.Save(next, cur.Path); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if s.opts.Reload != nil {
		if err := s.opts.Reload(next); err != nil {
			writeError(w, http.StatusInternalServerError, "saved, but reload failed: "+err.Error())
			return false
		}
	} else {
		s.setConfig(next)
	}
	return true
}

// cloneConfig returns a deep copy of the current configuration.
func (s *Server) cloneConfig() (*config.Config, error) {
	cur := s.cfg()
	if cur == nil {
		return nil, fmt.Errorf("configuration is not loaded")
	}
	data, err := json.Marshal(cur)
	if err != nil {
		return nil, err
	}
	var out config.Config
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	if out.Actions == nil {
		out.Actions = map[string]*config.Action{}
	}
	out.Path = cur.Path
	return &out, nil
}

func parseLimit(raw string, def, max int) int {
	if raw == "" {
		return def
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return def
	}
	if max > 0 && value > max {
		return max
	}
	return value
}

func parseInt64(raw string) int64 {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value < 0 {
		return 0
	}
	return value
}

func findDevice(cfg *config.Config, id string) *config.Device {
	if cfg == nil {
		return nil
	}
	for i := range cfg.Devices {
		if cfg.Devices[i].ID == id {
			return &cfg.Devices[i]
		}
	}
	return nil
}

// handlePlatformOverview summarises every subsystem for the platform tab.
func (s *Server) handlePlatformOverview(w http.ResponseWriter, r *http.Request, actor platformActor) {
	cfg := s.cfg()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "configuration is not loaded")
		return
	}
	snap := s.platformSnapshot()
	counts := map[string]any{
		"devices":     len(cfg.Devices),
		"endpoints":   len(cfg.Endpoints),
		"buttons":     len(cfg.Buttons),
		"actions":     len(cfg.Actions),
		"filters":     len(cfg.Filters),
		"rooms":       len(snap.Rooms),
		"templates":   len(snap.Templates),
		"automations": len(snap.Automations),
		"plugins":     len(snap.Plugins),
		"apiKeys":     len(snap.APIKeys),
		"relayGroups": len(snap.RelayGroups),
		"sensors":     0,
		"relays":      0,
	}
	for i := range cfg.Devices {
		counts["sensors"] = counts["sensors"].(int) + len(cfg.Devices[i].Sensors)
		counts["relays"] = counts["relays"].(int) + len(cfg.Devices[i].Controls)
	}
	if s.opts.Backup != nil {
		counts["backups"] = len(s.opts.Backup.List())
	}

	matterStatus := map[string]any{}
	if s.opts.Matter != nil {
		matterStatus = s.opts.Matter.Status()
	}
	matterState, _ := matterStatus["state"].(string)
	sidecar, _ := matterStatus["sidecar"].(map[string]any)
	controllerNodes := 0
	if sidecar != nil {
		if controller, ok := sidecar["controller"].(map[string]any); ok {
			if n, ok := controller["nodes"].(float64); ok {
				controllerNodes = int(n)
			}
		}
	}

	warnings := []string{}
	if errs, warns := config.Validate(cfg); len(errs) > 0 {
		warnings = append(warnings, fmt.Sprintf("%d configuration error(s)", len(errs)))
	} else {
		warnings = append(warnings, warns...)
	}
	if s.opts.Platform != nil {
		warnings = append(warnings, s.opts.Platform.Warnings()...)
	}

	type subsystem struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail,omitempty"`
	}
	add := func(list *[]subsystem, id, name, status, detail string) {
		*list = append(*list, subsystem{ID: id, Name: name, Status: status, Detail: detail})
	}
	subsystems := make([]subsystem, 0, 14)
	platformStatus, platformDetail := "ok", "data/platform.json"
	if s.opts.Platform == nil {
		platformStatus, platformDetail = "error", "platform store is not open"
	} else if len(s.opts.Platform.Warnings()) > 0 {
		platformStatus, platformDetail = "degraded", strings.Join(s.opts.Platform.Warnings(), "; ")
	}
	add(&subsystems, "platform", "Platform storage", platformStatus, platformDetail)
	add(&subsystems, "security", "Security Manager", "ok",
		fmt.Sprintf("auth mode %s, %d API key(s)", cfg.Web.Auth.Mode, len(snap.APIKeys)))

	matterEnabled := cfg.Matter.Enabled && cfg.Matter.Mode == "sidecar"
	bridgeStatus := "disabled"
	if matterEnabled {
		bridgeStatus = matterState
		if bridgeStatus == "" {
			bridgeStatus = "unknown"
		}
	}
	bridgeDetail := fmt.Sprintf("%d endpoint(s), %d button(s)", len(cfg.Endpoints), len(cfg.Buttons))
	if sidecar != nil {
		if skipped, ok := sidecar["skipped"].([]any); ok && len(skipped) > 0 {
			bridgeDetail += fmt.Sprintf(", %d skipped", len(skipped))
			if bridgeStatus == "running" {
				bridgeStatus = "degraded"
			}
		}
	}
	add(&subsystems, "matter-core", "Matter Core", bridgeStatus, "sidecar mode, port "+strconv.Itoa(cfg.Matter.Port))
	add(&subsystems, "matter-bridge", "Matter Bridge", bridgeStatus, bridgeDetail)
	controllerStatus := "disabled"
	if matterEnabled {
		if matterState == "running" {
			controllerStatus = "ok"
		} else {
			controllerStatus = matterState
		}
	}
	add(&subsystems, "matter-controller", "Matter Controller", controllerStatus,
		fmt.Sprintf("%d commissioned node(s)", controllerNodes))

	deviceStatus, deviceDetail := "ok", fmt.Sprintf("%d device(s)", len(cfg.Devices))
	if s.opts.Devices != nil {
		failing := 0
		for _, st := range s.opts.Devices.Snapshot() {
			if st.LastError != "" {
				failing++
			}
		}
		if failing > 0 {
			deviceStatus, deviceDetail = "degraded", fmt.Sprintf("%d of %d device(s) failing", failing, len(cfg.Devices))
		}
	}
	add(&subsystems, "devices", "Device Manager", deviceStatus, deviceDetail)
	historyTopics := 0
	if s.opts.Store != nil {
		historyTopics = len(s.opts.Store.Snapshot())
	}
	add(&subsystems, "sensors", "Sensor Engine", "ok",
		fmt.Sprintf("%d sensor(s), %d history topic(s)", counts["sensors"], historyTopics))
	add(&subsystems, "relays", "Relay Engine", "ok", fmt.Sprintf("%d relay(s), %d group(s)", counts["relays"], len(snap.RelayGroups)))

	automationStatus := "ok"
	automationDetail := fmt.Sprintf("%d automation(s)", len(snap.Automations))
	if s.opts.Automation != nil {
		runs := s.opts.Automation.Runs(1)
		if len(runs) > 0 && !runs[0].OK {
			automationStatus, automationDetail = "degraded", "last run failed: "+runs[0].Error
		}
	}
	add(&subsystems, "automation", "Automation Engine", automationStatus, automationDetail)

	httpStatus, httpDetail := "ok", "HTTP engine"
	if s.opts.HTTP != nil {
		stats := s.opts.HTTP.Stats()
		httpDetail = fmt.Sprintf("%d request(s), %d failure(s), %d queue(s)", stats.Requests, stats.Failures, len(stats.Queues))
		if stats.InFlight > 0 {
			httpDetail += fmt.Sprintf(", %d in flight", stats.InFlight)
		}
	}
	add(&subsystems, "http", "HTTP Engine", httpStatus, httpDetail)
	add(&subsystems, "network", "Network Manager", "ok", "interfaces, routes, neighbours, DNS, ping")

	diagnosticsStatus := "ok"
	if s.opts.Diagnostics != nil {
		report := s.opts.Diagnostics.Health()
		diagnosticsStatus = report.Status
	}
	add(&subsystems, "diagnostics", "Diagnostics", diagnosticsStatus, "health, system info, self-test, logs")

	backupStatus, backupDetail := "ok", "no backups yet"
	if s.opts.Backup != nil {
		backupDetail = fmt.Sprintf("%d archive(s) in %s", len(s.opts.Backup.List()), s.opts.Backup.Dir())
	}
	add(&subsystems, "backup", "Backup Manager", backupStatus, backupDetail)
	add(&subsystems, "plugins", "Plugin System", "ok", fmt.Sprintf("%d plugin(s)", len(snap.Plugins)))

	writeJSON(w, http.StatusOK, map[string]any{
		"version":      s.opts.Version,
		"uptimeSec":    int(time.Since(s.started).Seconds()),
		"time":         time.Now().UnixMilli(),
		"configPath":   cfg.Path,
		"platformPath": s.platformPath(),
		"actor":        map[string]any{"name": actor.Name, "role": actor.Role, "via": actor.Via},
		"counts":       counts,
		"matter": map[string]any{
			"enabled":         matterEnabled,
			"mode":            cfg.Matter.Mode,
			"state":           matterState,
			"running":         matterStatus["running"],
			"commissioned":    sidecarCommissioned(sidecar),
			"controllerNodes": controllerNodes,
		},
		"subsystems": subsystems,
		"warnings":   warnings,
	})
}

func (s *Server) platformPath() string {
	if s.opts.Platform == nil {
		return ""
	}
	return s.opts.Platform.Path()
}

func sidecarCommissioned(sidecar map[string]any) any {
	if sidecar == nil {
		return false
	}
	return sidecar["commissioned"]
}

// handleSecurityEvents returns the persistent security journal, newest first.
func (s *Server) handleSecurityEvents(w http.ResponseWriter, r *http.Request, _ platformActor) {
	limit := parseLimit(r.URL.Query().Get("limit"), 100, 500)
	if s.opts.Platform == nil {
		writeJSON(w, http.StatusOK, map[string]any{"events": []platform.SecurityEvent{}})
		return
	}
	log := s.opts.Platform.Snapshot().SecurityLog
	out := make([]platform.SecurityEvent, 0, limit)
	for i := len(log) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, log[i])
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events":  out,
		"total":   len(log),
		"maxSize": platform.MaxSecurityEvents,
	})
}
