// Package web serves the embedded control panel and the HTTP API.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/automation"
	"router-matter/internal/backup"
	"router-matter/internal/collect"
	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/diagnostics"
	"router-matter/internal/filters"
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

type Options struct {
	ConfigPath string
	Config     *config.Config
	Store      *state.Store
	Actions    *actions.Runner
	Filters    *filters.Engine
	Collector  *collect.Manager
	Devices    *devices.Manager
	Matter     *matter.Manager
	Sink       *logging.Sink
	Version    string
	Reload     func(*config.Config) error

	// Platform subsystems (optional: legacy tests construct Options without them).
	Platform      *platform.Store
	HTTP          *httpengine.Engine
	Sensors       *sensors.Engine
	Relays        *relays.Engine
	Automation    *automation.Engine
	Plugins       *plugins.Engine
	Backup        *backup.Manager
	Diagnostics   *diagnostics.Engine
	Network       *netmgr.Engine
	RestoreBackup func(string) (backup.RestoreResult, error)
}

type Server struct {
	opts    Options
	hub     *Hub
	auth    *sessionStore
	limiter *loginLimiter
	setupMu sync.Mutex
	http    *http.Server

	mu       sync.RWMutex
	triggers []filters.Trigger
	started  time.Time
}

func New(opts Options) *Server {
	return &Server{
		opts:    opts,
		hub:     NewHub(),
		auth:    newSessionStore(),
		limiter: newLoginLimiter(),
		started: time.Now(),
	}
}

func (s *Server) cfg() *config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.opts.Config
}

func (s *Server) setConfig(cfg *config.Config) {
	s.mu.Lock()
	s.opts.Config = cfg
	s.mu.Unlock()
}

func (s *Server) Start() error {
	cfg := s.cfg()
	if !cfg.Web.Enabled {
		return nil
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleIndex)
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS()))))

	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/logout", s.handleLogout)
	mux.HandleFunc("GET /api/session", s.handleSession)

	mux.HandleFunc("GET /api/state", s.protect(s.handleState))
	mux.HandleFunc("GET /api/state/series", s.protect(s.handleSeries))
	mux.HandleFunc("GET /api/devices", s.protect(s.handleDevices))
	mux.HandleFunc("POST /api/devices/{id}/poll", s.protect(s.handleDevicePoll))
	mux.HandleFunc("POST /api/devices/{id}/controls/{control}", s.protect(s.handleDeviceControl))
	mux.HandleFunc("GET /api/config", s.protect(s.handleGetConfig))
	mux.HandleFunc("PUT /api/config", s.protect(s.handlePutConfig))
	mux.HandleFunc("GET /api/logs", s.protect(s.handleLogs))
	mux.HandleFunc("GET /api/audit", s.protect(s.handleAudit))
	mux.HandleFunc("GET /api/filters/triggers", s.protect(s.handleTriggers))
	mux.HandleFunc("POST /api/actions/{id}", s.protect(s.handleRunAction))
	mux.HandleFunc("POST /api/collect", s.protect(s.handleCollect))
	mux.HandleFunc("POST /api/password", s.protect(s.handlePassword))
	mux.HandleFunc("GET /api/events", s.protect(s.handleEvents))

	mux.HandleFunc("GET /api/matter", s.protect(s.handleMatter))
	mux.HandleFunc("POST /api/matter/commission", s.protect(s.handleMatterCommission))
	mux.HandleFunc("POST /api/matter/restart", s.protect(s.handleMatterRestart))
	mux.HandleFunc("GET /api/matter/qr.svg", s.protect(s.handleQR))

	mux.HandleFunc("GET /api/bridge/config", s.tokenOnly(s.handleBridgeConfig))
	mux.HandleFunc("GET /api/bridge/state", s.tokenOnly(s.handleBridgeState))
	mux.HandleFunc("POST /api/bridge/command", s.tokenOnly(s.handleBridgeCommand))

	s.registerPlatformRoutes(mux)

	s.http = &http.Server{
		Addr:              net.JoinHostPort(cfg.Web.Host, fmt.Sprint(cfg.Web.Port)),
		Handler:           s.recoverer(securityHeaders(mux)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	s.startEventPumps()
	return s.http.ListenAndServe()
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s.http == nil {
		return nil
	}
	return s.http.Shutdown(ctx)
}

func (s *Server) Reconfigure(cfg *config.Config) {
	s.setConfig(cfg)
	if s.http != nil {
		s.http.Addr = net.JoinHostPort(cfg.Web.Host, fmt.Sprint(cfg.Web.Port))
	}
}

// securityHeaders adds defensive response headers to every panel and API
// response. The HTML entry point additionally sets its own Content-Security-
// Policy in handleIndex.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				writeError(w, http.StatusInternalServerError, fmt.Sprintf("internal error: %v", rec))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) protect(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := s.authenticate(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !s.sameOrigin(r) {
			writeError(w, http.StatusForbidden, "cross-origin request rejected")
			return
		}
		_ = user
		next(w, r)
	}
}

func (s *Server) tokenOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cfg := s.cfg()
		token := extractToken(r)
		if token == "" || cfg.Web.Auth.Token == "" || !constantTimeEqual(token, cfg.Web.Auth.Token) {
			writeError(w, http.StatusUnauthorized, "invalid bridge token")
			return
		}
		next(w, r)
	}
}

func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	if t := r.Header.Get("X-Auth-Token"); t != "" {
		return t
	}
	return r.URL.Query().Get("token")
}

func (s *Server) authenticate(r *http.Request) (string, bool) {
	cfg := s.cfg()
	auth := cfg.Web.Auth
	if auth.Mode == "none" {
		return "anonymous", true
	}
	if token := extractToken(r); token != "" && auth.Token != "" && constantTimeEqual(token, auth.Token) {
		return "token", true
	}
	if auth.Mode == "password" {
		if cookie, err := r.Cookie("rm_session"); err == nil {
			if sess, ok := s.auth.Get(cookie.Value); ok {
				return sess.User, true
			}
		}
	}
	return "", false
}

func (s *Server) sameOrigin(r *http.Request) bool {
	// The panel sends this custom header on its own fetch calls. Browsers
	// cannot add custom headers cross-origin without a CORS preflight, which
	// this server never grants, so the marker is a reliable CSRF signal for
	// non-browser clients too (including Origin: null contexts).
	if r.Header.Get("X-Requested-With") == "router-matter" {
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // non-browser client (curl, scripts) without browser origin
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if proto := requestProto(r); proto != "" && u.Scheme != proto {
		return false
	}
	originHost, originPort := splitHostPortLoose(u.Host)
	requestHost, requestPort := splitHostPortLoose(r.Host)
	if !strings.EqualFold(originHost, requestHost) {
		return false
	}
	if originPort == "" {
		originPort = defaultPort(u.Scheme)
	}
	if requestPort == "" {
		return originPort == defaultPort(u.Scheme)
	}
	if originPort == defaultPort(u.Scheme) && requestPort == defaultPort(u.Scheme) {
		return true
	}
	return requestPort == originPort
}

func splitHostPortLoose(hostport string) (string, string) {
	u, err := url.Parse("http://" + hostport)
	if err != nil {
		return hostport, ""
	}
	return u.Hostname(), u.Port()
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// requestProto reports the scheme the browser used when it is known either
// from a direct TLS connection or from a reverse proxy header.
func requestProto(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	return forwardedProto(r)
}

func forwardedProto(r *http.Request) string {
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	return strings.ToLower(strings.TrimSpace(proto))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": message})
}

func readJSON(r *http.Request, out any) error {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

func (s *Server) startEventPumps() {
	if s.opts.Store != nil {
		changes, cancel := s.opts.Store.Subscribe(1024)
		go func() {
			defer cancel()
			for change := range changes {
				s.hub.Publish("state", change)
			}
		}()
	}
	if s.opts.Sink != nil {
		logs, cancel := s.opts.Sink.Subscribe()
		go func() {
			defer cancel()
			for entry := range logs {
				s.hub.Publish("log", entry)
			}
		}()
	}
	if s.opts.Actions != nil {
		audit, cancel := s.opts.Actions.SubscribeAudit()
		go func() {
			defer cancel()
			for entry := range audit {
				s.hub.Publish("audit", entry)
			}
		}()
	}
	if s.opts.Filters != nil {
		triggers, cancel := s.opts.Filters.Subscribe()
		go func() {
			defer cancel()
			for trigger := range triggers {
				s.mu.Lock()
				s.triggers = append([]filters.Trigger{trigger}, s.triggers...)
				if len(s.triggers) > 50 {
					s.triggers = s.triggers[:50]
				}
				s.mu.Unlock()
				s.hub.Publish("trigger", trigger)
			}
		}()
	}
	if s.opts.Matter != nil {
		go func() {
			ticker := time.NewTicker(5 * time.Second)
			defer ticker.Stop()
			last := ""
			for range ticker.C {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				s.opts.Matter.PollStatus(ctx)
				cancel()
				status := s.opts.Matter.Status()
				data, _ := json.Marshal(status)
				if string(data) != last {
					last = string(data)
					s.hub.Publish("matter", status)
				}
			}
		}()
	}
	if s.opts.Automation != nil {
		runs, cancel := s.opts.Automation.Subscribe()
		go func() {
			defer cancel()
			for run := range runs {
				s.hub.Publish("automation", run)
			}
		}()
	}
	if s.opts.Plugins != nil {
		invocations, cancel := s.opts.Plugins.Subscribe()
		go func() {
			defer cancel()
			for inv := range invocations {
				s.hub.Publish("plugin", inv)
			}
		}()
	}
}

// registerPlatformRoutes mounts the RBAC-protected platform API and the
// WebSocket endpoint. Read routes need viewer, state changes operator and
// credentials/backups/plugin administration admin.
func (s *Server) registerPlatformRoutes(mux *http.ServeMux) {
	viewer := func(pattern string, h func(http.ResponseWriter, *http.Request, platformActor)) {
		mux.HandleFunc(pattern, s.platform(roleViewer, h))
	}
	operator := func(pattern string, h func(http.ResponseWriter, *http.Request, platformActor)) {
		mux.HandleFunc(pattern, s.platform(roleOperator, h))
	}
	admin := func(pattern string, h func(http.ResponseWriter, *http.Request, platformActor)) {
		mux.HandleFunc(pattern, s.platform(roleAdmin, h))
	}

	// WebSocket event/command channel.
	viewer("GET /api/ws", s.handleWS)

	// Overview, audit journal, API keys.
	viewer("GET /api/platform/overview", s.handlePlatformOverview)
	viewer("GET /api/platform/security/events", s.handleSecurityEvents)
	admin("GET /api/platform/api-keys", s.handleListAPIKeys)
	admin("POST /api/platform/api-keys", s.handleCreateAPIKey)
	admin("DELETE /api/platform/api-keys/{id}", s.handleDeleteAPIKey)

	// HTTP Engine.
	viewer("GET /api/platform/http/stats", s.handleHTTPStats)
	viewer("GET /api/platform/http/jobs", s.handleHTTPJobs)
	viewer("GET /api/platform/http/jobs/{id}", s.handleHTTPJob)
	operator("POST /api/platform/http/request", s.handleHTTPRequest)
	operator("POST /api/platform/http/jobs", s.handleHTTPEnqueue)

	// Device Manager: devices, rooms, templates.
	viewer("GET /api/platform/devices", s.handlePlatformDevices)
	viewer("GET /api/platform/devices/{id}", s.handlePlatformDevice)
	operator("POST /api/platform/devices", s.handleCreateDevice)
	operator("PUT /api/platform/devices/{id}", s.handleUpdateDevice)
	operator("DELETE /api/platform/devices/{id}", s.handleDeleteDevice)
	operator("PATCH /api/platform/devices/{id}/meta", s.handleDeviceMeta)
	viewer("GET /api/platform/rooms", s.handleRooms)
	operator("POST /api/platform/rooms", s.handleCreateRoom)
	operator("PUT /api/platform/rooms/{id}", s.handleUpdateRoom)
	operator("DELETE /api/platform/rooms/{id}", s.handleDeleteRoom)
	viewer("GET /api/platform/templates", s.handleTemplates)
	operator("POST /api/platform/templates", s.handleCreateTemplate)
	operator("PUT /api/platform/templates/{id}", s.handleUpdateTemplate)
	operator("DELETE /api/platform/templates/{id}", s.handleDeleteTemplate)
	operator("POST /api/platform/templates/{id}/devices", s.handleCreateDeviceFromTemplate)

	// Sensor Engine.
	viewer("GET /api/platform/sensors", s.handleSensors)
	viewer("GET /api/platform/sensors/history", s.handleSensorHistory)
	operator("PATCH /api/platform/sensors/{device}/{sensor}", s.handlePatchSensor)

	// Relay Engine.
	viewer("GET /api/platform/relays", s.handleRelays)
	operator("POST /api/platform/relays/{device}/{control}/set", s.handleRelaySet)
	operator("POST /api/platform/relays/{device}/{control}/toggle", s.handleRelayToggle)
	viewer("GET /api/platform/relay-groups", s.handleRelayGroups)
	operator("POST /api/platform/relay-groups", s.handleCreateRelayGroup)
	operator("PUT /api/platform/relay-groups/{id}", s.handleUpdateRelayGroup)
	operator("DELETE /api/platform/relay-groups/{id}", s.handleDeleteRelayGroup)
	operator("POST /api/platform/relay-groups/{id}/switch", s.handleSwitchRelayGroup)

	// Automation Engine.
	viewer("GET /api/platform/automations", s.handleAutomations)
	viewer("GET /api/platform/automations/runs", s.handleAutomationRuns)
	operator("POST /api/platform/automations", s.handleCreateAutomation)
	operator("PUT /api/platform/automations/{id}", s.handleUpdateAutomation)
	operator("DELETE /api/platform/automations/{id}", s.handleDeleteAutomation)
	operator("POST /api/platform/automations/{id}/run", s.handleRunAutomation)

	// Network Manager.
	viewer("GET /api/platform/network/interfaces", s.handleNetworkInterfaces)
	viewer("GET /api/platform/network/routes", s.handleNetworkRoutes)
	viewer("GET /api/platform/network/neighbors", s.handleNetworkNeighbors)
	viewer("GET /api/platform/network/dns", s.handleNetworkDNS)
	viewer("GET /api/platform/network/ping", s.handleNetworkPing)

	// Diagnostics.
	viewer("GET /api/platform/diagnostics/health", s.handleDiagnosticsHealth)
	viewer("GET /api/platform/diagnostics/system", s.handleDiagnosticsSystem)
	viewer("GET /api/platform/diagnostics/logs", s.handleDiagnosticsLogs)
	viewer("GET /api/platform/diagnostics/report", s.handleDiagnosticsReport)
	operator("GET /api/platform/diagnostics/selftest", s.handleDiagnosticsSelfTest)

	// Backup Manager.
	viewer("GET /api/platform/backups", s.handleBackups)
	admin("PUT /api/platform/backups/settings", s.handleUpdateBackupSettings)
	admin("POST /api/platform/backups", s.handleCreateBackup)
	admin("POST /api/platform/backups/import", s.handleImportBackup)
	admin("GET /api/platform/backups/{name}/download", s.handleDownloadBackup)
	admin("POST /api/platform/backups/{name}/restore", s.handleRestoreBackup)
	admin("DELETE /api/platform/backups/{name}", s.handleDeleteBackup)

	// Plugin System.
	viewer("GET /api/platform/plugins", s.handlePlugins)
	admin("GET /api/platform/plugins/history", s.handlePluginHistory)
	admin("GET /api/platform/plugins/{id}", s.handlePlugin)
	admin("POST /api/platform/plugins", s.handleCreatePlugin)
	admin("PUT /api/platform/plugins/{id}", s.handleUpdatePlugin)
	admin("DELETE /api/platform/plugins/{id}", s.handleDeletePlugin)
	admin("POST /api/platform/plugins/{id}/invoke", s.handleInvokePlugin)

	// Matter Core / Bridge status and Matter Controller proxy.
	viewer("GET /api/platform/matter/status", s.handlePlatformMatter)
	viewer("GET /api/platform/matter/controller/nodes", s.handleControllerNodes)
	operator("POST /api/platform/matter/controller/discover", s.handleControllerDiscover)
	operator("POST /api/platform/matter/controller/commission", s.handleControllerCommission)
	operator("POST /api/platform/matter/controller/decommission", s.handleControllerDecommission)
}

func staticFS() fs.FS {
	sub, err := fs.Sub(publicFiles, "public")
	if err != nil {
		return publicFiles
	}
	return sub
}
