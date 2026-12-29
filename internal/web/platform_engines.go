package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"router-matter/internal/automation"
	"router-matter/internal/backup"
	"router-matter/internal/matter"
	"router-matter/internal/platform"
	"router-matter/internal/plugins"
	"router-matter/internal/relays"
	"router-matter/internal/sensors"
)

/* ------------------------------------------------------------ Sensors */

func (s *Server) handleSensors(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Sensors == nil {
		writeError(w, http.StatusServiceUnavailable, "sensor engine is not available")
		return
	}
	snap := s.platformSnapshot()
	rooms := map[string]platform.Room{}
	for _, room := range snap.Rooms {
		rooms[room.ID] = room
	}
	out := make([]map[string]any, 0)
	for _, info := range s.opts.Sensors.List() {
		item := map[string]any{"sensor": info}
		if meta, ok := snap.DeviceMeta[info.Device]; ok {
			item["meta"] = meta
			if room, ok := rooms[meta.RoomID]; ok {
				item["room"] = room.Name
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"sensors": out, "rooms": snap.Rooms})
}

func (s *Server) handlePatchSensor(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Sensors == nil {
		writeError(w, http.StatusServiceUnavailable, "sensor engine is not available")
		return
	}
	device := r.PathValue("device")
	sensor := r.PathValue("sensor")
	var patch sensors.Patch
	if err := readJSON(r, &patch); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	cur := s.cfg()
	if cur == nil {
		writeError(w, http.StatusServiceUnavailable, "configuration is not loaded")
		return
	}
	next, err := s.opts.Sensors.ApplyPatch(cur, device, sensor, patch)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !s.saveConfig(w, next) {
		return
	}
	info, _ := s.opts.Sensors.Find(device, sensor)
	s.recordSecurity(r, "sensor_updated", actor.Name, device+"."+sensor, true)
	s.platformChanged("sensor", device+"."+sensor)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sensor": info})
}

func (s *Server) handleSensorHistory(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Store == nil {
		writeError(w, http.StatusServiceUnavailable, "state store is not available")
		return
	}
	query := r.URL.Query()
	topic := strings.TrimSpace(query.Get("topic"))
	if topic == "" {
		device := query.Get("device")
		sensor := query.Get("sensor")
		if device == "" || sensor == "" || s.opts.Sensors == nil {
			writeError(w, http.StatusBadRequest, "topic or device+sensor is required")
			return
		}
		info, ok := s.opts.Sensors.Find(device, sensor)
		if !ok {
			writeError(w, http.StatusNotFound, "unknown sensor")
			return
		}
		topic = info.Topic
	}
	maxPoints := 500
	if raw := query.Get("maxPoints"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 5000 {
			writeError(w, http.StatusBadRequest, "maxPoints must be 1..5000")
			return
		}
		maxPoints = value
	}
	result := s.opts.Store.SeriesQuery(topic, parseInt64(query.Get("since")), parseInt64(query.Get("until")), maxPoints)
	writeJSON(w, http.StatusOK, result)
}

/* ------------------------------------------------------------- Relays */

func (s *Server) handleRelays(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"relays": s.opts.Relays.List(),
		"groups": s.opts.Relays.Groups(),
	})
}

func relayStatusFor(err error) int {
	switch {
	case errors.Is(err, relays.ErrUnknownRelay), errors.Is(err, relays.ErrUnknownGroup):
		return http.StatusNotFound
	case errors.Is(err, relays.ErrInvalidGroup):
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

func (s *Server) handleRelaySet(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	var body struct {
		Value any   `json:"value"`
		On    *bool `json:"on"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	var on bool
	var ok bool
	if body.On != nil {
		on, ok = *body.On, true
	} else {
		on, ok = parseOnOff(body.Value)
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "value must be on/off/true/false")
		return
	}
	device, control := r.PathValue("device"), r.PathValue("control")
	if err := s.opts.Relays.Set(device, control, on); err != nil {
		writeJSON(w, relayStatusFor(err), map[string]any{"ok": false, "error": err.Error(), "value": on})
		return
	}
	s.recordSecurity(r, "relay_switched", actor.Name, fmt.Sprintf("%s.%s=%v", device, control, on), true)
	s.platformChanged("relay", device+"."+control)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": device, "control": control, "value": on})
}

func (s *Server) handleRelayToggle(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	device, control := r.PathValue("device"), r.PathValue("control")
	on, err := s.opts.Relays.Toggle(device, control)
	if err != nil {
		writeJSON(w, relayStatusFor(err), map[string]any{"ok": false, "error": err.Error(), "value": on})
		return
	}
	s.recordSecurity(r, "relay_switched", actor.Name, fmt.Sprintf("%s.%s=%v", device, control, on), true)
	s.platformChanged("relay", device+"."+control)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "device": device, "control": control, "value": on})
}

func (s *Server) handleRelayGroups(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"groups": s.opts.Relays.Groups()})
}

func (s *Server) handleCreateRelayGroup(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	var group platform.RelayGroup
	if err := readJSON(r, &group); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if group.ID == "" {
		group.ID = platform.NewID("rgrp")
	}
	created, err := s.opts.Relays.CreateGroup(group)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "already exists") {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	s.platformChanged("relay-group", "created "+created.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "group": created})
}

func (s *Server) handleUpdateRelayGroup(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	id := r.PathValue("id")
	var group platform.RelayGroup
	if err := readJSON(r, &group); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	group.ID = id
	updated, err := s.opts.Relays.UpdateGroup(id, group)
	if err != nil {
		writeError(w, relayStatusFor(err), err.Error())
		return
	}
	s.platformChanged("relay-group", "updated "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "group": updated})
}

func (s *Server) handleDeleteRelayGroup(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	id := r.PathValue("id")
	if err := s.opts.Relays.DeleteGroup(id); err != nil {
		writeError(w, relayStatusFor(err), err.Error())
		return
	}
	s.platformChanged("relay-group", "deleted "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleSwitchRelayGroup(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Relays == nil {
		writeError(w, http.StatusServiceUnavailable, "relay engine is not available")
		return
	}
	var body struct {
		Value any   `json:"value"`
		On    *bool `json:"on"`
	}
	_ = readJSON(r, &body)
	var target *bool
	if body.On != nil {
		target = body.On
	} else if body.Value != nil {
		if on, ok := parseOnOff(body.Value); ok {
			target = &on
		} else {
			writeError(w, http.StatusBadRequest, "value must be on/off/true/false")
			return
		}
	}
	result, err := s.opts.Relays.SwitchGroup(r.PathValue("id"), target)
	if err != nil {
		writeError(w, relayStatusFor(err), err.Error())
		return
	}
	s.platformChanged("relay-group", "switched "+result.GroupID)
	writeJSON(w, result.StatusCode(), result)
}

/* ---------------------------------------------------------- Automations */

func (s *Server) handleAutomations(w http.ResponseWriter, r *http.Request, _ platformActor) {
	writeJSON(w, http.StatusOK, map[string]any{
		"automations": s.platformSnapshot().Automations,
	})
}

func (s *Server) handleCreateAutomation(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	var a platform.Automation
	if err := readJSON(r, &a); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	if a.ID == "" {
		a.ID = platform.NewID("auto")
	}
	if err := automation.Validate(&a, s.cfg()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	now := time.Now().UnixMilli()
	a.CreatedAt = now
	a.UpdatedAt = now
	a.LastRun = 0
	a.LastOK = false
	a.LastError = ""
	a.RunCount = 0
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for _, existing := range d.Automations {
			if existing.ID == a.ID {
				return fmt.Errorf("automation %s already exists", a.ID)
			}
		}
		d.Automations = append(d.Automations, a)
		return nil
	})
	if err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.platformChanged("automation", "created "+a.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "automation": a})
}

func (s *Server) handleUpdateAutomation(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	var a platform.Automation
	if err := readJSON(r, &a); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	a.ID = id
	if err := automation.Validate(&a, s.cfg()); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var out platform.Automation
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.Automations {
			if d.Automations[i].ID != id {
				continue
			}
			a.CreatedAt = d.Automations[i].CreatedAt
			a.LastRun = d.Automations[i].LastRun
			a.LastOK = d.Automations[i].LastOK
			a.LastError = d.Automations[i].LastError
			a.RunCount = d.Automations[i].RunCount
			a.UpdatedAt = time.Now().UnixMilli()
			d.Automations[i] = a
			out = a
			return nil
		}
		return fmt.Errorf("unknown automation")
	})
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.platformChanged("automation", "updated "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "automation": out})
}

func (s *Server) handleDeleteAutomation(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Platform == nil {
		writeError(w, http.StatusServiceUnavailable, "platform store is not available")
		return
	}
	id := r.PathValue("id")
	err := s.opts.Platform.Update(func(d *platform.Data) error {
		for i := range d.Automations {
			if d.Automations[i].ID == id {
				d.Automations = append(d.Automations[:i], d.Automations[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("unknown automation")
	})
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	s.platformChanged("automation", "deleted "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleRunAutomation(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Automation == nil {
		writeError(w, http.StatusServiceUnavailable, "automation engine is not available")
		return
	}
	record, err := s.opts.Automation.RunNow(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	status := http.StatusOK
	if !record.OK {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, record)
}

func (s *Server) handleAutomationRuns(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Automation == nil {
		writeJSON(w, http.StatusOK, map[string]any{"runs": []automation.RunRecord{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"runs": s.opts.Automation.Runs(parseLimit(r.URL.Query().Get("limit"), 50, 200)),
	})
}

/* ------------------------------------------------------------- Network */

func (s *Server) handleNetworkInterfaces(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Network == nil {
		writeError(w, http.StatusServiceUnavailable, "network manager is not available")
		return
	}
	interfaces, err := s.opts.Network.Interfaces()
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "interfaces": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"interfaces": interfaces})
}

func (s *Server) handleNetworkRoutes(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Network == nil {
		writeError(w, http.StatusServiceUnavailable, "network manager is not available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.opts.Network.Routes(ctx))
}

func (s *Server) handleNetworkNeighbors(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Network == nil {
		writeError(w, http.StatusServiceUnavailable, "network manager is not available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.opts.Network.Neighbors(ctx))
}

func (s *Server) handleNetworkDNS(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Network == nil {
		writeError(w, http.StatusServiceUnavailable, "network manager is not available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.opts.Network.DNS(ctx))
}

func (s *Server) handleNetworkPing(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Network == nil {
		writeError(w, http.StatusServiceUnavailable, "network manager is not available")
		return
	}
	query := r.URL.Query()
	host := strings.TrimSpace(query.Get("host"))
	if host == "" {
		writeError(w, http.StatusBadRequest, "host is required")
		return
	}
	count := 4
	if raw := query.Get("count"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 10 {
			writeError(w, http.StatusBadRequest, "count must be 1..10")
			return
		}
		count = value
	}
	timeoutSec := 2
	if raw := query.Get("timeoutSec"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 30 {
			writeError(w, http.StatusBadRequest, "timeoutSec must be 1..30")
			return
		}
		timeoutSec = value
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(count*timeoutSec+5)*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.opts.Network.Ping(ctx, host, count, timeoutSec))
}

/* --------------------------------------------------------- Diagnostics */

func (s *Server) handleDiagnosticsHealth(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Diagnostics == nil {
		writeError(w, http.StatusServiceUnavailable, "diagnostics engine is not available")
		return
	}
	writeJSON(w, http.StatusOK, s.opts.Diagnostics.Health())
}

func (s *Server) handleDiagnosticsSystem(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Diagnostics == nil {
		writeError(w, http.StatusServiceUnavailable, "diagnostics engine is not available")
		return
	}
	writeJSON(w, http.StatusOK, s.opts.Diagnostics.System())
}

func (s *Server) handleDiagnosticsSelfTest(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Diagnostics == nil {
		writeError(w, http.StatusServiceUnavailable, "diagnostics engine is not available")
		return
	}
	report := s.opts.Diagnostics.SelfTest()
	status := http.StatusOK
	if !report.OK {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, report)
}

func (s *Server) handleDiagnosticsLogs(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Diagnostics == nil {
		writeError(w, http.StatusServiceUnavailable, "diagnostics engine is not available")
		return
	}
	limit := parseLimit(r.URL.Query().Get("limit"), 200, 1000)
	source := r.URL.Query().Get("source")
	switch source {
	case "matter":
		writeJSON(w, http.StatusOK, map[string]any{"matter": s.opts.Diagnostics.MatterLogs()})
	case "all":
		writeJSON(w, http.StatusOK, map[string]any{
			"logs":   s.opts.Diagnostics.Logs(limit),
			"matter": s.opts.Diagnostics.MatterLogs(),
		})
	default:
		writeJSON(w, http.StatusOK, map[string]any{"logs": s.opts.Diagnostics.Logs(limit)})
	}
}

func (s *Server) handleDiagnosticsReport(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Diagnostics == nil {
		writeError(w, http.StatusServiceUnavailable, "diagnostics engine is not available")
		return
	}
	report := map[string]any{
		"generatedAt": time.Now().UnixMilli(),
		"version":     s.opts.Version,
		"health":      s.opts.Diagnostics.Health(),
		"system":      s.opts.Diagnostics.System(),
		"logs":        s.opts.Diagnostics.Logs(200),
		"matterLogs":  s.opts.Diagnostics.MatterLogs(),
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	name := "router-matter-diagnostics-" + time.Now().UTC().Format("20060102-150405") + ".json"
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

/* ------------------------------------------------------------- Backups */

func (s *Server) handleBackups(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Backup == nil {
		writeError(w, http.StatusServiceUnavailable, "backup manager is not available")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backups":  s.opts.Backup.List(),
		"dir":      s.opts.Backup.Dir(),
		"settings": s.opts.Backup.SettingsView(),
	})
}

func (s *Server) handleUpdateBackupSettings(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Backup == nil {
		writeError(w, http.StatusServiceUnavailable, "backup manager is not available")
		return
	}
	var req struct {
		Auto          *bool `json:"auto"`
		IntervalHours *int  `json:"intervalHours"`
		Keep          *int  `json:"keep"`
	}
	if err := readJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	cur := s.opts.Backup.Settings()
	auto := cur.Auto
	interval := cur.IntervalHours
	keep := cur.Keep
	if req.Auto != nil {
		auto = *req.Auto
	}
	if req.IntervalHours != nil {
		interval = *req.IntervalHours
	}
	if req.Keep != nil {
		keep = *req.Keep
	}
	view, err := s.opts.Backup.UpdateSettings(auto, interval, keep)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	detail := fmt.Sprintf("auto=%t intervalHours=%d keep=%d", view.Auto, view.IntervalHours, view.Keep)
	s.recordSecurity(r, "backup_settings_updated", actor.Name, detail, true)
	s.platformChanged("backup", "settings updated")
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "settings": view})
}

func (s *Server) handleCreateBackup(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Backup == nil {
		writeError(w, http.StatusServiceUnavailable, "backup manager is not available")
		return
	}
	meta, err := s.opts.Backup.Create()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordSecurity(r, "backup_created", actor.Name, meta.Name, true)
	s.platformChanged("backup", "created "+meta.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "backup": meta})
}

func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Backup == nil {
		writeError(w, http.StatusServiceUnavailable, "backup manager is not available")
		return
	}
	name := r.PathValue("name")
	path, err := s.opts.Backup.Path(name)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, backup.ErrInvalidName) || os.IsNotExist(err) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	file, err := os.Open(path)
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

func (s *Server) handleImportBackup(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Backup == nil {
		writeError(w, http.StatusServiceUnavailable, "backup manager is not available")
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = strings.TrimSpace(r.Header.Get("X-Backup-Name"))
	}
	if name == "" {
		name = "imported-" + time.Now().UTC().Format("20060102-150405") + ".tar.gz"
	}
	const maxArchive = 16 << 20
	data, err := io.ReadAll(io.LimitReader(r.Body, maxArchive+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot read upload: "+err.Error())
		return
	}
	if len(data) > maxArchive {
		writeError(w, http.StatusRequestEntityTooLarge, "archive is larger than 16 MiB")
		return
	}
	meta, err := s.opts.Backup.Import(bytes.NewReader(data), name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.recordSecurity(r, "backup_imported", actor.Name, meta.Name, true)
	s.platformChanged("backup", "imported "+meta.Name)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "backup": meta})
}

func (s *Server) handleRestoreBackup(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.RestoreBackup == nil {
		writeError(w, http.StatusNotImplemented, "backup restore is not wired")
		return
	}
	name := r.PathValue("name")
	result, err := s.opts.RestoreBackup(name)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, backup.ErrInvalidName) {
			status = http.StatusBadRequest
		} else if os.IsNotExist(err) {
			status = http.StatusNotFound
		} else if strings.Contains(err.Error(), "cannot write") || strings.Contains(err.Error(), "reload") {
			status = http.StatusInternalServerError
		}
		s.recordSecurity(r, "backup_restore_failed", actor.Name, name+": "+err.Error(), false)
		writeJSON(w, status, map[string]any{"error": err.Error(), "result": result})
		return
	}
	s.recordSecurity(r, "backup_restored", actor.Name, name, true)
	s.platformChanged("backup", "restored "+name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": result})
}

func (s *Server) handleDeleteBackup(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Backup == nil {
		writeError(w, http.StatusServiceUnavailable, "backup manager is not available")
		return
	}
	name := r.PathValue("name")
	if err := s.opts.Backup.Delete(name); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, backup.ErrInvalidName) || os.IsNotExist(err) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	s.recordSecurity(r, "backup_deleted", actor.Name, name, true)
	s.platformChanged("backup", "deleted "+name)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}

/* ------------------------------------------------------------- Plugins */

func pluginView(p platform.Plugin, stats map[string]plugins.PluginStats, redact bool) map[string]any {
	view := p
	if redact {
		if len(view.Env) > 0 {
			env := make(map[string]string, len(view.Env))
			for key := range view.Env {
				env[key] = "***"
			}
			view.Env = env
		}
	}
	return map[string]any{"plugin": view, "stats": stats[p.ID]}
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request, actor platformActor) {
	if s.opts.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugin engine is not available")
		return
	}
	stats := s.opts.Plugins.Stats()
	redact := actor.Role != roleAdmin
	out := make([]map[string]any, 0)
	for _, p := range s.opts.Plugins.List() {
		out = append(out, pluginView(p, stats, redact))
	}
	writeJSON(w, http.StatusOK, map[string]any{"plugins": out})
}

func (s *Server) handlePlugin(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugin engine is not available")
		return
	}
	p, ok := s.opts.Plugins.Get(r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown plugin")
		return
	}
	writeJSON(w, http.StatusOK, pluginView(p, s.opts.Plugins.Stats(), false))
}

func (s *Server) handleCreatePlugin(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugin engine is not available")
		return
	}
	var p platform.Plugin
	if err := readJSON(r, &p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	created, err := s.opts.Plugins.Create(p)
	if err != nil {
		status := http.StatusBadRequest
		if strings.Contains(err.Error(), "already exists") {
			status = http.StatusConflict
		}
		writeError(w, status, err.Error())
		return
	}
	s.platformChanged("plugin", "created "+created.ID)
	writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "plugin": created})
}

func (s *Server) handleUpdatePlugin(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugin engine is not available")
		return
	}
	id := r.PathValue("id")
	var p platform.Plugin
	if err := readJSON(r, &p); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	updated, err := s.opts.Plugins.Update(id, p)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, plugins.ErrUnknownPlugin) {
			status = http.StatusNotFound
		}
		writeError(w, status, err.Error())
		return
	}
	s.platformChanged("plugin", "updated "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "plugin": updated})
}

func (s *Server) handleDeletePlugin(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugin engine is not available")
		return
	}
	id := r.PathValue("id")
	if err := s.opts.Plugins.Delete(id); err != nil {
		status := http.StatusNotFound
		if !errors.Is(err, plugins.ErrUnknownPlugin) {
			status = http.StatusInternalServerError
		}
		writeError(w, status, err.Error())
		return
	}
	s.platformChanged("plugin", "deleted "+id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleInvokePlugin(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Plugins == nil {
		writeError(w, http.StatusServiceUnavailable, "plugin engine is not available")
		return
	}
	var body struct {
		Payload   any `json:"payload"`
		TimeoutMs int `json:"timeoutMs"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	timeout := 30 * time.Second
	if body.TimeoutMs > 0 {
		if body.TimeoutMs < 100 || body.TimeoutMs > 120000 {
			writeError(w, http.StatusBadRequest, "timeoutMs must be 100..120000")
			return
		}
		timeout = time.Duration(body.TimeoutMs) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout+5*time.Second)
	defer cancel()
	invocation, err := s.opts.Plugins.Invoke(ctx, r.PathValue("id"), body.Payload, body.TimeoutMs)
	if err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, plugins.ErrUnknownPlugin):
			status = http.StatusNotFound
		case errors.Is(err, plugins.ErrDisabled):
			status = http.StatusConflict
		case strings.Contains(err.Error(), "timeoutMs"):
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	status := http.StatusOK
	if !invocation.OK {
		status = http.StatusBadGateway
	}
	writeJSON(w, status, invocation)
}

func (s *Server) handlePluginHistory(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Plugins == nil {
		writeJSON(w, http.StatusOK, map[string]any{"history": []plugins.Invocation{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"history": s.opts.Plugins.History(parseLimit(r.URL.Query().Get("limit"), 50, 100)),
		"stats":   s.opts.Plugins.Stats(),
	})
}

/* ------------------------------------------------------- Matter Controller */

func (s *Server) handlePlatformMatter(w http.ResponseWriter, r *http.Request, _ platformActor) {
	cfg := s.cfg()
	if cfg == nil {
		writeError(w, http.StatusServiceUnavailable, "configuration is not loaded")
		return
	}
	status := map[string]any{}
	if s.opts.Matter != nil {
		status = s.opts.Matter.Status()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": cfg.Matter.Enabled,
		"mode":    cfg.Matter.Mode,
		"config": map[string]any{
			"deviceName":    cfg.Matter.DeviceName,
			"vendorId":      cfg.Matter.VendorID,
			"productId":     cfg.Matter.ProductID,
			"passcode":      cfg.Matter.Passcode,
			"discriminator": cfg.Matter.Discriminator,
			"port":          cfg.Matter.Port,
			"controlPort":   cfg.Matter.ControlPort,
			"storagePath":   cfg.Matter.StoragePath,
			"sidecarDir":    cfg.Matter.SidecarDir,
			"endpoints":     len(cfg.Endpoints),
			"buttons":       len(cfg.Buttons),
		},
		"status": status,
	})
}

func (s *Server) sidecarResult(w http.ResponseWriter, status int, body map[string]any, err error) {
	if err != nil {
		if errors.Is(err, matter.ErrNotRunning) {
			writeError(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, status, body)
}

func (s *Server) handleControllerNodes(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Matter == nil {
		writeError(w, http.StatusServiceUnavailable, "matter manager is not available")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	status, body, err := s.opts.Matter.ControllerNodes(ctx)
	s.sidecarResult(w, status, body, err)
}

func timeoutFromBody(body map[string]any, def, min, max int) int {
	value := def
	if raw, ok := body["timeoutMs"]; ok {
		if number, ok := raw.(float64); ok && number > 0 {
			value = int(number)
		}
	}
	if value < min {
		value = min
	}
	if value > max {
		value = max
	}
	return value
}

func (s *Server) handleControllerDiscover(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Matter == nil {
		writeError(w, http.StatusServiceUnavailable, "matter manager is not available")
		return
	}
	body := map[string]any{}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	timeoutMs := timeoutFromBody(body, 15000, 1000, 300000)
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutMs+15000)*time.Millisecond)
	defer cancel()
	status, result, err := s.opts.Matter.ControllerDiscover(ctx, body)
	s.sidecarResult(w, status, result, err)
}

func (s *Server) handleControllerCommission(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Matter == nil {
		writeError(w, http.StatusServiceUnavailable, "matter manager is not available")
		return
	}
	body := map[string]any{}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	timeoutMs := timeoutFromBody(body, 90000, 5000, 300000)
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutMs+20000)*time.Millisecond)
	defer cancel()
	status, result, err := s.opts.Matter.ControllerCommission(ctx, body)
	s.sidecarResult(w, status, result, err)
}

func (s *Server) handleControllerDecommission(w http.ResponseWriter, r *http.Request, _ platformActor) {
	if s.opts.Matter == nil {
		writeError(w, http.StatusServiceUnavailable, "matter manager is not available")
		return
	}
	body := map[string]any{}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	timeoutMs := timeoutFromBody(body, 45000, 5000, 300000)
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(timeoutMs+5000)*time.Millisecond)
	defer cancel()
	status, result, err := s.opts.Matter.ControllerDecommission(ctx, body)
	s.sidecarResult(w, status, result, err)
}
