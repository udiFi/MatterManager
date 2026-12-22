package devices

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

func testManager(t *testing.T, cfg *config.Config) (*Manager, *state.Store) {
	t.Helper()
	store := state.New()
	log := logging.New(logging.NewSink(logging.LevelError), "test")
	return NewManager(cfg, store, log), store
}

func TestPollJSONDevice(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != "secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"temperature":23.4,"humidity":41}`))
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:      "sensor1",
		URL:     srv.URL,
		Headers: map[string]string{"X-Token": "secret"},
		Sensors: []config.Sensor{
			{ID: "temp", Type: "temperature", Format: "json", Path: "temperature"},
			{ID: "hum", Type: "humidity", Format: "json", Path: "humidity"},
		},
	}}}
	m, store := testManager(t, cfg)
	if err := m.Poll("sensor1"); err != nil {
		t.Fatal(err)
	}
	if v, ok := store.Get("router.ext.sensor1.temp"); !ok || v != 23.4 {
		t.Errorf("temp topic: %v %v", v, ok)
	}
	if v, ok := store.Get("router.ext.sensor1.hum"); !ok || v != 41.0 {
		t.Errorf("hum topic: %v %v", v, ok)
	}
	st := m.Snapshot()["sensor1"]
	if st.LastError != "" || st.LastRun == 0 || len(st.Values) != 2 {
		t.Errorf("unexpected status: %+v", st)
	}
}

func TestPollHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:      "bad",
		URL:     srv.URL,
		Sensors: []config.Sensor{{ID: "v", Type: "number", Format: "json", Path: "v"}},
	}}}
	m, _ := testManager(t, cfg)
	if err := m.Poll("bad"); err == nil {
		t.Fatal("expected HTTP error")
	}
	if st := m.Snapshot()["bad"]; st.LastError == "" {
		t.Errorf("status should carry the error: %+v", st)
	}
}

func TestPollPartialSensorError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"a":1}`))
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:  "partial",
		URL: srv.URL,
		Sensors: []config.Sensor{
			{ID: "a", Type: "number", Format: "json", Path: "a"},
			{ID: "b", Type: "number", Format: "json", Path: "b"},
		},
	}}}
	m, store := testManager(t, cfg)
	if err := m.Poll("partial"); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Get("router.ext.partial.a"); !ok {
		t.Error("sensor a should be stored")
	}
	st := m.Snapshot()["partial"]
	if st.LastError == "" {
		t.Error("partial failure should be reported")
	}
}

func TestPollKeepsLastValuesOnError(t *testing.T) {
	failing := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failing {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`{"v":7}`))
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:      "keep",
		URL:     srv.URL,
		Sensors: []config.Sensor{{ID: "v", Type: "number", Format: "json", Path: "v"}},
	}}}
	m, _ := testManager(t, cfg)
	if err := m.Poll("keep"); err != nil {
		t.Fatal(err)
	}
	failing = true
	if err := m.Poll("keep"); err == nil {
		t.Fatal("expected error")
	}
	st := m.Snapshot()["keep"]
	if st.Values["v"] != 7.0 {
		t.Errorf("last good value should be kept, got %v", st.Values["v"])
	}
	if st.LastError == "" {
		t.Error("error should be recorded")
	}
}

func TestPollDisabledAndUnknown(t *testing.T) {
	disabled := false
	cfg := &config.Config{Devices: []config.Device{{
		ID:      "off",
		Enabled: &disabled,
		URL:     "http://127.0.0.1:1/",
		Sensors: []config.Sensor{{ID: "v", Type: "number", Format: "json", Path: "v"}},
	}}}
	m, _ := testManager(t, cfg)
	if err := m.Poll("off"); err == nil {
		t.Error("disabled device should not be polled")
	}
	if err := m.Poll("missing"); err == nil {
		t.Error("unknown device should fail")
	}
}

func TestPollControlReadback(t *testing.T) {
	power := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"temperature":21.5,"power":%d}`, power)
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:  "shelly",
		URL: srv.URL,
		Sensors: []config.Sensor{
			{ID: "temp", Type: "temperature", Format: "json", Path: "temperature"},
		},
		Controls: []config.Control{{
			ID: "relay0", Name: "Light", Type: "switch",
			Read: &config.Sensor{Format: "json", Path: "power"},
		}},
	}}}
	m, store := testManager(t, cfg)
	if err := m.Poll("shelly"); err != nil {
		t.Fatal(err)
	}
	if v, ok := store.Get("router.ext.shelly.relay0"); !ok || v != true {
		t.Fatalf("control topic after poll = %v (%v), want true", v, ok)
	}
	st := m.Snapshot()["shelly"]
	if st.LastError != "" {
		t.Fatalf("unexpected error: %s", st.LastError)
	}
	if st.Controls["relay0"] != true || st.ControlTopics["relay0"] != "router.ext.shelly.relay0" {
		t.Fatalf("unexpected control status: %+v", st)
	}

	power = 0
	if err := m.Poll("shelly"); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Get("router.ext.shelly.relay0"); v != false {
		t.Fatalf("control topic after second poll = %v, want false", v)
	}
	st = m.Snapshot()["shelly"]
	if st.Controls["relay0"] != false {
		t.Fatalf("control status after second poll = %v, want false", st.Controls["relay0"])
	}
}

func TestPollControlReadbackErrorKeepsLast(t *testing.T) {
	includePower := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if includePower {
			_, _ = w.Write([]byte(`{"POWER":"ON"}`))
			return
		}
		_, _ = w.Write([]byte(`{"other":1}`))
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:  "tasmota",
		URL: srv.URL,
		Controls: []config.Control{{
			ID: "relay0", Type: "switch",
			Read: &config.Sensor{Format: "json", Path: "POWER"},
			On:   &config.ControlCommand{URL: "/cm?cmnd=Power%20On"},
			Off:  &config.ControlCommand{URL: "/cm?cmnd=Power%20Off"},
		}},
	}}}
	m, store := testManager(t, cfg)
	if err := m.Poll("tasmota"); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Get("router.ext.tasmota.relay0"); v != true {
		t.Fatalf("string ON should be read as true, got %v", v)
	}

	includePower = false
	if err := m.Poll("tasmota"); err != nil {
		t.Fatal(err)
	}
	st := m.Snapshot()["tasmota"]
	if !strings.Contains(st.LastError, "control relay0") {
		t.Fatalf("readback error should be reported, got %q", st.LastError)
	}
	if st.Controls["relay0"] != true {
		t.Fatalf("last good control state should be preserved, got %v", st.Controls["relay0"])
	}
}

func TestSetControl(t *testing.T) {
	type seenReq struct {
		method, path, query, body string
		headers                   http.Header
	}
	var seen []seenReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen = append(seen, seenReq{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, body: string(body), headers: r.Header.Clone()})
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:         "shelly",
		URL:        srv.URL + "/status",
		TimeoutSec: 1,
		Headers:    map[string]string{"X-Device": "dev", "X-Override": "device"},
		Controls: []config.Control{{
			ID: "relay0", Name: "Light", Type: "switch",
			On: &config.ControlCommand{
				URL:     "/relay/0?turn={{value|onoff}}",
				Method:  "POST",
				Body:    `{"state":{{value}},"flag":"{{value|bool10}}"}`,
				Headers: map[string]string{"X-Action": "{{value|onoff}}", "X-Override": "on"},
			},
			Off: &config.ControlCommand{
				URL:     "/relay/0?turn={{value|onoff}}",
				Headers: map[string]string{"X-Action": "{{value|onoff}}"},
			},
		}},
	}}}
	m, store := testManager(t, cfg)
	if err := m.SetControl("shelly", "relay0", true); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatalf("expected 1 request, got %d", len(seen))
	}
	req := seen[0]
	if req.method != http.MethodPost || req.path != "/relay/0" || req.query != "turn=on" {
		t.Errorf("unexpected ON request: %+v", req)
	}
	if req.body != `{"state":true,"flag":"1"}` {
		t.Errorf("ON body = %q", req.body)
	}
	if req.headers.Get("X-Device") != "dev" || req.headers.Get("X-Override") != "on" || req.headers.Get("X-Action") != "on" {
		t.Errorf("unexpected ON headers: %v", req.headers)
	}
	if req.headers.Get("Content-Type") != "application/json" || req.headers.Get("User-Agent") != "router-matter" {
		t.Errorf("missing default headers: %v", req.headers)
	}
	if v, ok := store.Get("router.ext.shelly.relay0"); !ok || v != true {
		t.Errorf("store after ON = %v (%v), want true", v, ok)
	}
	st := m.Snapshot()["shelly"]
	if st.Controls["relay0"] != true || st.ControlTopics["relay0"] != "router.ext.shelly.relay0" {
		t.Errorf("status after ON: %+v", st)
	}

	if err := m.SetControl("shelly", "relay0", false); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(seen))
	}
	req = seen[1]
	if req.method != http.MethodGet || req.path != "/relay/0" || req.query != "turn=off" {
		t.Errorf("unexpected OFF request: %+v", req)
	}
	if req.body != "" {
		t.Errorf("GET OFF request should have no body, got %q", req.body)
	}
	if req.headers.Get("X-Action") != "off" || req.headers.Get("X-Override") != "device" {
		t.Errorf("unexpected OFF headers: %v", req.headers)
	}
	if v, _ := store.Get("router.ext.shelly.relay0"); v != false {
		t.Errorf("store after OFF = %v, want false", v)
	}
	if st = m.Snapshot()["shelly"]; st.Controls["relay0"] != false {
		t.Errorf("status after OFF = %v, want false", st.Controls["relay0"])
	}
}

func TestSetControlErrors(t *testing.T) {
	fail := false
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{{
		ID:  "dev",
		URL: srv.URL,
		Controls: []config.Control{
			{
				ID: "relay0", Type: "switch",
				On:  &config.ControlCommand{URL: "/on"},
				Off: &config.ControlCommand{URL: "/off"},
			},
			{
				ID: "noon", Type: "outlet",
				Off: &config.ControlCommand{URL: "/off"},
			},
		},
	}}}
	m, store := testManager(t, cfg)
	if err := m.SetControl("missing", "relay0", true); !errors.Is(err, ErrUnknownDevice) {
		t.Errorf("unknown device error = %v", err)
	}
	if err := m.SetControl("dev", "missing", true); !errors.Is(err, ErrUnknownControl) {
		t.Errorf("unknown control error = %v", err)
	}
	if err := m.SetControl("dev", "noon", true); !errors.Is(err, ErrCommandMissing) {
		t.Errorf("missing command error = %v", err)
	}
	if requests != 0 {
		t.Fatalf("no HTTP request expected for invalid targets, got %d", requests)
	}

	fail = true
	if err := m.SetControl("dev", "relay0", true); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("expected HTTP 500 error, got %v", err)
	}
	if v, ok := store.Get("router.ext.dev.relay0"); ok || v != nil {
		t.Errorf("failed write must not change state, got %v (%v)", v, ok)
	}
	st := m.Snapshot()["dev"]
	if !strings.Contains(st.LastError, "control relay0") {
		t.Errorf("status should carry control error, got %q", st.LastError)
	}
	if _, exists := st.Controls["relay0"]; exists {
		t.Errorf("failed write must not set optimistic state: %v", st.Controls)
	}

	fail = false
	if err := m.SetControl("dev", "relay0", true); err != nil {
		t.Fatal(err)
	}
	st = m.Snapshot()["dev"]
	if st.LastError != "" {
		t.Errorf("successful write should clear its own error, got %q", st.LastError)
	}
	if st.Controls["relay0"] != true {
		t.Errorf("optimistic state = %v, want true", st.Controls["relay0"])
	}
}

func TestControlBool(t *testing.T) {
	cases := []struct {
		in   any
		want bool
		ok   bool
	}{
		{true, true, true},
		{false, false, true},
		{1.0, true, true},
		{0.0, false, true},
		{"ON", true, true},
		{" off ", false, true},
		{"1", true, true},
		{"0", false, true},
		{"closed", false, true},
		{"unknown", false, false},
		{nil, false, false},
	}
	for _, tc := range cases {
		got, ok := controlBool(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("controlBool(%#v) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
