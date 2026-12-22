package web

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/template"
)

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy",
		"default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
	http.ServeFileFS(w, r, staticFS(), "index.html")
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"version":   s.opts.Version,
		"uptimeSec": int(time.Since(s.started).Seconds()),
		"time":      time.Now().UnixMilli(),
		"mode":      cfg.Web.Auth.Mode,
		"platform":  s.opts.Collector.Status()["platform"],
	})
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	user, authenticated := s.authenticate(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": authenticated,
		"user":          user,
		"mode":          cfg.Web.Auth.Mode,
		"username":      cfg.Web.Auth.Username,
		"passwordSet":   cfg.Web.Auth.PasswordHash != "",
		"setupRequired": cfg.Web.Auth.Mode == "password" && cfg.Web.Auth.PasswordHash == "",
		"deviceName":    cfg.Matter.DeviceName,
		"routerName":    cfg.Router.Name,
		"version":       s.opts.Version,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if !s.limiter.Allowed(ip) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	cfg := s.cfg()
	if cfg.Web.Auth.Mode == "none" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": "none"})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Token    string `json:"token"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Token != "" && cfg.Web.Auth.Token != "" && body.Token == cfg.Web.Auth.Token {
		s.limiter.Reset(ip)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": cfg.Web.Auth.Token})
		return
	}
	if cfg.Web.Auth.Mode == "token" {
		s.limiter.Fail(ip)
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	username := body.Username
	if username == "" {
		username = cfg.Web.Auth.Username
	}
	if username != cfg.Web.Auth.Username || !VerifyPassword(body.Password, cfg.Web.Auth.PasswordHash) {
		s.limiter.Fail(ip)
		writeError(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	s.limiter.Reset(ip)
	s.startSession(w, username)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": username})
}

// startSession creates an admin session and stores it in an HttpOnly cookie.
func (s *Server) startSession(w http.ResponseWriter, user string) {
	token := s.auth.Create(user)
	http.SetCookie(w, &http.Cookie{
		Name:     "rm_session",
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(sessionTTL.Seconds()),
	})
}

// handleSetup lets the first visitor choose the admin password. It stays
// available only while password auth is enabled and no password hash exists.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		writeError(w, http.StatusForbidden, "cross-origin request rejected")
		return
	}
	ip := clientIP(r)
	if !s.limiter.Allowed(ip) {
		writeError(w, http.StatusTooManyRequests, "too many attempts, try again later")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if len(body.Password) < 8 {
		s.limiter.Fail(ip)
		writeError(w, http.StatusBadRequest, "password must be at least 8 characters")
		return
	}
	if len(body.Password) > 256 {
		s.limiter.Fail(ip)
		writeError(w, http.StatusBadRequest, "password is too long")
		return
	}

	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	cfg := s.cfg()
	if cfg.Web.Auth.Mode != "password" {
		writeError(w, http.StatusForbidden, "password login is disabled")
		return
	}
	if cfg.Web.Auth.PasswordHash != "" {
		writeError(w, http.StatusForbidden, "password is already set")
		return
	}
	username := strings.TrimSpace(body.Username)
	if username == "" {
		username = cfg.Web.Auth.Username
	}
	if username == "" {
		username = "admin"
	}
	if !validUsername(username) {
		s.limiter.Fail(ip)
		writeError(w, http.StatusBadRequest, "username may contain letters, digits, dot, dash and underscore (1-32 characters)")
		return
	}
	incoming := *cfg
	incoming.Web.Auth.Username = username
	incoming.Web.Auth.PasswordHash = HashPassword(body.Password)
	if err := config.Save(&incoming, cfg.Path); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.limiter.Reset(ip)
	if s.opts.Reload != nil {
		_ = s.opts.Reload(&incoming)
	} else {
		s.setConfig(&incoming)
	}
	s.startSession(w, username)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "user": username})
}

func validUsername(name string) bool {
	if len(name) < 1 || len(name) > 32 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("rm_session"); err == nil {
		s.auth.Delete(cookie.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: "rm_session", Value: "", Path: "/", MaxAge: -1})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"updatedAt": s.opts.Store.UpdatedAt(),
		"topics":    s.opts.Store.Snapshot(),
		"collector": s.opts.Collector.Status(),
	})
}

func (s *Server) handleSeries(w http.ResponseWriter, r *http.Request) {
	topic := r.URL.Query().Get("topic")
	if topic == "" {
		writeError(w, http.StatusBadRequest, "topic is required")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"topic": topic, "samples": s.opts.Store.Series(topic)})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	writeJSON(w, http.StatusOK, map[string]any{
		"config":     config.Public(cfg),
		"configPath": cfg.Path,
		"warnings":   validationWarnings(cfg),
	})
}

func validationWarnings(cfg *config.Config) []string {
	_, warnings := config.Validate(cfg)
	return warnings
}

func (s *Server) handlePutConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	if !cfg.Web.AllowRemoteConfig && !isLoopback(r) {
		writeError(w, http.StatusForbidden, "remote configuration is disabled")
		return
	}
	var incoming config.Config
	if err := readJSON(r, &incoming); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	s.mergeSecrets(&incoming)

	errs, warnings := config.Validate(&incoming)
	if len(errs) > 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "validation failed", "details": errs, "warnings": warnings})
		return
	}
	if err := config.Save(&incoming, cfg.Path); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.opts.Reload != nil {
		if err := s.opts.Reload(&incoming); err != nil {
			writeError(w, http.StatusInternalServerError, "saved, but reload failed: "+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warnings": warnings})
}

func (s *Server) mergeSecrets(incoming *config.Config) {
	cur := s.cfg()
	if incoming.Web.Auth.PasswordHash == "" || incoming.Web.Auth.PasswordHash == "***" {
		incoming.Web.Auth.PasswordHash = cur.Web.Auth.PasswordHash
	}
	if incoming.Web.Auth.Token == "" || incoming.Web.Auth.Token == "***" {
		incoming.Web.Auth.Token = cur.Web.Auth.Token
	}
	if incoming.Router.Keenetic.Password == "" || incoming.Router.Keenetic.Password == "***" {
		incoming.Router.Keenetic.Password = cur.Router.Keenetic.Password
	}
	if incoming.Matter.Passcode == 0 {
		incoming.Matter.Passcode = cur.Matter.Passcode
	}
	if incoming.Matter.Discriminator == 0 && cur.Matter.Discriminator != 0 {
		incoming.Matter.Discriminator = cur.Matter.Discriminator
	}
	incoming.Path = cur.Path
	if incoming.LogLevel == "" {
		incoming.LogLevel = cur.LogLevel
	}
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	limit := 200
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 && v <= 1000 {
		limit = v
	}
	writeJSON(w, http.StatusOK, map[string]any{"logs": s.opts.Sink.Recent(limit)})
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"audit": s.opts.Actions.Audit()})
}

func (s *Server) handleTriggers(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]any, 0, len(s.triggers))
	for _, t := range s.triggers {
		out = append(out, map[string]any{
			"ts": t.TS, "id": t.ID, "name": t.Name, "topic": t.Topic,
			"value": t.Value, "steps": t.Steps,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"triggers": out})
}

func (s *Server) handleRunAction(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	if !cfg.Web.ActionsEnabled {
		writeError(w, http.StatusForbidden, "actions are disabled in settings")
		return
	}
	id := r.PathValue("id")
	var body struct {
		Value  any            `json:"value"`
		Params map[string]any `json:"params"`
	}
	_ = readJSON(r, &body)

	action := cfg.Actions[id]
	if action == nil {
		writeError(w, http.StatusNotFound, "unknown action")
		return
	}
	if action.CLIOnly {
		writeError(w, http.StatusForbidden, "action is CLI-only")
		return
	}

	ctx := template.Context{
		Value:   body.Value,
		Params:  body.Params,
		Trigger: "web",
		Store:   s.opts.Store,
	}
	if ctx.Params == nil {
		ctx.Params = map[string]any{}
	}
	res := s.opts.Actions.Run(id, ctx)
	status := http.StatusOK
	if !res.OK && !res.Skipped {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, res)
}

func (s *Server) handleCollect(w http.ResponseWriter, r *http.Request) {
	s.opts.Collector.Trigger()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Current string `json:"currentPassword"`
		New     string `json:"newPassword"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if len(body.New) < 8 {
		writeError(w, http.StatusBadRequest, "new password must be at least 8 characters")
		return
	}
	cfg := s.cfg()
	if _, ok := s.authenticate(r); !ok {
		writeError(w, http.StatusUnauthorized, "authentication required")
		return
	}
	if !verifyAdminToken(r, cfg) && !VerifyPassword(body.Current, cfg.Web.Auth.PasswordHash) {
		writeError(w, http.StatusForbidden, "current password is incorrect")
		return
	}
	incoming := *cfg
	incoming.Web.Auth.PasswordHash = HashPassword(body.New)
	if err := config.Save(&incoming, cfg.Path); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if s.opts.Reload != nil {
		_ = s.opts.Reload(&incoming)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func verifyAdminToken(r *http.Request, cfg *config.Config) bool {
	token := extractToken(r)
	return token != "" && cfg.Web.Auth.Token != "" && token == cfg.Web.Auth.Token
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	s.hub.ServeHTTP(w, r)
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func isLoopback(r *http.Request) bool {
	ip := net.ParseIP(clientIP(r))
	return ip != nil && ip.IsLoopback()
}
