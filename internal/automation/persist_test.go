package automation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/platform"
)

func addAutomation(t *testing.T, db *platform.Store, a platform.Automation) {
	t.Helper()
	if err := db.Update(func(d *platform.Data) error {
		d.Automations = append(d.Automations, a)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRunsPersistAcrossRestart(t *testing.T) {
	store, runner, db, cfg, log := testEnv(t)
	addAutomation(t, db, platform.Automation{
		ID:       "a1",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{{Type: "schedule", EverySec: 3600}},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "persist.x", Value: 1}}},
	})
	cfgFn := func() *config.Config { return cfg }

	eng1 := New(store, runner, db, cfgFn, log)
	first, err := eng1.RunNow("a1")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != "run-1" {
		t.Fatalf("first run id = %q", first.ID)
	}

	eng2 := New(store, runner, db, cfgFn, log)
	runs := eng2.Runs(10)
	if len(runs) != 1 || runs[0].ID != first.ID || runs[0].AutomationID != "a1" || runs[0].Trigger != "manual" || len(runs[0].Steps) != 1 {
		t.Fatalf("persisted runs = %+v", runs)
	}
	second, err := eng2.RunNow("a1")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != "run-2" {
		t.Fatalf("sequence did not continue after restart: %q", second.ID)
	}

	eng3 := New(store, runner, db, cfgFn, log)
	runs = eng3.Runs(10)
	if len(runs) != 2 || runs[0].ID != "run-2" || runs[1].ID != "run-1" {
		t.Fatalf("runs after second restart = %+v", runs)
	}
}

func TestRunLogTrimsOnLoad(t *testing.T) {
	store, runner, db, cfg, log := testEnv(t)
	path := filepath.Join(filepath.Dir(db.Path()), runsFileName)
	var buf bytes.Buffer
	for i := 1; i <= maxRuns+5; i++ {
		line, err := json.Marshal(RunRecord{ID: fmt.Sprintf("run-%d", i), AutomationID: "a", Trigger: "manual", OK: true, TS: int64(i)})
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	eng := New(store, runner, db, func() *config.Config { return cfg }, log)
	runs := eng.Runs(0)
	if len(runs) != maxRuns || runs[0].ID != fmt.Sprintf("run-%d", maxRuns+5) || runs[len(runs)-1].ID != "run-6" {
		t.Fatalf("trimmed runs: len=%d first=%s last=%s", len(runs), runs[0].ID, runs[len(runs)-1].ID)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := countNewlines(raw); got != maxRuns {
		t.Fatalf("run log lines = %d, want %d", got, maxRuns)
	}
}

func countNewlines(b []byte) int {
	n := 0
	for _, c := range b {
		if c == '\n' {
			n++
		}
	}
	return n
}

func TestCooldownPersistsAcrossRestart(t *testing.T) {
	store, runner, db, cfg, log := testEnv(t)
	auto := platform.Automation{
		ID:         "cd",
		Enabled:    true,
		CooldownMs: 60000,
		Triggers: []platform.AutomationTrigger{{
			Type:      "state",
			Condition: &config.Condition{Topic: "sensor.motion", Op: "eq", Value: true},
		}},
		Do: []config.Step{{Set: &config.SetStep{Topic: "auto.cd", Value: 1}}},
	}
	addAutomation(t, db, auto)
	cfgFn := func() *config.Config { return cfg }

	eng1 := New(store, runner, db, cfgFn, log)
	ch1, unsub1 := eng1.Subscribe()
	eng1.Start()
	store.Set("sensor.motion", true, "test")
	waitRun(t, ch1, 2*time.Second)
	unsub1()
	eng1.Stop()

	// Verify the cooldown timestamp was written to disk.
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(db.Path()), stateFileName))
	if err != nil {
		t.Fatalf("state file: %v", err)
	}
	var st persistedState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.Cooldowns["cd"] <= 0 {
		t.Fatalf("cooldown not persisted: %s", raw)
	}

	eng2 := New(store, runner, db, cfgFn, log)
	ch2, unsub2 := eng2.Subscribe()
	defer unsub2()
	eng2.Start()
	defer eng2.Stop()

	// The condition must go false and true again to re-trigger; the persisted
	// cooldown must suppress it.
	store.Set("sensor.motion", false, "test")
	store.Set("sensor.motion", true, "test")
	select {
	case rec := <-ch2:
		t.Fatalf("persisted cooldown did not suppress run: %+v", rec)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestMissedScheduleCatchUpAndStaleSkip(t *testing.T) {
	t0 := time.Date(2026, 2, 1, 10, 0, 0, 0, time.Local)

	// First run initializes the persisted next-run time, then a restart
	// catches up a schedule missed within the grace window.
	store, runner, db, cfg, log := testEnv(t)
	trig := platform.AutomationTrigger{Type: "schedule", EverySec: 10}
	addAutomation(t, db, platform.Automation{
		ID:       "every10",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{trig},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "sched.catch", Value: 1}}},
	})
	cfgFn := func() *config.Config { return cfg }

	eng1 := New(store, runner, db, cfgFn, log)
	eng1.tick(t0)
	stateRaw, err := os.ReadFile(filepath.Join(filepath.Dir(db.Path()), stateFileName))
	if err != nil {
		t.Fatalf("state file after first tick: %v", err)
	}
	var st persistedState
	if err := json.Unmarshal(stateRaw, &st); err != nil {
		t.Fatal(err)
	}
	key := "every10#0"
	entry, ok := st.Schedules[key]
	if !ok || entry.Next != t0.Add(10*time.Second).UnixMilli() || entry.Spec != scheduleSpec(trig) {
		t.Fatalf("persisted schedule = %+v (want next %d)", entry, t0.Add(10*time.Second).UnixMilli())
	}

	eng2 := New(store, runner, db, cfgFn, log)
	ch, unsub := eng2.Subscribe()
	defer unsub()
	// 20 seconds late: within missedGrace, so the automation runs once.
	eng2.tick(t0.Add(30 * time.Second))
	rec := waitRun(t, ch, 2*time.Second)
	if rec.AutomationID != "every10" || rec.Trigger != "schedule" || !rec.OK {
		t.Fatalf("catch-up run = %+v", rec)
	}
	// No duplicate run on the following tick.
	eng2.tick(t0.Add(31 * time.Second))
	select {
	case rec := <-ch:
		t.Fatalf("schedule fired twice: %+v", rec)
	case <-time.After(100 * time.Millisecond):
	}
	stateRaw, err = os.ReadFile(filepath.Join(filepath.Dir(db.Path()), stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(stateRaw, &st); err != nil {
		t.Fatal(err)
	}
	if got := st.Schedules[key].Next; got != t0.Add(40*time.Second).UnixMilli() {
		t.Fatalf("next after catch-up = %d, want %d", got, t0.Add(40*time.Second).UnixMilli())
	}

	// A miss older than the grace window is skipped and rescheduled.
	store2, runner2, db2, cfg2, log2 := testEnv(t)
	addAutomation(t, db2, platform.Automation{
		ID:       "every10",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{trig},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "sched.stale", Value: 1}}},
	})
	stale := persistedState{Schedules: map[string]persistedSchedule{
		key: {Next: t0.Add(-3 * time.Hour).UnixMilli(), Spec: scheduleSpec(trig)},
	}}
	data, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(filepath.Dir(db2.Path()), stateFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	eng3 := New(store2, runner2, db2, func() *config.Config { return cfg2 }, log2)
	ch3, unsub3 := eng3.Subscribe()
	defer unsub3()
	eng3.tick(t0)
	select {
	case rec := <-ch3:
		t.Fatalf("stale schedule fired: %+v", rec)
	case <-time.After(100 * time.Millisecond):
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(db2.Path()), stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if got := st.Schedules[key].Next; got != t0.Add(10*time.Second).UnixMilli() {
		t.Fatalf("next after stale skip = %d, want %d", got, t0.Add(10*time.Second).UnixMilli())
	}

	// A changed trigger definition discards the persisted next time even if it
	// is inside the grace window.
	store4, runner4, db4, cfg4, log4 := testEnv(t)
	addAutomation(t, db4, platform.Automation{
		ID:       "every10",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{trig},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "sched.changed", Value: 1}}},
	})
	changed := persistedState{Schedules: map[string]persistedSchedule{
		key: {Next: t0.Add(-30 * time.Second).UnixMilli(), Spec: "every=600;at=;days="},
	}}
	data, _ = json.Marshal(changed)
	if err := os.WriteFile(filepath.Join(filepath.Dir(db4.Path()), stateFileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	eng4 := New(store4, runner4, db4, func() *config.Config { return cfg4 }, log4)
	ch4, unsub4 := eng4.Subscribe()
	defer unsub4()
	eng4.tick(t0)
	select {
	case rec := <-ch4:
		t.Fatalf("schedule with changed spec fired from stale state: %+v", rec)
	case <-time.After(100 * time.Millisecond):
	}
}
