package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateDevices(t *testing.T) {
	cfg := Default()
	cfg.Devices = []Device{{
		ID:          "sensor1",
		URL:         "http://192.168.1.50/api",
		Method:      "GET",
		IntervalSec: 30,
		Sensors: []Sensor{
			{ID: "temp", Type: "temperature", Format: "json", Path: "data.t"},
			{ID: "hum", Type: "humidity", Format: "text", Line: 2, Delimiter: "tab", Index: 1},
		},
	}}
	errs, warnings := Validate(cfg)
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(warnings) > 1 || (len(warnings) == 1 && !strings.Contains(warnings[0], "password")) {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestValidateDeviceErrors(t *testing.T) {
	cfg := Default()
	cfg.Devices = []Device{
		{
			ID:          "bad",
			URL:         "ftp://example.com",
			Method:      "PUT",
			IntervalSec: 2,
			Sensors: []Sensor{
				{ID: "a", Type: "nonsense", Format: "json", Path: ""},
				{ID: "a", Type: "number", Format: "text"},
				{ID: "b", Type: "number", Format: "text", Delimiter: "tab", Index: -1, Regex: "("},
			},
		},
		{
			ID:      "bad",
			URL:     "http://example.com",
			Sensors: []Sensor{{ID: "x", Type: "number", Format: "json", Path: "v", Topic: "router.ext.bad.a"}},
		},
	}
	errs, _ := Validate(cfg)
	joined := strings.Join(errs, "\n")
	for _, want := range []string{
		"devices.bad.url",
		"devices.bad.method",
		"devices.bad.intervalSec",
		"duplicate id",
		"must be one of",
		"duplicate sensor id",
		"regex",
		"topic",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing error %q in:\n%s", want, joined)
		}
	}
}

func TestSensorTopicFor(t *testing.T) {
	sn := &Sensor{ID: "temp"}
	if got := sn.TopicFor("dev"); got != "router.ext.dev.temp" {
		t.Errorf("default topic: %s", got)
	}
	sn.Topic = "custom.topic"
	if got := sn.TopicFor("dev"); got != "custom.topic" {
		t.Errorf("explicit topic: %s", got)
	}
}

func TestControlTopicFor(t *testing.T) {
	ctrl := &Control{ID: "relay0"}
	if got := ctrl.TopicFor("dev"); got != "router.ext.dev.relay0" {
		t.Errorf("default topic: %s", got)
	}
	ctrl.Topic = "custom.relay"
	if got := ctrl.TopicFor("dev"); got != "custom.relay" {
		t.Errorf("explicit topic: %s", got)
	}
}

func TestValidateDeviceControls(t *testing.T) {
	cfg := Default()
	cfg.Devices = []Device{{
		ID:  "relay",
		URL: "http://192.168.1.70/status",
		Controls: []Control{{
			ID:   "relay0",
			Name: "Light",
			Type: "switch",
			Read: &Sensor{Format: "json", Path: "relays.0.ison"},
			On: &ControlCommand{
				URL:    "/relay/0?turn={{value|onoff}}",
				Method: "POST",
				Body:   `{"on":{{value}}}`,
			},
			Off: &ControlCommand{
				URL:     "/relay/0?turn={{value|onoff}}",
				Headers: map[string]string{"X-Action": "{{value|onoff}}"},
			},
		}},
	}}
	cfg.Endpoints = append(cfg.Endpoints, Endpoint{
		ID: "garage_light", Type: "switch", Name: "Garage light",
		Topic: "router.ext.relay.relay0",
		Write: &WriteRef{Device: "relay", Control: "relay0"},
	})
	errs, warnings := Validate(cfg)
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if len(warnings) > 1 || (len(warnings) == 1 && !strings.Contains(warnings[0], "password")) {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestValidateControlErrors(t *testing.T) {
	cfg := Default()
	cfg.Devices = []Device{{
		ID:  "hub",
		URL: "http://192.168.1.70/api",
		Sensors: []Sensor{
			{ID: "power", Type: "number", Format: "json", Path: "p"},
		},
		Controls: []Control{
			{
				ID:   "power",
				Type: "dimmer",
				Read: &Sensor{Format: "json", Path: ""},
				On: &ControlCommand{
					URL:     "relay/0",
					Method:  "PUT",
					Body:    "x",
					Headers: map[string]string{"Bad Header": "x"},
				},
				Off: &ControlCommand{URL: "ftp://host/off"},
			},
			{
				ID: "relay2", Type: "outlet", Topic: "router.ext.hub.power",
				On:  &ControlCommand{URL: "/on", Method: "GET", Body: "x"},
				Off: &ControlCommand{URL: "/off?x={{value|onoff}}"},
			},
			{
				ID: "relay2", Type: "switch",
				On: &ControlCommand{URL: "/on"},
			},
			{
				ID: "relay3", Type: "switch",
				On: &ControlCommand{URL: "/on"},
			},
			{
				ID: "relay4", Type: "switch",
				On:  &ControlCommand{URL: "{{value}}"},
				Off: &ControlCommand{URL: "/off"},
			},
		},
	}}
	cfg.Endpoints = append(cfg.Endpoints,
		Endpoint{ID: "ep_missing_ctrl", Type: "switch", Topic: "router.ext.hub.missing", Write: &WriteRef{Device: "hub", Control: "missing"}},
		Endpoint{ID: "ep_wrong_topic", Type: "switch", Topic: "router.ext.hub.wrong", Write: &WriteRef{Device: "hub", Control: "relay3"}},
		Endpoint{ID: "ep_mixed", Type: "switch", Topic: "router.ext.hub.relay3", Write: &WriteRef{Action: "reboot", Device: "hub", Control: "relay3"}},
		Endpoint{ID: "ep_half", Type: "outlet", Topic: "router.ext.hub.half", Write: &WriteRef{Device: "hub"}},
		Endpoint{ID: "ep_missing_dev", Type: "outlet", Topic: "router.ext.hub.none", Write: &WriteRef{Device: "nope", Control: "relay3"}},
		Endpoint{ID: "ep_empty", Type: "switch", Topic: "router.ext.hub.empty", Write: &WriteRef{}},
	)
	errs, _ := Validate(cfg)
	joined := strings.Join(errs, "\n")
	for _, want := range []string{
		"devices.hub.controls.power: id conflicts with sensor id",
		"devices.hub.controls.power.type: must be one of",
		"devices.hub.controls.power.read.path: required",
		"devices.hub.controls.power.on.url:",
		"devices.hub.controls.power.on.method: must be GET or POST",
		"devices.hub.controls.power.on.body: only allowed with method POST",
		"devices.hub.controls.power.on.headers: invalid header name",
		"devices.hub.controls.power.off.url:",
		"devices.hub.controls.relay2.topic:",
		"duplicate control id",
		"devices.hub.controls.relay2.off: required",
		"devices.hub.controls.relay4.on.url:",
		"endpoints.ep_missing_ctrl.write.control: unknown control",
		"endpoints.ep_wrong_topic.topic: must match control topic",
		"endpoints.ep_mixed.write: use either action or device+control",
		"endpoints.ep_half.write: both device and control are required",
		"endpoints.ep_missing_dev.write.device: unknown device",
		"endpoints.ep_empty.write: action or device+control required",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing error %q in:\n%s", want, joined)
		}
	}
}

func TestControlCommandTemplatesAndURLs(t *testing.T) {
	cases := []struct {
		value bool
		want  string
	}{
		{true, "on 1 true"},
		{false, "off 0 false"},
	}
	for _, tc := range cases {
		got := ExpandControlTemplate("{{value|onoff}} {{ value | bool10 }} {{value}}", tc.value)
		if got != tc.want {
			t.Errorf("template(%v) = %q, want %q", tc.value, got, tc.want)
		}
	}
	cmd := &ControlCommand{URL: "/relay/0?turn={{value|onoff}}"}
	got, err := cmd.URLFor("http://192.168.1.70/status?x=1", true)
	if err != nil {
		t.Fatal(err)
	}
	if want := "http://192.168.1.70/relay/0?turn=on"; got != want {
		t.Errorf("relative URL = %q, want %q", got, want)
	}
	cmd = &ControlCommand{URL: "https://example.com/switch/{{value|bool10}}"}
	got, err = cmd.URLFor("http://192.168.1.70/status", false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://example.com/switch/0"; got != want {
		t.Errorf("absolute URL = %q, want %q", got, want)
	}
	for _, bad := range []string{"", "relay/0", "ftp://example.com/on", "//example.com/on"} {
		if _, err := (&ControlCommand{URL: bad}).URLFor("http://192.168.1.70/status", true); err == nil {
			t.Errorf("URL %q should be rejected", bad)
		}
	}
}

func TestWriteRefUnmarshalDeviceControl(t *testing.T) {
	var w WriteRef
	if err := json.Unmarshal([]byte(`{"device":"shelly","control":"relay0"}`), &w); err != nil {
		t.Fatal(err)
	}
	if w.Device != "shelly" || w.Control != "relay0" || w.Action != "" {
		t.Fatalf("unexpected write ref: %+v", w)
	}
	var legacy WriteRef
	if err := json.Unmarshal([]byte(`"reboot"`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Action != "reboot" {
		t.Fatalf("legacy string write ref: %+v", legacy)
	}
}
