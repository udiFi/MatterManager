package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryConfigDefaultsAndBackwardCompatibility(t *testing.T) {
	cfg := Default()
	if !cfg.History.IsEnabled() || cfg.History.MaxSamples != 240 || cfg.History.RetainDays != 7 || cfg.History.MaxLogBytes != 2<<20 {
		t.Fatalf("unexpected history defaults: %+v", cfg.History)
	}

	// An old config file without the history section must keep persistence on.
	path := filepath.Join(t.TempDir(), "config.json")
	old := []byte(`{"logLevel":"info","web":{"enabled":true,"port":8787,"auth":{"mode":"token","token":"x"}}}`)
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.History.IsEnabled() || loaded.History.RetainDays != 7 || loaded.History.MaxSamples != 240 {
		t.Fatalf("history defaults missing after loading old config: %+v", loaded.History)
	}

	// Explicitly disabling persistence and unlimited retention must stick.
	custom := []byte(`{"history":{"enabled":false,"maxSamples":10,"retainDays":0},"web":{"port":8787,"auth":{"mode":"token","token":"x"}}}`)
	if err := os.WriteFile(path, custom, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.History.IsEnabled() || loaded.History.MaxSamples != 10 || loaded.History.RetainDays != 0 {
		t.Fatalf("explicit history settings lost: %+v", loaded.History)
	}

	// Validation bounds.
	bad := Default()
	bad.History.MaxSamples = -1
	bad.History.RetainDays = 100000
	bad.History.MaxLogBytes = 1 << 40
	errs, _ := Validate(bad)
	if len(errs) < 3 {
		t.Fatalf("expected 3 history validation errors, got %v", errs)
	}
}
