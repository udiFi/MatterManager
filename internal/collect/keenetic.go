package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

// Keenetic talks to the router's local RCI JSON API (usually localhost:79).
type Keenetic struct {
	cfg    config.RouterConfig
	log    *logging.Logger
	client *http.Client
	rates  *rateTracker
}

func NewKeenetic(cfg config.RouterConfig, log *logging.Logger) *Keenetic {
	timeout := time.Duration(cfg.Keenetic.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	return &Keenetic{
		cfg:    cfg,
		log:    log,
		client: &http.Client{Timeout: timeout},
		rates:  newRateTracker(),
	}
}

func (k *Keenetic) Name() string { return "keenetic" }

func (k *Keenetic) Poll(ctx context.Context, st *state.Store) error {
	st.Set("router.platform", "keenetic", "keenetic")
	st.Set("router.system.hostname", readHostname(), "keenetic")

	var firstErr error

	var version map[string]any
	if err := k.show(ctx, "version", &version); err != nil {
		firstErr = err
	} else {
		if title := str(version["title"]); title != "" {
			st.Set("router.system.model", title, "keenetic")
		}
		if release := str(version["release"]); release != "" {
			st.Set("router.system.firmware", "KeeneticOS "+release, "keenetic")
		}
		if arch := str(version["arch"]); arch != "" {
			st.Set("router.system.board", arch, "keenetic")
		}
		if device := str(version["device"]); device != "" {
			st.Set("router.system.model", device, "keenetic")
		}
	}

	var system map[string]any
	if err := k.show(ctx, "system", &system); err != nil {
		if firstErr == nil {
			firstErr = err
		}
	} else {
		if v, ok := numOf(system["cpuload"]); ok {
			st.Set("router.system.cpuload", v, "keenetic")
		}
		if v, ok := numOf(system["uptime"]); ok {
			st.Set("router.system.uptime", v, "keenetic")
		}
		total, okTotal := numOf(system["memtotal"])
		free, okFree := numOf(system["memfree"])
		if avail, ok := numOf(system["memavailable"]); ok {
			free = avail
			okFree = ok
		}
		if okTotal && okFree {
			st.Set("router.system.mem_total_kb", total, "keenetic")
			st.Set("router.system.mem_free_kb", free, "keenetic")
			if total > 0 {
				st.Set("router.system.mem_used_pct", round1((total-free)/total*100), "keenetic")
			}
		}
		if v, ok := numOf(system["temperature"]); ok {
			st.Set("router.system.temperature_c", round1(v), "keenetic")
		}
	}
	if _, ok := st.Get("router.system.temperature_c"); !ok {
		if temp, ok := readThermalC(); ok {
			st.Set("router.system.temperature_c", round1(temp), "keenetic")
		}
	}
	if count := readConntrackCount(); count > 0 {
		st.Set("router.conn.count", count, "keenetic")
	}

	interfaces := k.interfaces(ctx)
	wan := k.wanInterface(ctx, interfaces)
	if wan != nil {
		st.Set("router.wan.up", boolOf(wan["up"]) || boolOf(wan["connected"]), "keenetic")
		if boolOf(wan["up"]) || boolOf(wan["connected"]) {
			st.Set("router.wan.status", "up", "keenetic")
		} else {
			st.Set("router.wan.status", "down", "keenetic")
		}
		st.Set("router.wan.iface", str(wan["id"]), "keenetic")
		if proto := str(wan["type"]); proto != "" {
			st.Set("router.wan.proto", strings.ToLower(proto), "keenetic")
		}
		if ip := str(wan["address"]); ip != "" {
			st.Set("router.wan.ip", ip, "keenetic")
		}
		rx, rxOK := numOf(wan["rxbytes"])
		tx, txOK := numOf(wan["txbytes"])
		if rxOK {
			st.Set("router.wan.rx_bytes", uint64(rx), "keenetic")
		}
		if txOK {
			st.Set("router.wan.tx_bytes", uint64(tx), "keenetic")
		}
		if rxOK && txOK {
			rxBps, txBps := k.rates.Rates("wan:"+str(wan["id"]), uint64(rx), uint64(tx))
			st.Set("router.wan.rx_bps", round0(rxBps), "keenetic")
			st.Set("router.wan.tx_bps", round0(txBps), "keenetic")
		}
	}

	if k.cfg.FetchClients {
		clients := k.clients(ctx)
		st.Set("router.clients.count", len(clients), "keenetic")
		st.Set("router.clients.list", clients, "keenetic")
	}

	k.wifi(ctx, st, interfaces)
	return firstErr
}

func (k *Keenetic) baseURL() string {
	base := strings.TrimRight(k.cfg.Keenetic.URL, "/")
	if base == "" {
		base = "http://localhost:79"
	}
	return base
}

func nestBody(path string, leaf any) map[string]any {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	var build func(i int) any
	build = func(i int) any {
		if i == len(parts) {
			return leaf
		}
		return map[string]any{parts[i]: build(i + 1)}
	}
	if len(parts) == 0 {
		return map[string]any{}
	}
	return build(0).(map[string]any)
}

// show fetches {"show": {...path}} from RCI and unwraps the requested node.
func (k *Keenetic) show(ctx context.Context, path string, out any) error {
	payload, err := json.Marshal(map[string]any{"show": nestBody(path, map[string]any{})})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", k.baseURL()+"/rci/", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if k.cfg.Keenetic.Username != "" {
		req.SetBasicAuth(k.cfg.Keenetic.Username, k.cfg.Keenetic.Password)
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return fmt.Errorf("RCI: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if resp.StatusCode != 200 {
		return fmt.Errorf("RCI %s: HTTP %d", path, resp.StatusCode)
	}

	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return fmt.Errorf("RCI %s: %w", path, err)
	}
	if wrapped, ok := root.(map[string]any); ok {
		if inner, ok := wrapped["show"]; ok {
			root = inner
		}
	}
	cur := root
	for _, part := range strings.Split(strings.Trim(path, "/"), "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			break
		}
		next, ok := m[part]
		if !ok {
			break
		}
		cur = next
	}
	data, err := json.Marshal(cur)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func (k *Keenetic) interfaces(ctx context.Context) map[string]any {
	var raw map[string]any
	if err := k.show(ctx, "interface", &raw); err != nil {
		return nil
	}
	return raw
}

func (k *Keenetic) wanInterface(ctx context.Context, interfaces map[string]any) map[string]any {
	if interfaces == nil {
		return nil
	}
	name := ""
	var routes any
	if err := k.show(ctx, "ip/route", &routes); err == nil {
		for _, entry := range asList(routes) {
			dest := str(entry["destination"])
			prefix := str(entry["prefix"])
			mask := str(entry["mask"])
			if dest == "0.0.0.0" && (mask == "0.0.0.0" || mask == "") || prefix == "0.0.0.0/0" {
				name = str(entry["interface"])
				if name != "" {
					break
				}
			}
		}
	}
	if name != "" {
		if iface, ok := interfaces[name].(map[string]any); ok {
			iface["id"] = name
			return iface
		}
	}
	for key, value := range interfaces {
		iface, ok := value.(map[string]any)
		if !ok {
			continue
		}
		if boolOf(iface["global"]) && str(iface["address"]) != "" {
			iface["id"] = key
			return iface
		}
	}
	return nil
}

func (k *Keenetic) clients(ctx context.Context) []Client {
	var raw any
	if err := k.show(ctx, "ip/hotspot", &raw); err != nil {
		return nil
	}
	list := asList(raw)
	out := make([]Client, 0, len(list))
	for _, item := range list {
		mac := strings.ToLower(str(item["mac"]))
		if mac == "" {
			continue
		}
		name := str(item["name"])
		if name == "" {
			name = str(item["hostname"])
		}
		c := Client{
			MAC:      mac,
			IP:       str(item["ip"]),
			Hostname: name,
			Iface:    str(item["interface"]),
			SSID:     str(item["ssid"]),
			Online:   boolOf(item["active"]) || boolOf(item["link"]),
		}
		if signal, ok := numOf(item["signal"]); ok {
			c.Signal = int(signal)
		}
		if rx, ok := numOf(item["rxbytes"]); ok {
			c.RX = int64(rx)
		}
		if tx, ok := numOf(item["txbytes"]); ok {
			c.TX = int64(tx)
		}
		if !c.Online {
			// Entries in the hotspot list are generally active unless marked otherwise.
			c.Online = true
		}
		out = append(out, c)
	}
	return out
}

func (k *Keenetic) wifi(ctx context.Context, st *state.Store, interfaces map[string]any) {
	if interfaces == nil {
		return
	}
	perSSID := map[string]int{}
	if clients, ok := st.Get("router.clients.list"); ok {
		if list, ok := clients.([]Client); ok {
			for _, c := range list {
				if c.SSID != "" {
					perSSID[c.SSID]++
				}
			}
		}
	}

	guestFound := false
	for name, value := range interfaces {
		iface, ok := value.(map[string]any)
		if !ok {
			continue
		}
		ssid := str(iface["ssid"])
		if ssid == "" {
			continue
		}
		key := SanitizeIface(name)
		st.Set("router.wifi."+key+".ssid", ssid, "keenetic")
		st.Set("router.wifi."+key+".enabled", boolOf(iface["up"]), "keenetic")
		if ch, ok := numOf(iface["channel"]); ok {
			st.Set("router.wifi."+key+".channel", ch, "keenetic")
		}
		st.Set("router.wifi."+key+".clients", perSSID[ssid], "keenetic")

		lower := strings.ToLower(ssid)
		if strings.Contains(lower, "guest") || strings.Contains(lower, "гост") {
			guestFound = true
			enabled := boolOf(iface["up"])
			st.Set("router.wifi.guest_enabled", enabled, "keenetic")
			st.Set("router.wifi.guest_ssid", ssid, "keenetic")
		}
	}
	if !guestFound {
		st.Set("router.wifi.guest_enabled", nil, "keenetic")
	}
}

func asList(raw any) []map[string]any {
	switch typed := raw.(type) {
	case []any:
		out := make([]map[string]any, 0, len(typed))
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		for _, key := range []string{"host", "hotspot", "route", "list", "items"} {
			if inner, ok := typed[key]; ok {
				return asList(inner)
			}
		}
		if len(typed) > 0 {
			out := make([]map[string]any, 0, len(typed))
			for _, item := range typed {
				if m, ok := item.(map[string]any); ok {
					out = append(out, m)
				}
			}
			return out
		}
	}
	return nil
}

func numOf(v any) (float64, bool) {
	switch typed := v.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return f, err == nil
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func boolOf(v any) bool {
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		s := strings.ToLower(strings.TrimSpace(typed))
		return s == "true" || s == "1" || s == "yes" || s == "up" || s == "on"
	case float64:
		return typed != 0
	default:
		return false
	}
}
