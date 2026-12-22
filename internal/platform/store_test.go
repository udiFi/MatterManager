package platform

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"router-matter/internal/config"
)

func TestStorePersistsAndRecovers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "platform.json")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(d *Data) error {
		d.Rooms = append(d.Rooms, Room{ID: "kitchen", Name: "Kitchen"})
		d.DeviceMeta["dev1"] = DeviceMeta{RoomID: "kitchen", Tags: []string{"test"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Fatalf("expected backup file: %v", err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	snap := again.Snapshot()
	if len(snap.Rooms) != 1 || snap.Rooms[0].ID != "kitchen" {
		t.Fatalf("unexpected rooms: %+v", snap.Rooms)
	}
	if snap.DeviceMeta["dev1"].RoomID != "kitchen" {
		t.Fatalf("unexpected meta: %+v", snap.DeviceMeta)
	}

	// Failed update leaves both disk and memory intact.
	if err := again.Update(func(d *Data) error {
		d.Rooms = nil
		return os.ErrInvalid
	}); err == nil {
		t.Fatal("expected update error")
	}
	if got := again.Snapshot().Rooms; len(got) != 1 {
		t.Fatalf("failed update mutated state: %+v", got)
	}

	// Corrupt the main file; Open must restore from the .bak.
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered.Warnings()) == 0 {
		t.Fatal("expected recovery warning")
	}
	if len(recovered.Snapshot().Rooms) != 1 {
		t.Fatalf("backup was not restored: %+v", recovered.Snapshot())
	}
}

func TestSecurityJournalBounded(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "platform.json"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxSecurityEvents+10; i++ {
		if err := st.AppendSecurityEvent(SecurityEvent{Kind: "test", OK: true, Detail: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(st.Snapshot().SecurityLog); got != MaxSecurityEvents {
		t.Fatalf("journal length = %d, want %d", got, MaxSecurityEvents)
	}
}

func TestReloadPicksUpExternalChangesAndRepairsMain(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "platform.json")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(func(d *Data) error {
		d.Rooms = append(d.Rooms, Room{ID: "one", Name: "One"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate a backup restore: another valid document replaces the main file.
	restored := Data{Version: CurrentVersion, Rooms: []Room{{ID: "restored", Name: "Restored"}}}
	raw, err := json.MarshalIndent(restored, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	snap := st.Snapshot()
	if len(snap.Rooms) != 1 || snap.Rooms[0].ID != "restored" {
		t.Fatalf("Reload did not pick up the new document: %+v", snap.Rooms)
	}
	// The old document stays available through the backup file.
	if len(st.Warnings()) != 0 {
		t.Fatalf("unexpected warnings after clean reload: %v", st.Warnings())
	}

	// A damaged main file falls back to .bak (which still holds "one") and
	// rewrites the main file so the next start is clean.
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err != nil {
		t.Fatalf("Reload with damaged main: %v", err)
	}
	snap = st.Snapshot()
	if len(snap.Rooms) != 1 || snap.Rooms[0].ID != "one" {
		t.Fatalf("Reload did not fall back to .bak: %+v", snap.Rooms)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after repair: %v", err)
	}
	if len(reopened.Warnings()) != 0 {
		t.Fatalf("main file was not repaired: %v", reopened.Warnings())
	}
	if got := reopened.Snapshot().Rooms; len(got) != 1 || got[0].ID != "one" {
		t.Fatalf("repaired file contents = %+v", got)
	}

	// A missing main file is an error rather than silent data loss.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := st.Reload(); err == nil {
		t.Fatal("expected an error when the main file is missing")
	}
}

func TestBuiltinTemplatesAreValidDevices(t *testing.T) {
	for _, tpl := range BuiltinTemplates() {
		dev := tpl.Definition
		dev.ID = "tpl_" + tpl.ID[len("builtin-"):]
		// Ensure at least one unique key per template.
		cfg := config.Default()
		cfg.Devices = []config.Device{dev}
		cfg.Endpoints = nil
		cfg.Buttons = nil
		cfg.Filters = nil
		raw, _ := json.Marshal(cfg)
		var parsed config.Config
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("%s: %v", tpl.ID, err)
		}
		if errs, _ := config.Validate(&parsed); len(errs) > 0 {
			t.Errorf("%s invalid: %v", tpl.ID, errs)
		}
	}
}
