package web

import (
	"errors"
	"net/http"
	"strings"

	"router-matter/internal/devices"
)

// handleDevices returns configured external devices together with their last
// polling status.
func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	status := map[string]devices.Status{}
	if s.opts.Devices != nil {
		status = s.opts.Devices.Snapshot()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"devices": cfg.Devices,
		"status":  status,
	})
}

// handleDevicePoll polls one device immediately.
func (s *Server) handleDevicePoll(w http.ResponseWriter, r *http.Request) {
	if s.opts.Devices == nil {
		writeError(w, http.StatusNotImplemented, "devices are not available")
		return
	}
	id := r.PathValue("id")
	err := s.opts.Devices.Poll(id)
	st := s.opts.Devices.Snapshot()[id]
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "status": st})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "status": st})
}

// handleDeviceControl switches a relay/outlet on a device immediately.
func (s *Server) handleDeviceControl(w http.ResponseWriter, r *http.Request) {
	if s.opts.Devices == nil {
		writeError(w, http.StatusNotImplemented, "devices are not available")
		return
	}
	var body struct {
		Value any `json:"value"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	on, ok := parseOnOff(body.Value)
	if !ok {
		writeError(w, http.StatusBadRequest, "value must be true or false")
		return
	}
	id := r.PathValue("id")
	control := r.PathValue("control")
	if err := s.opts.Devices.SetControl(id, control, on); err != nil {
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, devices.ErrUnknownDevice), errors.Is(err, devices.ErrUnknownControl):
			status = http.StatusNotFound
		case errors.Is(err, devices.ErrCommandMissing):
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": err.Error(), "status": s.opts.Devices.Snapshot()[id]})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "value": on, "status": s.opts.Devices.Snapshot()[id]})
}

func parseOnOff(v any) (bool, bool) {
	switch typed := v.(type) {
	case bool:
		return typed, true
	case float64:
		if typed == 1 {
			return true, true
		}
		if typed == 0 {
			return false, true
		}
	case int:
		if typed == 1 {
			return true, true
		}
		if typed == 0 {
			return false, true
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(typed)) {
		case "1", "true", "on", "yes":
			return true, true
		case "0", "false", "off", "no":
			return false, true
		}
	}
	return false, false
}
