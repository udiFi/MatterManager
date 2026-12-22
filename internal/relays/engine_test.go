package relays

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/logging"
	"router-matter/internal/platform"
	"router-matter/internal/state"
)

func TestRelaysSetToggleAndGroups(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cfg := &config.Config{Devices: []config.Device{
		{ID: "dev1", URL: srv.URL, Controls: []config.Control{
			{ID: "r1", Type: "switch", On: &config.ControlCommand{URL: "/on1"}, Off: &config.ControlCommand{URL: "/off1"}},
			{ID: "r2", Type: "outlet", On: &config.ControlCommand{URL: "/on2"}, Off: &config.ControlCommand{URL: "/off2"}},
		}},
		{ID: "dev2", URL: srv.URL, Controls: []config.Control{
			{ID: "r1", Type: "switch", On: &config.ControlCommand{URL: "/on3"}, Off: &config.ControlCommand{URL: "/off3"}},
		}},
	}}
	store := state.New()
	log := logging.New(logging.NewSink(logging.LevelError), "test")
	dm := devices.NewManager(cfg, store, log)
	db, err := platform.Open(filepath.Join(t.TempDir(), "platform.json"))
	if err != nil {
		t.Fatal(err)
	}
	eng := New(cfg, store, dm, db, log)

	list := eng.List()
	if len(list) != 3 || list[0].Topic != "router.ext.dev1.r1" {
		t.Fatalf("unexpected relay list: %+v", list)
	}
	if err := eng.Set("dev1", "r1", true); err != nil {
		t.Fatal(err)
	}
	if v, _ := store.Get("router.ext.dev1.r1"); v != true {
		t.Fatalf("state after Set = %v", v)
	}
	next, err := eng.Toggle("dev1", "r1")
	if err != nil || next != false {
		t.Fatalf("toggle: next=%v err=%v", next, err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if err := eng.Set("dev1", "missing", true); err == nil {
		t.Fatal("expected unknown relay error")
	}

	group, err := eng.CreateGroup(platform.RelayGroup{ID: "all", Name: "All", Members: []platform.RelayGroupMember{
		{Device: "dev1", Control: "r1"}, {Device: "dev2", Control: "r1"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(eng.Groups()) != 1 || group.ID != "all" {
		t.Fatalf("groups = %+v", eng.Groups())
	}
	res, err := eng.SwitchGroup("all", nil)
	if err != nil {
		t.Fatal(err)
	}
	// First member is currently off after toggle -> group turns on.
	if !res.OK || !res.Value || len(res.Results) != 2 || !res.Results[1].OK {
		raw, _ := json.Marshal(res)
		t.Fatalf("group result: %s", raw)
	}
	if v, _ := store.Get("router.ext.dev2.r1"); v != true {
		t.Fatalf("dev2.r1 = %v", v)
	}

	on := false
	res, err = eng.SwitchGroup("all", &on)
	if err != nil || !res.OK || res.Value {
		t.Fatalf("switch off: %+v err=%v", res, err)
	}
	if err := eng.DeleteGroup("all"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SwitchGroup("all", nil); err == nil {
		t.Fatal("expected unknown group")
	}
}
