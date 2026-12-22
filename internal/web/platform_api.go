package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/httpengine"
	"router-matter/internal/platform"
)

var queueNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,31}$`)

// apiKeyView hides the stored hash from API responses.
func apiKeyView(key platform.APIKey) map[string]any {
	return map[string]any{
		"id":         key.ID,
		"name":       key.Name,
		"prefix":     key.Prefix,
		"role":       key.Role,
		"createdAt":  key.CreatedAt,
		"expiresAt":  key.ExpiresAt,
		"lastUsedAt": key.LastUsedAt,
		"revoked":    key.Revoked,
	}
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	keys := s.opts.Platform.Snapshot().APIKeys
	out := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		out = append(out, apiKeyView(key))
	}
	writeJSON(w, http.StatusOK, map[string]any{"apiKeys": out, "roles": []string{"viewer", "operator", "admin"}})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	var body struct {
		Name      string `json:"name"`
		Role      string `json:"role"`
		ExpiresAt int64  `json:"expiresAt"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	name := strings.TrimSpace(body.Name)
	if len(name) < 1 || len(name) > 64 {
		writeError(w, http.StatusBadRequest, "name must be 1..64 characters")
		return
	}
	role := strings.ToLower(strings.TrimSpace(body.Role))
	switch role {
	case string(roleViewer), string(roleOperator), string(roleAdmin):
	case "":
		role = string(roleViewer)
	default:
		writeError(w, http.StatusBadRequest, "role must be viewer, operator or admin")
		return
	}
	now := time.Now().UnixMilli()
	if body.ExpiresAt > 0 && body.ExpiresAt <= now {
		writeError(w, http.StatusBadRequest, "expiresAt must be in the future")
		return
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		writeError(w, http.StatusInternalServerError, "cannot generate key: "+err.Error())
		return
	}
	token := "rmk_" + base64.RawURLEncoding.EncodeToString(raw)
	idBytes := make([]byte, 6)
	_, _ = rand.Read(idBytes)
	key := platform.APIKey{
		ID:        "key_" + hex.EncodeToString(idBytes),
		Name:      name,
		Prefix:    token[:12],
		Hash:      platform.HashAPIKey(token),
		Role:      role,
		CreatedAt: now,
		ExpiresAt: body.ExpiresAt,
	}
	if err := s.opts.Platform.Update(func(d *platform.Data) error {
		d.APIKeys = append(d.APIKeys, key)
		return nil
	}); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordSecurity(r, "api_key_created", actor.Name, fmt.Sprintf("key %s role %s", key.ID, role), true)
	s.platformChanged("api-key", "created "+key.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "key": token, "apiKey": apiKeyView(key)})
}

func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	found := false
	for _, key := range s.opts.Platform.Snapshot().APIKeys {
		if key.ID == id {
			found = true
			break
		}
	}
	if !found {
		writeError(w, http.StatusNotFound, "unknown API key")
		return
	}
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.APIKeys {
			if d.APIKeys[i].ID == id {
				d.APIKeys[i].Revoked = true
				return nil
			}
		}
		return fmt.Errorf("unknown API key")
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordSecurity(r, "api_key_revoked", actor.Name, "key "+id, true)
	s.platformChanged("api-key", "revoked "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id, "revoked": true})
}

/* ------------------------------------------------------------ HTTP Engine */

func (s *Server) handleHTTPRequest(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.HTTP == nil {
		writeError(w, http.StatusServiceUnavailable, "HTTP engine is not available")
		return
	}
	var req httpengine.Request
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	res := s.opts.HTTP.Do(ctx, req)
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleHTTPStats(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.HTTP == nil {
		writeError(w, http.StatusServiceUnavailable, "HTTP engine is not available")
		return
	}
	writeJSON(w, http.StatusOK, s.opts.HTTP.Stats())
}

func (s *Server) handleHTTPJobs(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.HTTP == nil {
		writeError(w, http.StatusServiceUnavailable, "HTTP engine is not available")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":   s.opts.HTTP.Jobs(parseLimit(r.URL.Query().Get("limit"), 50, 200)),
		"queues": s.opts.HTTP.QueueStats(),
	})
}

func (s *Server) handleHTTPEnqueue(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.HTTP == nil {
		writeError(w, http.StatusServiceUnavailable, "HTTP engine is not available")
		return
	}
	var body struct {
		Queue   string             `json:"queue"`
		Workers int                `json:"workers"`
		Request httpengine.Request `json:"request"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	queue := strings.TrimSpace(body.Queue)
	if queue == "" {
		queue = "default"
	}
	if !queueNamePattern.MatchString(queue) {
		writeError(w, http.StatusBadRequest, "queue must match [A-Za-z0-9][A-Za-z0-9._-]{0,31}")
		return
	}
	if body.Workers > 0 {
		s.opts.HTTP.EnsureQueue(queue, body.Workers)
	}
	job, err := s.opts.HTTP.Enqueue(queue, body.Request)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleHTTPJob(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.HTTP == nil {
		writeError(w, http.StatusServiceUnavailable, "HTTP engine is not available")
		return
	}
	job, ok := s.opts.HTTP.Job(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown job")
		return
	}
	writeJSON(w, http.StatusOK, job)
}

/* --------------------------------------------------------- Device Manager */

func (s *Server) deviceView(d config.Device, meta platform.DeviceMeta, status any) map[string]any {
	return map[string]any{"device": d, "meta": meta, "status": status}
}

func (s *Server) handlePlatformDevices(w http.ResponseWriter, r *http.Request, _ platformActor) {
	cfg := s.cfg()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "configuration is not loaded")
		return
	}
	statuses := map[string]any{}
	if s.opts.Devices != nil {
		for id, st := range s.opts.Devices.Snapshot() {
			statuses[id] = st
		}
	}
	snap := s.platformSnapshot()
	out := make([]map[string]any, 0, len(cfg.Devices))
	for _, d := range cfg.Devices {
		out = append(out, s.deviceView(d, snap.DeviceMeta[d.ID], statuses[d.ID]))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices": out,
		"rooms":   snap.Rooms,
		"templates": append(
			[]platform.DeviceTemplate{}, platform.BuiltinTemplates()...),
		"userTemplates": snap.Templates,
	})
}

func (s *Server) handlePlatformDevice(w http.ResponseWriter, r *http.Request, _ platformActor) {
	cfg := s.cfg()
	id := r.PathValue("id")
	d := findDevice(cfg, id)
	if d == nil {
		writeError(w, http.StatusNotFound, "unknown device")
		return
	}
	snap := s.platformSnapshot()
	var status any
	if s.opts.Devices != nil {
		status = s.opts.Devices.Snapshot()[id]
	}
	writeJSON(w, http.StatusOK, s.deviceView(*d, snap.DeviceMeta[id], status))
}

func (s *Server) handleCreateDevice(w http.ResponseWriter, r *http.Request, actor platformActor) {
	var d config.Device
	if err := readJSON(r, &d); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if strings.TrimSpace(d.ID) == "" {
		d.ID = platform.NewID("dev")
	}
	if !platform.ValidID(d.ID) {
		writeError(w, http.StatusBadRequest, "id must match [a-zA-Z0-9._-]")
		return
	}
	next, err := s.cloneConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if findDevice(next, d.ID) != nil {
		writeError(w, http.StatusConflict, "device "+d.ID+" already exists")
		return
	}
	next.Devices = append(next.Devices, d)
	if !s.saveConfig(w, next) {
		return
	}
	s.recordSecurity(r, "device_created", actor.Name, d.ID, true)
	s.platformChanged("device", "created "+d.ID)
	created := findDevice(s.cfg(), d.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "device": created})
}

func (s *Server) handleUpdateDevice(w http.ResponseWriter, r *http.Request, actor platformActor) {
	id := r.PathValue("id")
	var d config.Device
	if err := readJSON(r, &d); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	if d.ID == "" {
		d.ID = id
	}
	if d.ID != id {
		writeError(w, http.StatusBadRequest, "device id cannot be changed")
		return
	}
	next, err := s.cloneConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	idx := -1
	for i := range next.Devices {
		if next.Devices[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeError(w, http.StatusNotFound, "unknown device")
		return
	}
	next.Devices[idx] = d
	if !s.saveConfig(w, next) {
		return
	}
	s.recordSecurity(r, "device_updated", actor.Name, id, true)
	s.platformChanged("device", "updated "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": findDevice(s.cfg(), id)})
}

func (s *Server) handleDeleteDevice(w http.ResponseWriter, r *http.Request, actor platformActor) {
	id := r.PathValue("id")
	next, err := s.cloneConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	idx := -1
	for i := range next.Devices {
		if next.Devices[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		writeError(w, http.StatusNotFound, "unknown device")
		return
	}
	referenced := []string{}
	for _, ep := range next.Endpoints {
		if ep.Write != nil && ep.Write.Device == id {
			referenced = append(referenced, ep.ID)
		}
	}
	if len(referenced) > 0 {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":     "device is used by Matter endpoints",
			"endpoints": referenced,
			"hint":      "remove or repoint these endpoints before deleting the device",
		})
		return
	}
	next.Devices = append(next.Devices[:idx], next.Devices[idx+1:]...)
	if !s.saveConfig(w, next) {
		return
	}
	if s.opts.Platform != nil {
		_ = s.opts.Platform.Update(func(d *platform.Data) error {
			delete(d.DeviceMeta, id)
			return nil
		})
	}
	s.recordSecurity(r, "device_deleted", actor.Name, id, true)
	s.platformChanged("device", "deleted "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleDeviceMeta(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	if findDevice(s.cfg(), id) == nil {
		writeError(w, http.StatusNotFound, "unknown device")
		return
	}
	var body struct {
		RoomID   *string   `json:"roomId"`
		Driver   *string   `json:"driver"`
		Template *string   `json:"template"`
		Notes    *string   `json:"notes"`
		Tags     *[]string `json:"tags"`
		Favorite *bool     `json:"favorite"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	snap := s.platformSnapshot()
	if body.RoomID != nil && *body.RoomID != "" {
		found := false
		for _, room := range snap.Rooms {
			if room.ID == *body.RoomID {
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusBadRequest, "unknown room")
			return
		}
	}
	now := time.Now().UnixMilli()
	var out platform.DeviceMeta
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		if d.DeviceMeta == nil {
			d.DeviceMeta = map[string]platform.DeviceMeta{}
		}
		meta := d.DeviceMeta[id]
		if body.RoomID != nil {
			meta.RoomID = *body.RoomID
		}
		if body.Driver != nil {
			meta.Driver = *body.Driver
		}
		if body.Template != nil {
			meta.Template = *body.Template
		}
		if body.Notes != nil {
			meta.Notes = *body.Notes
		}
		if body.Tags != nil {
			meta.Tags = *body.Tags
		}
		if body.Favorite != nil {
			meta.Favorite = *body.Favorite
		}
		meta.UpdatedAt = now
		d.DeviceMeta[id] = meta
		out = meta
		return nil
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.platformChanged("device-meta", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "meta": out})
}

/* ------------------------------------------------------------ Rooms */

func (s *Server) handleRooms(w http.ResponseWriter, r *http.Request, _ platformActor) {
	snap := s.platformSnapshot()
	counts := map[string]int{}
	for _, meta := range snap.DeviceMeta {
		if meta.RoomID != "" {
			counts[meta.RoomID]++
		}
	}
	out := make([]map[string]any, 0, len(snap.Rooms))
	for _, room := range snap.Rooms {
		out = append(out, map[string]any{"room": room, "devices": counts[room.ID]})
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": out})
}

func (s *Server) handleCreateRoom(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	var room platform.Room
	if err := readJSON(r, &room); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if room.ID == "" {
		room.ID = platform.NewID("room")
	}
	if !platform.ValidID(room.ID) {
		writeError(w, http.StatusBadRequest, "id must match [a-zA-Z0-9._-]")
		return
	}
	if strings.TrimSpace(room.Name) == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	now := time.Now().UnixMilli()
	room.CreatedAt = now
	room.UpdatedAt = now
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for _, existing := range d.Rooms {
			if existing.ID == room.ID {
				return fmt.Errorf("room %s already exists", room.ID)
			}
		}
		d.Rooms = append(d.Rooms, room)
		return nil
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.platformChanged("room", "created "+room.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "room": room})
}

func (s *Server) handleUpdateRoom(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	var body struct {
		Name  *string `json:"name"`
		Icon  *string `json:"icon"`
		Notes *string `json:"notes"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if body.Name != nil && strings.TrimSpace(*body.Name) == "" {
		writeError(w, http.StatusBadRequest, "name cannot be empty")
		return
	}
	var out platform.Room
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.Rooms {
			if d.Rooms[i].ID != id {
				continue
			}
			if body.Name != nil {
				d.Rooms[i].Name = *body.Name
			}
			if body.Icon != nil {
				d.Rooms[i].Icon = *body.Icon
			}
			if body.Notes != nil {
				d.Rooms[i].Notes = *body.Notes
			}
			d.Rooms[i].UpdatedAt = time.Now().UnixMilli()
			out = d.Rooms[i]
			return nil
		}
		return fmt.Errorf("unknown room")
	})
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.platformChanged("room", "updated "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "room": out})
}

func (s *Server) handleDeleteRoom(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	found := false
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.Rooms {
			if d.Rooms[i].ID != id {
				continue
			}
			found = true
			d.Rooms = append(d.Rooms[:i], d.Rooms[i+1:]...)
			for deviceID, meta := range d.DeviceMeta {
				if meta.RoomID == id {
					meta.RoomID = ""
					meta.UpdatedAt = time.Now().UnixMilli()
					d.DeviceMeta[deviceID] = meta
				}
			}
			return nil
		}
		return fmt.Errorf("unknown room")
	})
	if err != nil || !found {
		writeError(w, http.StatusNotFound, "unknown room")
		return
	}
	s.platformChanged("room", "deleted "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

/* --------------------------------------------------------- Templates */

func (s *Server) handleTemplates(w http.ResponseWriter, r *http.Request, _ platformActor) {
	snap := s.platformSnapshot()
	builtin := platform.BuiltinTemplates()
	builtinIDs := map[string]bool{}
	out := make([]map[string]any, 0, len(builtin)+len(snap.Templates))
	for _, tpl := range builtin {
		builtinIDs[tpl.ID] = true
		out = append(out, map[string]any{"template": tpl, "builtin": true})
	}
	for _, tpl := range snap.Templates {
		out = append(out, map[string]any{"template": tpl, "builtin": false})
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": out})
}

func (s *Server) validateTemplateDefinition(tpl *platform.DeviceTemplate) error {
	def := tpl.Definition
	if def.ID == "" {
		def.ID = "template_check"
	}
	if def.URL == "" {
		def.URL = "http://template.invalid/"
	}
	if errs, _ := config.Validate(&config.Config{
		Router:  config.RouterConfig{Platform: config.PlatformGeneric, PollIntervalSec: 60},
		Web:     config.WebConfig{Port: 8787, Auth: config.AuthConfig{Mode: "none"}},
		Devices: []config.Device{def},
		Actions: map[string]*config.Action{},
	}); len(errs) > 0 {
		relevant := make([]string, 0, len(errs))
		for _, msg := range errs {
			if strings.Contains(msg, "devices.") {
				relevant = append(relevant, msg)
			}
		}
		if len(relevant) > 0 {
			return fmt.Errorf("%s", strings.Join(relevant, "; "))
		}
	}
	return nil
}

func (s *Server) handleCreateTemplate(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	var tpl platform.DeviceTemplate
	if err := readJSON(r, &tpl); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if tpl.ID == "" {
		tpl.ID = platform.NewID("tpl")
	}
	if !platform.ValidID(tpl.ID) {
		writeError(w, http.StatusBadRequest, "id must match [a-zA-Z0-9._-]")
		return
	}
	if strings.TrimSpace(tpl.Name) == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := s.validateTemplateDefinition(&tpl); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UnixMilli()
	tpl.CreatedAt = now
	tpl.UpdatedAt = now
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for _, existing := range platform.BuiltinTemplates() {
			if existing.ID == tpl.ID {
				return fmt.Errorf("template id %s is reserved", tpl.ID)
			}
		}
		for _, existing := range d.Templates {
			if existing.ID == tpl.ID {
				return fmt.Errorf("template %s already exists", tpl.ID)
			}
		}
		d.Templates = append(d.Templates, tpl)
		return nil
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.platformChanged("template", "created "+tpl.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "template": tpl})
}

func (s *Server) handleUpdateTemplate(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	for _, builtin := range platform.BuiltinTemplates() {
		if builtin.ID == id {
			writeError(w, http.StatusConflict, "built-in templates are read-only; create a copy")
			return
		}
	}
	var tpl platform.DeviceTemplate
	if err := readJSON(r, &tpl); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	tpl.ID = id
	if strings.TrimSpace(tpl.Name) == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := s.validateTemplateDefinition(&tpl); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var out platform.DeviceTemplate
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.Templates {
			if d.Templates[i].ID != id {
				continue
			}
			tpl.CreatedAt = d.Templates[i].CreatedAt
			tpl.UpdatedAt = time.Now().UnixMilli()
			d.Templates[i] = tpl
			out = tpl
			return nil
		}
		return fmt.Errorf("unknown template")
	})
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.platformChanged("template", "updated "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "template": out})
}

func (s *Server) handleDeleteTemplate(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	for _, builtin := range platform.BuiltinTemplates() {
		if builtin.ID == id {
			writeError(w, http.StatusConflict, "built-in templates are read-only")
			return
		}
	}
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.Templates {
			if d.Templates[i].ID == id {
				d.Templates = append(d.Templates[:i], d.Templates[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("unknown template")
	})
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.platformChanged("template", "deleted "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleCreateDeviceFromTemplate(w http.ResponseWriter, r *http.Request, actor platformActor) {
	id := r.PathValue("id")
	var tpl *platform.DeviceTemplate
	for _, builtin := range platform.BuiltinTemplates() {
		if builtin.ID == id {
			copied := builtin
			tpl = &copied
			break
		}
	}
	if tpl == nil {
		for _, user := range s.platformSnapshot().Templates {
			if user.ID == id {
				copied := user
				tpl = &copied
				break
			}
		}
	}
	if tpl == nil {
		writeError(w, http.StatusNotFound, "unknown template")
		return
	}
	var body struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		URL         string `json:"url"`
		Method      string `json:"method"`
		IntervalSec int    `json:"intervalSec"`
		TimeoutSec  int    `json:"timeoutSec"`
		Enabled     *bool  `json:"enabled"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	d := tpl.Definition
	if body.ID != "" {
		d.ID = body.ID
	}
	if d.ID == "" {
		d.ID = platform.NewID("dev")
	}
	if body.Name != "" {
		d.Name = body.Name
	}
	if body.URL != "" {
		d.URL = body.URL
	}
	if body.Method != "" {
		d.Method = body.Method
	}
	if body.IntervalSec > 0 {
		d.IntervalSec = body.IntervalSec
	}
	if body.TimeoutSec > 0 {
		d.TimeoutSec = body.TimeoutSec
	}
	if body.Enabled != nil {
		d.Enabled = body.Enabled
	}
	if strings.TrimSpace(d.URL) == "" {
		writeError(w, http.StatusBadRequest, "url is required (the template has no default URL)")
		return
	}
	if !platform.ValidID(d.ID) {
		writeError(w, http.StatusBadRequest, "id must match [a-zA-Z0-9._-]")
		return
	}
	next, err := s.cloneConfig()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if findDevice(next, d.ID) != nil {
		writeError(w, http.StatusConflict, "device "+d.ID+" already exists")
		return
	}
	next.Devices = append(next.Devices, d)
	if !s.saveConfig(w, next) {
		return
	}
	if s.opts.Platform != nil {
		_ = s.opts.Platform.Update(func(data *platform.Data) error {
			if data.DeviceMeta == nil {
				data.DeviceMeta = map[string]platform.DeviceMeta{}
			}
			data.DeviceMeta[d.ID] = platform.DeviceMeta{
				Template:  tpl.ID,
				UpdatedAt: time.Now().UnixMilli(),
			}
			return nil
		})
	}
	s.recordSecurity(r, "device_created", actor.Name, d.ID+" from template "+tpl.ID, true)
	s.platformChanged("device", "created "+d.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "device": findDevice(s.cfg(), d.ID), "template": tpl.ID})
}
