package collect

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type ifaceCounters struct {
	RX uint64
	TX uint64
}

func readNetDev() map[string]ifaceCounters {
	out := map[string]ifaceCounters{}
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return out
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		name := strings.TrimSpace(line[:idx])
		fields := strings.Fields(line[idx+1:])
		if len(fields) < 9 {
			continue
		}
		rx, _ := strconv.ParseUint(fields[0], 10, 64)
		tx, _ := strconv.ParseUint(fields[8], 10, 64)
		out[name] = ifaceCounters{RX: rx, TX: tx}
	}
	return out
}

func readDefaultIface() string {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		// Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
		if len(fields) < 8 {
			continue
		}
		if fields[1] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 32)
		if err != nil || flags&0x2 == 0 { // RTF_GATEWAY
			continue
		}
		return fields[0]
	}
	return ""
}

func readUptime() (float64, bool) {
	data, err := readFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(data)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	return v, err == nil
}

func readLoad1() (float64, bool) {
	data, err := readFile("/proc/loadavg")
	if err != nil {
		return 0, false
	}
	fields := strings.Fields(data)
	if len(fields) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	return v, err == nil
}

func readMem() (totalKB, availableKB uint64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	var free, buffers, cached uint64
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSuffix(fields[0], ":") {
		case "MemTotal":
			totalKB = value
		case "MemAvailable":
			availableKB = value
			ok = true
		case "MemFree":
			free = value
		case "Buffers":
			buffers = value
		case "Cached":
			cached = value
		}
	}
	if !ok {
		availableKB = free + buffers + cached
	}
	return totalKB, availableKB, totalKB > 0
}

func readHostname() string {
	if name, err := os.Hostname(); err == nil && name != "" {
		return name
	}
	if name, err := readFile("/proc/sys/kernel/hostname"); err == nil {
		return name
	}
	return ""
}

func readThermalC() (float64, bool) {
	zones, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	best := 0.0
	found := false
	for _, zone := range zones {
		raw, err := readFile(zone)
		if err != nil {
			continue
		}
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			continue
		}
		c := v / 1000
		if c > 200 { // some drivers report millivolts or raw garbage
			continue
		}
		if !found || c > best {
			best = c
			found = true
		}
	}
	return best, found
}

func readConntrackCount() int {
	f, err := os.Open("/proc/net/nf_conntrack")
	if err != nil {
		return 0
	}
	defer f.Close()
	count := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		count++
	}
	return count
}

type rateSample struct {
	ts     time.Time
	rx, tx uint64
}

type rateTracker struct {
	mu   sync.Mutex
	last map[string]rateSample
}

func newRateTracker() *rateTracker {
	return &rateTracker{last: map[string]rateSample{}}
}

// Rates returns bytes-per-second between the previous and current counters.
func (r *rateTracker) Rates(key string, rx, tx uint64) (float64, float64) {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	prev, ok := r.last[key]
	r.last[key] = rateSample{ts: now, rx: rx, tx: tx}
	if !ok {
		return 0, 0
	}
	seconds := now.Sub(prev.ts).Seconds()
	if seconds <= 0 {
		return 0, 0
	}
	var rxRate, txRate float64
	if rx >= prev.rx {
		rxRate = float64(rx-prev.rx) / seconds
	}
	if tx >= prev.tx {
		txRate = float64(tx-prev.tx) / seconds
	}
	return rxRate, txRate
}
