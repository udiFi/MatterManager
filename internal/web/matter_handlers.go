package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"

	"router-matter/internal/config"
	"router-matter/internal/template"
)

func (s *Server) handleMatter(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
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
			"storagePath":   cfg.Matter.StoragePath,
			"sidecarDir":    cfg.Matter.SidecarDir,
			"endpoints":     len(cfg.Endpoints),
			"buttons":       len(cfg.Buttons),
		},
		"status": s.opts.Matter.Status(),
	})
}

func (s *Server) handleMatterCommission(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	res, err := s.opts.Matter.Commission(ctx)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error(), "result": res})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
}

func (s *Server) handleMatterRestart(w http.ResponseWriter, r *http.Request) {
	s.opts.Matter.Restart()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleQR renders the Matter pairing QR as SVG. It is only available to an
// authenticated user because the page embeds it with <img src>.
func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	text := pairingQR(s.opts.Matter.Status())
	if text == "" || len(text) > 256 {
		http.Error(w, "pairing code not available", http.StatusNotFound)
		return
	}
	svg, err := qrSVG(text)
	if err != nil {
		http.Error(w, "cannot render QR: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(svg))
}

func pairingQR(status map[string]any) string {
	sidecar, _ := status["sidecar"].(map[string]any)
	if sidecar == nil {
		return ""
	}
	codes, _ := sidecar["pairingCodes"].(map[string]any)
	if codes == nil {
		return ""
	}
	qr, _ := codes["qrPairingCode"].(string)
	return qr
}

func qrSVG(text string) (string, error) {
	code, err := qrcode.New(text, qrcode.Medium)
	if err != nil {
		return "", err
	}
	code.DisableBorder = true
	bitmap := code.Bitmap()
	modules := len(bitmap)
	quiet := 4
	size := modules + quiet*2

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="512" height="512" shape-rendering="crispEdges">`, size, size)
	fmt.Fprintf(&b, `<rect width="100%%" height="100%%" fill="#ffffff"/><path fill="#000000" d="`)
	for y, row := range bitmap {
		x := 0
		for x < len(row) {
			if !row[x] {
				x++
				continue
			}
			start := x
			for x < len(row) && row[x] {
				x++
			}
			fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", start+quiet, y+quiet, x-start, x-start)
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String(), nil
}

func (s *Server) handleBridgeConfig(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	endpoints := make([]map[string]any, 0, len(cfg.Endpoints))
	for _, ep := range cfg.Endpoints {
		item := map[string]any{
			"id": ep.ID, "type": ep.Type, "name": ep.Name, "topic": ep.Topic,
			"unit": ep.Unit, "invert": ep.Invert, "scale": ep.Scale,
			"fractionDigits": ep.FractionDigits,
		}
		if ep.Min != nil {
			item["min"] = *ep.Min
		}
		if ep.Max != nil {
			item["max"] = *ep.Max
		}
		if ep.Write != nil {
			item["writable"] = true
			if ep.Write.Action != "" {
				item["action"] = ep.Write.Action
			}
			if ep.Write.Device != "" {
				item["device"] = ep.Write.Device
			}
			if ep.Write.Control != "" {
				item["control"] = ep.Write.Control
			}
		}
		endpoints = append(endpoints, item)
	}
	buttons := make([]map[string]any, 0, len(cfg.Buttons))
	for _, btn := range cfg.Buttons {
		buttons = append(buttons, map[string]any{
			"id": btn.ID, "name": btn.Name, "exposeToMatter": btn.ExposeToMatter,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deviceName":    cfg.Matter.DeviceName,
		"vendorId":      cfg.Matter.VendorID,
		"productId":     cfg.Matter.ProductID,
		"vendorName":    cfg.Matter.VendorName,
		"productName":   cfg.Matter.ProductName,
		"passcode":      cfg.Matter.Passcode,
		"discriminator": cfg.Matter.Discriminator,
		"port":          cfg.Matter.Port,
		"storagePath":   cfg.Matter.StoragePath,
		"endpoints":     endpoints,
		"buttons":       buttons,
	})
}

func (s *Server) handleBridgeState(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg()
	endpoints := make(map[string]any, len(cfg.Endpoints))
	for _, ep := range cfg.Endpoints {
		entry, ok := s.opts.Store.Entry(ep.Topic)
		if !ok {
			endpoints[ep.ID] = map[string]any{"value": nil, "ts": 0}
			continue
		}
		endpoints[ep.ID] = map[string]any{"value": entry.Value, "ts": entry.TS, "topic": ep.Topic}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"updatedAt": s.opts.Store.UpdatedAt(),
		"endpoints": endpoints,
	})
}

func (s *Server) handleBridgeCommand(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EndpointID string         `json:"endpointId"`
		ButtonID   string         `json:"buttonId"`
		Command    string         `json:"command"`
		Value      any            `json:"value"`
		Params     map[string]any `json:"params"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	cfg := s.cfg()

	if body.ButtonID != "" {
		var button *config.Button
		for i := range cfg.Buttons {
			if cfg.Buttons[i].ID == body.ButtonID {
				button = &cfg.Buttons[i]
				break
			}
		}
		if button == nil {
			writeError(w, http.StatusNotFound, "unknown button")
			return
		}
		res := s.opts.Actions.Run(button.Action, template.Context{
			Params:  body.Params,
			Trigger: "matter:button:" + button.ID,
			Store:   s.opts.Store,
		})
		writeJSON(w, http.StatusOK, res)
		return
	}

	var endpoint *config.Endpoint
	for i := range cfg.Endpoints {
		if cfg.Endpoints[i].ID == body.EndpointID {
			endpoint = &cfg.Endpoints[i]
			break
		}
	}
	if endpoint == nil {
		writeError(w, http.StatusNotFound, "unknown endpoint")
		return
	}
	if endpoint.Write == nil {
		writeError(w, http.StatusBadRequest, "endpoint is read-only")
		return
	}

	value := body.Value
	switch strings.ToLower(body.Command) {
	case "on":
		value = true
	case "off":
		value = false
	case "toggle":
		current, _ := s.opts.Store.Get(endpoint.Topic)
		value = !truthy(current)
	case "set":
		// keep the supplied value
	}

	params := map[string]any{}
	for k, v := range endpoint.Write.Params {
		params[k] = v
	}
	for k, v := range body.Params {
		params[k] = v
	}
	if endpoint.Write.Device != "" || endpoint.Write.Control != "" {
		if s.opts.Devices == nil {
			writeError(w, http.StatusServiceUnavailable, "devices are not available")
			return
		}
		on := truthy(value)
		if err := s.opts.Devices.SetControl(endpoint.Write.Device, endpoint.Write.Control, on); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error(), "value": on})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"value":   on,
			"device":  endpoint.Write.Device,
			"control": endpoint.Write.Control,
		})
		return
	}
	res := s.opts.Actions.Run(endpoint.Write.Action, template.Context{
		Value:   value,
		Params:  params,
		Topic:   endpoint.Topic,
		Trigger: "matter:endpoint:" + endpoint.ID,
		Store:   s.opts.Store,
	})
	if res.OK {
		s.opts.Store.Set(endpoint.Topic, value, "matter")
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": res.OK, "result": res, "value": value})
}

func truthy(v any) bool {
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		s := strings.ToLower(strings.TrimSpace(typed))
		return s == "true" || s == "1" || s == "on" || s == "up" || s == "yes"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	default:
		return false
	}
}
