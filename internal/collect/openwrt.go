package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

// OpenWrt collects data through ubus, uci and /proc.
type OpenWrt struct {
	cfg   config.RouterConfig
	log   *logging.Logger
	rates *rateTracker
}

func NewOpenWrt(cfg config.RouterConfig, log *logging.Logger) *OpenWrt {
	return &OpenWrt{cfg: cfg, log: log, rates: newRateTracker()}
}

func (o *OpenWrt) Name() string { return "openwrt" }

func runCmd(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.Output()
}

func (o *OpenWrt) ubus(ctx context.Context, args ...string) ([]byte, error) {
	return runCmd(ctx, "ubus", args...)
}

func (o *OpenWrt) ubusJSON(ctx context.Context, out any, args ...string) error {
	data, err := o.ubus(ctx, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("ubus %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func (o *OpenWrt) Poll(ctx context.Context, st *state.Store) error {
	st.Set("router.platform", "openwrt", "openwrt")
	st.Set("router.system.hostname", readHostname(), "openwrt")
	if up, ok := readUptime(); ok {
		st.Set("router.system.uptime", up, "openwrt")
	}
	if load, ok := readLoad1(); ok {
		st.Set("router.system.cpuload", load, "openwrt")
	}
	if total, available, ok := readMem(); ok {
		st.Set("router.system.mem_total_kb", total, "openwrt")
		st.Set("router.system.mem_free_kb", available, "openwrt")
		if total > 0 {
			st.Set("router.system.mem_used_pct", round1(float64(total-available)/float64(total)*100), "openwrt")
		}
	}
	if count := readConntrackCount(); count > 0 {
		st.Set("router.conn.count", count, "openwrt")
	}
	if temp, ok := o.temperature(); ok {
		st.Set("router.system.temperature_c", round1(temp), "openwrt")
	}

	var board struct {
		Model   string `json:"model"`
		System  string `json:"system"`
		Release struct {
			Description string `json:"description"`
			Version     string `json:"version"`
		} `json:"release"`
	}
	if err := o.ubusJSON(ctx, &board, "call", "system", "board"); err == nil {
		if board.Model != "" {
			st.Set("router.system.model", board.Model, "openwrt")
		}
		firmware := board.Release.Description
		if firmware == "" {
			firmware = board.Release.Version
		}
		if firmware != "" {
			st.Set("router.system.firmware", firmware, "openwrt")
		}
		if board.System != "" {
			st.Set("router.system.board", board.System, "openwrt")
		}
	}

	wan := o.wanStatus(ctx)
	if wan != nil {
		st.Set("router.wan.up", wan.Up, "openwrt")
		if wan.Up {
			st.Set("router.wan.status", "up", "openwrt")
		} else {
			st.Set("router.wan.status", "down", "openwrt")
		}
		st.Set("router.wan.iface", wan.Device, "openwrt")
		st.Set("router.wan.proto", wan.Proto, "openwrt")
		if len(wan.IPv4) > 0 {
			st.Set("router.wan.ip", wan.IPv4[0].Address, "openwrt")
			st.Set("router.wan.netmask", prefixToMask(wan.IPv4[0].Mask), "openwrt")
		}
		st.Set("router.wan.uptime", wan.Uptime, "openwrt")
		iface := wan.L3Device
		if iface == "" {
			iface = wan.Device
		}
		if counters, ok := readNetDev()[iface]; ok {
			st.Set("router.wan.rx_bytes", counters.RX, "openwrt")
			st.Set("router.wan.tx_bytes", counters.TX, "openwrt")
			rx, tx := o.rates.Rates("wan:"+iface, counters.RX, counters.TX)
			st.Set("router.wan.rx_bps", round0(rx), "openwrt")
			st.Set("router.wan.tx_bps", round0(tx), "openwrt")
		}
	}

	if o.cfg.OpenWrt.Ubus && o.cfg.OpenWrt.Iwinfo {
		o.collectWifi(ctx, st)
	}
	if o.cfg.OpenWrt.Ubus {
		o.collectLeases(ctx, st)
	}
	o.collectGuestWifi(ctx, st)
	return nil
}

type wanIPv4 struct {
	Address string `json:"address"`
	Mask    int    `json:"mask"`
}

type wanInfo struct {
	Up       bool      `json:"up"`
	Proto    string    `json:"proto"`
	Device   string    `json:"device"`
	L3Device string    `json:"l3_device"`
	Uptime   int64     `json:"uptime"`
	IPv4     []wanIPv4 `json:"ipv4-address"`
}

func (o *OpenWrt) wanStatus(ctx context.Context) *wanInfo {
	var wan wanInfo
	if err := o.ubusJSON(ctx, &wan, "call", "network.interface.wan", "status"); err == nil {
		return &wan
	}

	var dump struct {
		Interface []struct {
			Interface string    `json:"interface"`
			Up        bool      `json:"up"`
			Proto     string    `json:"proto"`
			Device    string    `json:"device"`
			L3Device  string    `json:"l3_device"`
			Uptime    int64     `json:"uptime"`
			IPv4      []wanIPv4 `json:"ipv4-address"`
		} `json:"interface"`
	}
	if err := o.ubusJSON(ctx, &dump, "call", "network.interface", "dump"); err != nil {
		return nil
	}
	for _, item := range dump.Interface {
		if item.Interface == "wan" || item.Interface == "wwan" || strings.HasPrefix(item.Interface, "wan") {
			return &wanInfo{
				Up: item.Up, Proto: item.Proto, Device: item.Device,
				L3Device: item.L3Device, Uptime: item.Uptime, IPv4: item.IPv4,
			}
		}
	}
	return nil
}

func (o *OpenWrt) temperature() (float64, bool) {
	if o.cfg.OpenWrt.ThermalZone != "" {
		if raw, err := readFile(o.cfg.OpenWrt.ThermalZone); err == nil {
			if v, err := strconv.ParseFloat(raw, 64); err == nil {
				if v > 1000 {
					v /= 1000
				}
				return v, true
			}
		}
	}
	return readThermalC()
}

type assocEntry struct {
	MAC    string `json:"mac"`
	Signal int    `json:"signal"`
	Noise  int    `json:"noise"`
}

func (o *OpenWrt) collectWifi(ctx context.Context, st *state.Store) {
	var devices struct {
		Devices []string `json:"devices"`
	}
	if err := o.ubusJSON(ctx, &devices, "call", "iwinfo", "devices"); err != nil {
		return
	}
	total := 0
	for _, dev := range devices.Devices {
		var info struct {
			SSID    string `json:"ssid"`
			Channel int    `json:"channel"`
		}
		_ = o.ubusJSON(ctx, &info, "call", "iwinfo", "info", fmt.Sprintf(`{"device":%q}`, dev))
		var assoc struct {
			Results []assocEntry `json:"results"`
		}
		_ = o.ubusJSON(ctx, &assoc, "call", "iwinfo", "assoclist", fmt.Sprintf(`{"device":%q}`, dev))

		name := SanitizeIface(dev)
		if info.SSID != "" {
			st.Set("router.wifi."+name+".ssid", info.SSID, "openwrt")
		}
		if info.Channel > 0 {
			st.Set("router.wifi."+name+".channel", info.Channel, "openwrt")
		}
		st.Set("router.wifi."+name+".clients", len(assoc.Results), "openwrt")
		total += len(assoc.Results)
	}
	if len(devices.Devices) > 0 {
		st.Set("router.wifi.clients", total, "openwrt")
	}
}

func (o *OpenWrt) collectLeases(ctx context.Context, st *state.Store) {
	var leasesDoc map[string]any
	if err := o.ubusJSON(ctx, &leasesDoc, "call", "dhcp", "ipv4leases"); err != nil {
		return
	}
	byMAC := map[string]*Client{}
	walkLeases(leasesDoc, func(item map[string]any) {
		mac := strings.ToLower(str(item["mac"]))
		if mac == "" {
			return
		}
		client := &Client{
			MAC:      mac,
			IP:       str(item["ip"]),
			Hostname: str(item["hostname"]),
			Online:   true,
		}
		if _, ok := item["valid"]; ok {
			client.Online = true
		}
		byMAC[mac] = client
	})

	// Enrich with wireless stations.
	var devices struct {
		Devices []string `json:"devices"`
	}
	if o.cfg.OpenWrt.Iwinfo && o.ubusJSON(ctx, &devices, "call", "iwinfo", "devices") == nil {
		for _, dev := range devices.Devices {
			var assoc struct {
				Results []assocEntry `json:"results"`
			}
			if o.ubusJSON(ctx, &assoc, "call", "iwinfo", "assoclist", fmt.Sprintf(`{"device":%q}`, dev)) != nil {
				continue
			}
			var info struct {
				SSID string `json:"ssid"`
			}
			_ = o.ubusJSON(ctx, &info, "call", "iwinfo", "info", fmt.Sprintf(`{"device":%q}`, dev))
			for _, entry := range assoc.Results {
				mac := strings.ToLower(entry.MAC)
				client := byMAC[mac]
				if client == nil {
					client = &Client{MAC: mac, Online: true}
					byMAC[mac] = client
				}
				client.Iface = dev
				client.SSID = info.SSID
				client.Signal = entry.Signal
				client.Online = true
			}
		}
	}

	clients := make([]Client, 0, len(byMAC))
	for _, c := range byMAC {
		clients = append(clients, *c)
	}
	if len(clients) > 0 {
		st.Set("router.clients.count", len(clients), "openwrt")
		st.Set("router.clients.list", clients, "openwrt")
	}
}

func walkLeases(doc map[string]any, fn func(map[string]any)) {
	if devices, ok := doc["device"].(map[string]any); ok {
		for _, dev := range devices {
			devMap, ok := dev.(map[string]any)
			if !ok {
				continue
			}
			leases, ok := devMap["leases"].([]any)
			if !ok {
				continue
			}
			for _, lease := range leases {
				if item, ok := lease.(map[string]any); ok {
					fn(item)
				}
			}
		}
	}
}

func (o *OpenWrt) collectGuestWifi(ctx context.Context, st *state.Store) {
	section := o.findGuestSection(ctx)
	if section == "" {
		section = "guest"
	}
	disabled, err := runCmd(ctx, "uci", "-q", "get", "wireless."+section+".disabled")
	if err != nil {
		return
	}
	enabled := strings.TrimSpace(string(disabled)) != "1"
	st.Set("router.wifi.guest_enabled", enabled, "openwrt")
	if ssid, err := runCmd(ctx, "uci", "-q", "get", "wireless."+section+".ssid"); err == nil {
		if v := strings.TrimSpace(string(ssid)); v != "" {
			st.Set("router.wifi.guest_ssid", v, "openwrt")
		}
	}
}

func (o *OpenWrt) findGuestSection(ctx context.Context) string {
	out, err := runCmd(ctx, "uci", "show", "wireless")
	if err != nil {
		return ""
	}
	lines := strings.Split(string(out), "\n")
	// First pass: an explicit section named *guest*.
	for _, line := range lines {
		if strings.HasPrefix(line, "wireless.") && strings.Contains(line, ".ssid=") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "guest") || strings.Contains(lower, "гост") {
				rest := strings.TrimPrefix(line, "wireless.")
				if idx := strings.Index(rest, "."); idx > 0 {
					return rest[:idx]
				}
			}
		}
	}
	return ""
}

func prefixToMask(prefix int) string {
	if prefix < 0 || prefix > 32 {
		return ""
	}
	mask := uint32(0xffffffff) << (32 - prefix)
	return fmt.Sprintf("%d.%d.%d.%d", byte(mask>>24), byte(mask>>16), byte(mask>>8), byte(mask))
}

func str(v any) string {
	switch typed := v.(type) {
	case nil:
		return ""
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		return fmt.Sprint(typed)
	}
}
