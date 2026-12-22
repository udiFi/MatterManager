package collect

import (
	"bufio"
	"context"
	"os"
	"strconv"
	"strings"

	"router-matter/internal/logging"
	"router-matter/internal/state"
)

// Generic collects what is available from /proc and the host OS. It is the
// fallback for Keenetic Entware and ordinary Linux boxes.
type Generic struct {
	log   *logging.Logger
	rates *rateTracker
}

func NewGeneric(log *logging.Logger) *Generic {
	return &Generic{log: log, rates: newRateTracker()}
}

func (g *Generic) Name() string { return "generic" }

func (g *Generic) Poll(ctx context.Context, st *state.Store) error {
	host := readHostname()
	if host != "" {
		st.Set("router.system.hostname", host, "generic")
	}
	if up, ok := readUptime(); ok {
		st.Set("router.system.uptime", up, "generic")
	}
	if load, ok := readLoad1(); ok {
		st.Set("router.system.cpuload", load, "generic")
	}
	if total, available, ok := readMem(); ok {
		st.Set("router.system.mem_total_kb", total, "generic")
		st.Set("router.system.mem_free_kb", available, "generic")
		if total > 0 {
			st.Set("router.system.mem_used_pct", round1(float64(total-available)/float64(total)*100), "generic")
		}
	}
	if temp, ok := readThermalC(); ok {
		st.Set("router.system.temperature_c", round1(temp), "generic")
	}
	if count := readConntrackCount(); count > 0 {
		st.Set("router.conn.count", count, "generic")
	}

	iface := readDefaultIface()
	if iface != "" {
		st.Set("router.wan.iface", iface, "generic")
		st.Set("router.wan.status", "up", "generic")
		st.Set("router.wan.up", true, "generic")
		if counters, ok := readNetDev()[iface]; ok {
			st.Set("router.wan.rx_bytes", counters.RX, "generic")
			st.Set("router.wan.tx_bytes", counters.TX, "generic")
			rx, tx := g.rates.Rates("wan:"+iface, counters.RX, counters.TX)
			st.Set("router.wan.rx_bps", round0(rx), "generic")
			st.Set("router.wan.tx_bps", round0(tx), "generic")
		}
	}

	if clients, err := readARP(); err == nil {
		st.Set("router.clients.count", len(clients), "generic")
		st.Set("router.clients.list", clients, "generic")
	}
	return nil
}

func readARP() ([]Client, error) {
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var clients []Client
	scanner := bufio.NewScanner(f)
	first := true
	for scanner.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) < 4 || fields[3] == "00:00:00:00:00:00" {
			continue
		}
		clients = append(clients, Client{
			IP:     fields[0],
			MAC:    strings.ToLower(fields[3]),
			Iface:  fields[5],
			Online: true,
		})
	}
	return clients, scanner.Err()
}

func round0(v float64) float64 { return float64(int64(v + 0.5)) }

func round1(v float64) float64 {
	f, _ := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 1, 64), 64)
	return f
}
