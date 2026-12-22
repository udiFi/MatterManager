package sensors

import (
	"strings"
	"testing"

	"router-matter/internal/config"
	"router-matter/internal/state"
)

func TestSensorsListAndPatch(t *testing.T) {
	cfg := config.Default()
	cfg.Endpoints = nil
	cfg.Buttons = nil
	cfg.Filters = nil
	cfg.Actions = map[string]*config.Action{}
	cfg.Devices = []config.Device{{
		ID: "d1", Name: "Sensor", URL: "http://127.0.0.1:1/x",
		Sensors: []config.Sensor{
			{ID: "temp", Name: "Temp", Type: "temperature", Format: "json", Path: "t", Unit: "celsius", Scale: 1, Offset: 0, Fraction: 1},
		},
	}}
	store := state.New()
	store.Set("router.ext.d1.temp", 21.5, "test")
	eng := New(store, func() *config.Config { return cfg })
	list := eng.List()
	if len(list) != 1 || list[0].Device != "d1" || !list[0].Known || list[0].Value != 21.5 {
		t.Fatalf("list = %+v", list)
	}

	scale, offset, min, max, frac := 0.1, -2.0, -10.0, 50.0, 2
	unit := "fahrenheit"
	next, err := eng.ApplyPatch(cfg, "d1", "temp", Patch{Scale: &scale, Offset: &offset, Min: &min, Max: &max, FractionDigits: &frac, Unit: &unit})
	if err != nil {
		t.Fatal(err)
	}
	sn := next.Devices[0].Sensors[0]
	if sn.Scale != 0.1 || sn.Offset != -2 || sn.Fraction != 2 || sn.Unit != "fahrenheit" || *sn.Min != -10 || *sn.Max != 50 {
		t.Fatalf("patched sensor = %+v", sn)
	}
	if cfg.Devices[0].Sensors[0].Scale != 1 {
		t.Fatalf("original config mutated: %+v", cfg.Devices[0].Sensors[0])
	}
	if next.Path != cfg.Path {
		t.Fatalf("path lost: %q", next.Path)
	}

	badMax := -100.0
	if _, err := eng.ApplyPatch(next, "d1", "temp", Patch{Max: &badMax}); err == nil || !strings.Contains(err.Error(), "min") {
		t.Fatalf("expected min/max validation error, got %v", err)
	}
	if _, err := eng.ApplyPatch(cfg, "d1", "nope", Patch{Scale: &scale}); err == nil {
		t.Fatal("expected unknown sensor error")
	}
	if _, err := eng.ApplyPatch(cfg, "nope", "temp", Patch{Scale: &scale}); err == nil {
		t.Fatal("expected unknown device error")
	}
	badFrac := 9
	if _, err := eng.ApplyPatch(cfg, "d1", "temp", Patch{FractionDigits: &badFrac}); err == nil {
		t.Fatal("expected fractionDigits error")
	}
}
