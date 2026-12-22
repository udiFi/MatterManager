package matter

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"router-matter/internal/config"
)

func TestResolvePath(t *testing.T) {
	root := t.TempDir()
	cfg := &config.Config{Path: filepath.Join(root, "config", "config.json")}

	cases := []struct {
		in   string
		want string
	}{
		// Relative paths are anchored at the config directory, not at the
		// process working directory.
		{"../matter-sidecar", filepath.Join(root, "matter-sidecar")},
		{"../data/matter", filepath.Join(root, "data", "matter")},
		{"./local", filepath.Join(root, "config", "local")},
		// Absolute paths are cleaned but kept as they are.
		{filepath.Join(root, "abs", "x"), filepath.Join(root, "abs", "x")},
	}
	for _, c := range cases {
		if got := resolvePath(cfg, c.in); got != c.want {
			t.Errorf("resolvePath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if got := resolvePath(cfg, ""); got != "" {
		t.Errorf("resolvePath(\"\") = %q, want empty", got)
	}
}

func TestRunOnceReportsMissingDependencies(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte("// sidecar"), 0o600); err != nil {
		t.Fatal(err)
	}
	node, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Path = filepath.Join(t.TempDir(), "config.json")
	cfg.Matter.SidecarDir = dir
	cfg.Matter.NodeBin = node

	err = New(cfg, nil, nil).runOnce(context.Background(), 1)
	if !errors.Is(err, errPrereq) {
		t.Fatalf("runOnce error = %v, want errPrereq", err)
	}
	if !strings.Contains(err.Error(), "npm install --omit=dev") {
		t.Fatalf("error does not explain how to install deps: %v", err)
	}
}

func TestSidecarSignatureIgnoresExposedEntities(t *testing.T) {
	base := config.Default()
	base.Path = filepath.Join(t.TempDir(), "config.json")
	base.Web.Auth.Token = "token-1"
	sig := sidecarSignature(base)

	withEntities := config.Default()
	withEntities.Path = base.Path
	withEntities.Web.Auth.Token = base.Web.Auth.Token
	withEntities.Endpoints = []config.Endpoint{
		{ID: "ep1", Type: "switch", Name: "EP", Topic: "router.ext.dev.relay"},
		{ID: "ep2", Type: "sensor", Name: "Temp", Topic: "router.ext.dev.temp"},
	}
	withEntities.Buttons = []config.Button{{ID: "btn", Name: "Reboot", Action: "reboot"}}
	withEntities.Devices = []config.Device{{
		ID: "dev", URL: "http://127.0.0.1/", Sensors: []config.Sensor{{ID: "temp", Format: "json", Path: "t"}},
	}}
	if got := sidecarSignature(withEntities); got != sig {
		t.Fatalf("endpoints/buttons/devices changed the sidecar signature:\n%s\n%s", sig, got)
	}

	changes := map[string]func(*config.Config){
		"port":          func(c *config.Config) { c.Matter.Port = c.Matter.Port + 1 },
		"controlPort":   func(c *config.Config) { c.Matter.ControlPort = c.Matter.ControlPort + 1 },
		"deviceName":    func(c *config.Config) { c.Matter.DeviceName = "Other" },
		"vendorId":      func(c *config.Config) { c.Matter.VendorID = c.Matter.VendorID + 1 },
		"productId":     func(c *config.Config) { c.Matter.ProductID = c.Matter.ProductID + 1 },
		"passcode":      func(c *config.Config) { c.Matter.Passcode = c.Matter.Passcode + 1 },
		"discriminator": func(c *config.Config) { c.Matter.Discriminator = c.Matter.Discriminator + 1 },
		"storagePath":   func(c *config.Config) { c.Matter.StoragePath = "../other-storage" },
		"sidecarDir":    func(c *config.Config) { c.Matter.SidecarDir = "../other-sidecar" },
		"token":         func(c *config.Config) { c.Web.Auth.Token = "token-2" },
	}
	for name, mutate := range changes {
		c := config.Default()
		c.Path = base.Path
		c.Web.Auth.Token = base.Web.Auth.Token
		mutate(c)
		if sidecarSignature(c) == sig {
			t.Errorf("%s did not change the sidecar signature", name)
		}
	}
}

func TestControlProxy(t *testing.T) {
	var mu sync.Mutex
	var gotMethod, gotPath, gotContentType string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotMethod, gotPath, gotContentType = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		gotBody = nil
		_ = json.Unmarshal(data, &gotBody)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/controller/nodes":
			_, _ = w.Write([]byte(`{"nodes":[{"nodeId":"1"}]}`))
		case "/controller/discover":
			_, _ = w.Write([]byte(`{"nodes":[]}`))
		case "/controller/commission":
			if gotBody["pairingCode"] == "busy" {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"error":"controller busy"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"nodeId":"2"}`))
		case "/controller/decommission":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":"unreachable","node":"2"}`))
		case "/badjson":
			_, _ = w.Write([]byte(`not json`))
		case "/slow":
			<-r.Context().Done()
		}
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(parsed.Port())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Path = filepath.Join(t.TempDir(), "config.json")
	cfg.Matter.ControlPort = port
	m := New(cfg, nil, nil)

	// Not running yet: every proxy call reports ErrNotRunning.
	if _, _, err := m.ControllerNodes(context.Background()); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("ControllerNodes while stopped = %v, want ErrNotRunning", err)
	}
	if _, _, err := m.Control(context.Background(), http.MethodGet, "../escape", nil); err == nil {
		t.Fatal("invalid control path was accepted")
	}
	if _, _, err := m.Control(context.Background(), http.MethodGet, "no-slash", nil); err == nil {
		t.Fatal("control path without leading slash was accepted")
	}

	// Simulate a running sidecar (package-internal state).
	m.mu.Lock()
	m.running = true
	m.mu.Unlock()

	status, body, err := m.ControllerNodes(context.Background())
	if err != nil || status != http.StatusOK {
		t.Fatalf("ControllerNodes = %d, %v", status, err)
	}
	nodes, _ := body["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("ControllerNodes body = %v", body)
	}
	mu.Lock()
	if gotMethod != "GET" || gotPath != "/controller/nodes" || gotContentType != "" {
		t.Fatalf("nodes request = %s %s ct=%q", gotMethod, gotPath, gotContentType)
	}
	mu.Unlock()

	status, body, err = m.ControllerDiscover(context.Background(), map[string]any{"timeoutMs": 1000})
	if err != nil || status != http.StatusOK {
		t.Fatalf("ControllerDiscover = %d, %v", status, err)
	}
	mu.Lock()
	if gotMethod != "POST" || gotPath != "/controller/discover" || gotContentType != "application/json" {
		t.Fatalf("discover request = %s %s ct=%q", gotMethod, gotPath, gotContentType)
	}
	if gotBody["timeoutMs"] != float64(1000) {
		t.Fatalf("discover body = %v", gotBody)
	}
	mu.Unlock()

	status, body, err = m.ControllerCommission(context.Background(), map[string]any{"pairingCode": "busy"})
	if err != nil {
		t.Fatalf("busy commission returned transport error: %v", err)
	}
	if status != http.StatusConflict || body["error"] != "controller busy" {
		t.Fatalf("busy commission = %d %v", status, body)
	}
	status, body, err = m.ControllerCommission(context.Background(), map[string]any{"pairingCode": "ok"})
	if err != nil || status != http.StatusCreated || body["nodeId"] != "2" {
		t.Fatalf("commission = %d %v %v", status, body, err)
	}

	status, body, err = m.ControllerDecommission(context.Background(), map[string]any{"nodeId": "2", "force": true})
	if err != nil || status != http.StatusBadGateway || body["node"] != "2" {
		t.Fatalf("decommission = %d %v %v", status, body, err)
	}

	status, body, err = m.Control(context.Background(), http.MethodGet, "/badjson", nil)
	if err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("bad JSON response err = %v (status %d, body %v)", err, status, body)
	}

	// Context deadline is honoured because the control client has no fixed timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if _, _, err := m.Control(ctx, http.MethodGet, "/slow", nil); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("slow control call err = %v, want timeout", err)
	}

	// A port with no listener yields a transport error.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	m.mu.Lock()
	cfg.Matter.ControlPort = closedPort
	m.mu.Unlock()
	if _, _, err := m.Control(context.Background(), http.MethodGet, "/controller/nodes", nil); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("unreachable control call err = %v", err)
	}
}
