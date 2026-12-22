package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"router-matter/internal/actions"
	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

func testManager(t *testing.T, cfg *config.Config, store *state.Store) *devices.Manager {
	t.Helper()
	log := logging.New(logging.NewSink(logging.LevelError), "test")
	return devices.NewManager(cfg, store, log)
}

func controlConfig(deviceURL string) *config.Config {
	cfg := config.Default()
	cfg.Devices = []config.Device{{
		ID:  "shelly",
		URL: deviceURL,
		Controls: []config.Control{{
			ID: "relay0", Name: "Garage light", Type: "switch",
			On:  &config.ControlCommand{URL: "/relay/0?turn={{value|onoff}}", Method: "POST"},
			Off: &config.ControlCommand{URL: "/relay/0?turn=off"},
		}},
	}}
	return cfg
}

func doDeviceControl(s *Server, id, control, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/devices/"+id+"/controls/"+control, strings.NewReader(body))
	req.SetPathValue("id", id)
	req.SetPathValue("control", control)
	rec := httptest.NewRecorder()
	s.handleDeviceControl(rec, req)
	return rec
}

func TestHandleDeviceControl(t *testing.T) {
	fail := false
	var requests []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	cfg := controlConfig(target.URL + "/status")
	store := state.New()
	dm := testManager(t, cfg, store)
	s := New(Options{Config: cfg, Store: store, Devices: dm})

	rec := doDeviceControl(s, "shelly", "relay0", `{"value":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("ON status = %d, body %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != true || out["value"] != true {
		t.Fatalf("unexpected ON response: %s", rec.Body.String())
	}
	if len(requests) != 1 || requests[0] != "POST /relay/0?turn=on" {
		t.Fatalf("unexpected upstream requests: %v", requests)
	}
	if v, ok := store.Get("router.ext.shelly.relay0"); !ok || v != true {
		t.Fatalf("store after ON = %v (%v), want true", v, ok)
	}
	status, _ := out["status"].(map[string]any)
	controls, _ := status["controls"].(map[string]any)
	if controls["relay0"] != true {
		t.Fatalf("response status missing optimistic control state: %v", out["status"])
	}

	rec = doDeviceControl(s, "shelly", "relay0", `{"value":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("OFF status = %d, body %s", rec.Code, rec.Body.String())
	}
	if len(requests) != 2 || requests[1] != "GET /relay/0?turn=off" {
		t.Fatalf("unexpected upstream requests: %v", requests)
	}
	if v, _ := store.Get("router.ext.shelly.relay0"); v != false {
		t.Fatalf("store after OFF = %v, want false", v)
	}

	if rec = doDeviceControl(s, "shelly", "relay0", `{"value":"maybe"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("invalid value status = %d, want 400", rec.Code)
	}
	if rec = doDeviceControl(s, "shelly", "missing", `{"value":true}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown control status = %d, want 404", rec.Code)
	}
	if rec = doDeviceControl(s, "missing", "relay0", `{"value":true}`); rec.Code != http.StatusNotFound {
		t.Errorf("unknown device status = %d, want 404", rec.Code)
	}

	fail = true
	rec = doDeviceControl(s, "shelly", "relay0", `{"value":true}`)
	if rec.Code != http.StatusBadGateway {
		t.Errorf("upstream failure status = %d, want 502", rec.Code)
	}
	if v, _ := store.Get("router.ext.shelly.relay0"); v != false {
		t.Errorf("failed command changed state to %v", v)
	}
}

func postBridgeCommand(s *Server, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/bridge/command", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleBridgeCommand(rec, req)
	return rec
}

func TestBridgeCommandDeviceControl(t *testing.T) {
	fail := false
	var requests []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	cfg := controlConfig(target.URL + "/status")
	cfg.Endpoints = append(cfg.Endpoints, config.Endpoint{
		ID: "garage_light", Type: "switch", Name: "Garage light",
		Topic: "router.ext.shelly.relay0",
		Write: &config.WriteRef{Device: "shelly", Control: "relay0"},
	})
	store := state.New()
	dm := testManager(t, cfg, store)
	s := New(Options{Config: cfg, Store: store, Devices: dm})

	cases := []struct {
		body string
		want bool
		req  string
	}{
		{`{"endpointId":"garage_light","command":"set","value":true}`, true, "POST /relay/0?turn=on"},
		{`{"endpointId":"garage_light","command":"toggle"}`, false, "GET /relay/0?turn=off"},
		{`{"endpointId":"garage_light","command":"on"}`, true, "POST /relay/0?turn=on"},
		{`{"endpointId":"garage_light","command":"off"}`, false, "GET /relay/0?turn=off"},
	}
	for i, tc := range cases {
		rec := postBridgeCommand(s, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("case %d: status = %d, body %s", i, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["ok"] != true || out["value"] != tc.want {
			t.Fatalf("case %d: unexpected response %s", i, rec.Body.String())
		}
		if len(requests) != i+1 || requests[i] != tc.req {
			t.Fatalf("case %d: requests = %v, want last %q", i, requests, tc.req)
		}
		if v, _ := store.Get("router.ext.shelly.relay0"); v != tc.want {
			t.Fatalf("case %d: store = %v, want %v", i, v, tc.want)
		}
	}

	fail = true
	rec := postBridgeCommand(s, `{"endpointId":"garage_light","command":"set","value":true}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("failed bridge command status = %d, body %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["ok"] != false || out["error"] == nil {
		t.Fatalf("failed bridge command response: %s", rec.Body.String())
	}
	if v, _ := store.Get("router.ext.shelly.relay0"); v != false {
		t.Fatalf("failed bridge command must keep state, got %v", v)
	}
}

func TestBridgeCommandActionStillWorks(t *testing.T) {
	var got string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()

	cfg := config.Default()
	cfg.Actions["guest_wifi"] = &config.Action{Type: "http", Method: "GET", URL: target.URL + "/guest?value={{value}}"}
	cfg.Endpoints = append(cfg.Endpoints, config.Endpoint{
		ID: "guest_switch", Type: "switch", Name: "Guest", Topic: "router.wifi.guest_enabled",
		Write: &config.WriteRef{Action: "guest_wifi"},
	})
	store := state.New()
	log := logging.New(logging.NewSink(logging.LevelError), "test")
	s := New(Options{Config: cfg, Store: store, Actions: actions.New(cfg, store, log)})

	rec := postBridgeCommand(s, `{"endpointId":"guest_switch","command":"set","value":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	if got != "/guest?value=true" {
		t.Errorf("action request = %q", got)
	}
	if v, _ := store.Get("router.wifi.guest_enabled"); v != true {
		t.Errorf("action branch should write endpoint topic, got %v", v)
	}
}

func TestBridgeConfigDeviceWrite(t *testing.T) {
	cfg := controlConfig("http://192.168.1.70/status")
	cfg.Endpoints = append(cfg.Endpoints, config.Endpoint{
		ID: "garage_light", Type: "switch", Name: "Garage light",
		Topic: "router.ext.shelly.relay0",
		Write: &config.WriteRef{Device: "shelly", Control: "relay0"},
	})
	s := New(Options{Config: cfg, Store: state.New()})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/bridge/config", nil)
	s.handleBridgeConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var out struct {
		Endpoints []map[string]any `json:"endpoints"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	for _, ep := range out.Endpoints {
		if ep["id"] != "garage_light" {
			continue
		}
		if ep["writable"] != true || ep["device"] != "shelly" || ep["control"] != "relay0" {
			t.Fatalf("unexpected bridge endpoint: %v", ep)
		}
		if _, ok := ep["action"]; ok {
			t.Errorf("device-backed endpoint should not advertise an action: %v", ep)
		}
		return
	}
	t.Fatal("garage_light endpoint not found in bridge config")
}

func TestParseOnOff(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want bool
		ok   bool
	}{
		{true, true, true},
		{false, false, true},
		{float64(1), true, true},
		{float64(0), false, true},
		{float64(2), false, false},
		{"on", true, true},
		{" OFF ", false, true},
		{"maybe", false, false},
	} {
		got, ok := parseOnOff(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("parseOnOff(%#v) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
