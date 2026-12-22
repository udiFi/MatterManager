// Package netmgr implements the Network Manager: interface enumeration, DNS
// resolver settings, ping and raw routing/neighbour table output. Nothing is
// simulated: when a system command is not installed the result says so.
package netmgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	maxRawBytes     = 256 * 1024
	defaultPingWait = 5
)

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._:-]{0,251}[A-Za-z0-9])?$`)

// Interface is one network interface with its addresses.
type Interface struct {
	Name         string   `json:"name"`
	Index        int      `json:"index"`
	MTU          int      `json:"mtu"`
	HardwareAddr string   `json:"hardwareAddr,omitempty"`
	Flags        []string `json:"flags"`
	Up           bool     `json:"up"`
	Loopback     bool     `json:"loopback"`
	Addrs        []string `json:"addrs"`
}

// CommandOutput is the honest result of a system table lookup.
type CommandOutput struct {
	Available bool   `json:"available"`
	Command   string `json:"command,omitempty"`
	Raw       string `json:"raw,omitempty"`
	Error     string `json:"error,omitempty"`
}

// DNSInfo describes the resolver configuration found on the host.
type DNSInfo struct {
	Source  string   `json:"source"`
	Servers []string `json:"servers"`
	Search  []string `json:"search,omitempty"`
	Raw     string   `json:"raw,omitempty"`
	Error   string   `json:"error,omitempty"`
}

// PingResult is the outcome of a system ping.
type PingResult struct {
	Host       string `json:"host"`
	OK         bool   `json:"ok"`
	Command    string `json:"command"`
	Raw        string `json:"raw,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMs int64  `json:"durationMs"`
}

// Engine runs network lookups.
type Engine struct{}

func New() *Engine { return &Engine{} }

// Interfaces lists the host network interfaces through the standard library.
func (e *Engine) Interfaces() ([]Interface, error) {
	list, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(list))
	for _, iface := range list {
		item := Interface{
			Name:         iface.Name,
			Index:        iface.Index,
			MTU:          iface.MTU,
			HardwareAddr: iface.HardwareAddr.String(),
			Flags:        strings.Split(iface.Flags.String(), ","),
			Up:           iface.Flags&net.FlagUp != 0,
			Loopback:     iface.Flags&net.FlagLoopback != 0,
			Addrs:        []string{},
		}
		if addrs, err := iface.Addrs(); err == nil {
			for _, addr := range addrs {
				item.Addrs = append(item.Addrs, addr.String())
			}
		}
		out = append(out, item)
	}
	return out, nil
}

// run executes a system command with a timeout and bounded output.
func run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, name, args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return "", err
	}
	data, _ := io.ReadAll(io.LimitReader(stdout, maxRawBytes))
	waitErr := cmd.Wait()
	raw := strings.TrimRight(string(data), "\r\n")
	if cctx.Err() == context.DeadlineExceeded {
		return raw, fmt.Errorf("%s timed out after %s", name, timeout)
	}
	if waitErr != nil {
		// Some tools (ip neigh, route) print usable output and still fail or
		// print to stderr merged above; keep the raw text but return the error.
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && len(raw) > 0 {
			return raw, fmt.Errorf("%s exited with code %d", name, exitErr.ExitCode())
		}
		return raw, waitErr
	}
	return raw, nil
}

func isNotFound(err error) bool {
	if errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var execErr *exec.Error
	return errors.As(err, &execErr) && errors.Is(execErr.Err, exec.ErrNotFound)
}

func commandResult(ctx context.Context, timeout time.Duration, candidates [][]string) CommandOutput {
	var last CommandOutput
	for _, candidate := range candidates {
		if len(candidate) == 0 {
			continue
		}
		label := strings.Join(candidate, " ")
		raw, err := run(ctx, timeout, candidate[0], candidate[1:]...)
		if err != nil && isNotFound(err) {
			last = CommandOutput{Command: label, Error: fmt.Sprintf("command not found: %s", candidate[0])}
			continue
		}
		if raw == "" && err != nil {
			// The command started but produced nothing (e.g. permission error).
			last = CommandOutput{Command: label, Error: err.Error()}
			continue
		}
		out := CommandOutput{Available: true, Command: label, Raw: raw}
		if err != nil {
			out.Error = err.Error()
		}
		return out
	}
	if last.Error == "" {
		last.Error = "no usable system command found"
	}
	return last
}

// Routes returns the kernel routing table as raw output of the platform tool.
func (e *Engine) Routes(ctx context.Context) CommandOutput {
	switch runtime.GOOS {
	case "windows":
		return commandResult(ctx, 5*time.Second, [][]string{{"route", "print"}})
	case "darwin":
		return commandResult(ctx, 5*time.Second, [][]string{{"netstat", "-rn"}})
	default:
		return commandResult(ctx, 5*time.Second, [][]string{{"ip", "route", "show"}, {"route", "-n"}})
	}
}

// Neighbors returns the ARP/neighbour table as raw output of the platform tool.
func (e *Engine) Neighbors(ctx context.Context) CommandOutput {
	switch runtime.GOOS {
	case "windows":
		return commandResult(ctx, 5*time.Second, [][]string{{"arp", "-a"}})
	case "darwin":
		return commandResult(ctx, 5*time.Second, [][]string{{"arp", "-an"}})
	default:
		return commandResult(ctx, 5*time.Second, [][]string{{"ip", "neigh", "show"}, {"arp", "-an"}})
	}
}

func parseResolvConf(raw string) DNSInfo {
	info := DNSInfo{Servers: []string{}, Search: []string{}, Raw: strings.TrimRight(raw, "\r\n")}
	seen := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "nameserver":
			if !seen[fields[1]] {
				seen[fields[1]] = true
				info.Servers = append(info.Servers, fields[1])
			}
		case "search", "domain":
			info.Search = append(info.Search, fields[1:]...)
		}
	}
	return info
}

// DNS returns resolver servers and search domains.
func (e *Engine) DNS(ctx context.Context) DNSInfo {
	if runtime.GOOS != "windows" {
		data, err := os.ReadFile("/etc/resolv.conf")
		if err == nil {
			info := parseResolvConf(string(data))
			info.Source = "/etc/resolv.conf"
			return info
		}
		return DNSInfo{Source: "/etc/resolv.conf", Servers: []string{}, Error: err.Error()}
	}
	raw, err := run(ctx, 5*time.Second, "ipconfig", "/all")
	info := DNSInfo{Source: "ipconfig /all", Servers: []string{}, Raw: raw}
	if err != nil {
		info.Error = err.Error()
		return info
	}
	// Parse "DNS Servers . . . . . . . . . . . : 1.1.1.1" blocks; localized
	// Windows versions may label this line differently, so fall back to any
	// line ending with an IP address after a "DNS" marker.
	info.Servers = parseIPConfigDNS(raw)
	if len(info.Servers) == 0 {
		info.Error = "DNS servers were not found in ipconfig output"
	}
	return info
}

func parseIPConfigDNS(raw string) []string {
	var out []string
	seen := map[string]bool{}
	inDNS := false
	ipRe := regexp.MustCompile(`^[0-9a-fA-F:.]+$`)
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		idx := strings.Index(lower, "dns")
		if idx >= 0 {
			// A labelled DNS line, possibly with the first server after ':'.
			if colon := strings.LastIndex(trimmed, ":"); colon >= 0 {
				rest := strings.TrimSpace(trimmed[colon+1:])
				if rest != "" && ipRe.MatchString(rest) && (strings.Contains(rest, ".") || strings.Contains(rest, ":")) {
					if !seen[rest] {
						seen[rest] = true
						out = append(out, rest)
					}
				}
			}
			inDNS = strings.Contains(trimmed, ":")
			continue
		}
		if inDNS {
			if trimmed == "" {
				inDNS = false
				continue
			}
			candidate := strings.TrimSpace(strings.Split(trimmed, "(")[0])
			if ipRe.MatchString(candidate) && (strings.Contains(candidate, ".") || strings.Contains(candidate, ":")) {
				if !seen[candidate] {
					seen[candidate] = true
					out = append(out, candidate)
				}
				continue
			}
			inDNS = false
		}
	}
	return out
}

// Ping sends ICMP echo requests through the system ping utility.
func (e *Engine) Ping(ctx context.Context, host string, count, timeoutSec int) PingResult {
	start := time.Now()
	host = strings.TrimSpace(host)
	if !hostPattern.MatchString(host) {
		return PingResult{Host: host, Error: "invalid host name or IP address", DurationMs: time.Since(start).Milliseconds()}
	}
	if count <= 0 {
		count = 3
	}
	if count > 10 {
		count = 10
	}
	if timeoutSec <= 0 {
		timeoutSec = defaultPingWait
	}
	if timeoutSec > 30 {
		timeoutSec = 30
	}
	var args []string
	var cmdName string
	if runtime.GOOS == "windows" {
		cmdName = "ping"
		args = []string{"-n", fmt.Sprint(count), "-w", fmt.Sprint(timeoutSec * 1000), host}
	} else {
		cmdName = "ping"
		args = []string{"-c", fmt.Sprint(count), "-W", fmt.Sprint(timeoutSec), host}
	}
	res := PingResult{Host: host, Command: cmdName + " " + strings.Join(args, " ")}
	total := time.Duration(count)*time.Duration(timeoutSec)*time.Second + 2*time.Second
	raw, err := run(ctx, total, cmdName, args...)
	res.Raw = raw
	res.DurationMs = time.Since(start).Milliseconds()
	if err != nil {
		if isNotFound(err) {
			res.Error = "command not found: ping"
		} else {
			res.Error = err.Error()
		}
		if raw == "" {
			res.Raw = ""
		}
		return res
	}
	res.OK = true
	return res
}

// ParseResolvConf is exported for diagnostics/tests.
func ParseResolvConf(raw string) DNSInfo { return parseResolvConf(raw) }
