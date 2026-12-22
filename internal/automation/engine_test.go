package automation

import (
	"path/filepath"
	"testing"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/platform"
	"router-matter/internal/state"
)

func testEnv(t *testing.T) (*state.Store, *actions.Runner, *platform.Store, *config.Config, *logging.Logger) {
	t.Helper()
	store := state.New()
	sink := logging.NewSink(logging.LevelError)
	log := logging.New(sink, "test")
	cfg := config.Default()
	cfg.Filters = nil
	cfg.Endpoints = nil
	cfg.Buttons = nil
	cfg.Actions = map[string]*config.Action{
		"note": {
			Type: "sequence",
			Steps: []config.Step{
				{Set: &config.SetStep{Topic: "auto.note", Value: "{{params.src}}"}},
			},
		},
	}
	runner := actions.New(cfg, store, log)
	db, err := platform.Open(filepath.Join(t.TempDir(), "platform.json"))
	if err != nil {
		t.Fatal(err)
	}
	return store, runner, db, cfg, log
}

func TestValidateAutomation(t *testing.T) {
	cfg := config.Default()
	valid := platform.Automation{
		ID:      "good",
		Enabled: true,
		Triggers: []platform.AutomationTrigger{
			{Type: "state", Condition: &config.Condition{Topic: "router.wan.up", Op: "eq", Value: false}},
		},
		Do: []config.Step{{Action: "notify_webhook"}},
	}
	if err := Validate(&valid, cfg); err != nil {
		t.Fatalf("valid automation rejected: %v", err)
	}
	sched := platform.Automation{
		ID:       "sched",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{{Type: "schedule", At: "07:30", Days: []int{1, 2, 3, 4, 5}}},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "x.y", Value: 1}}},
	}
	if err := Validate(&sched, cfg); err != nil {
		t.Fatalf("valid schedule rejected: %v", err)
	}

	bad := []platform.Automation{
		{ID: "a", Enabled: true, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "b", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "cron"}}, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "c", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "state"}}, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "d", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "schedule"}}, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "e", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "schedule", EverySec: 5, At: "10:00"}}, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "f", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "schedule", At: "25:00"}}, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "g", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "schedule", At: "10:00", Days: []int{9}}}, Do: []config.Step{{Set: &config.SetStep{Topic: "t"}}}},
		{ID: "h", Enabled: true, Triggers: sched.Triggers, Do: []config.Step{{Action: "missing"}}},
		{ID: "i", Enabled: true, Triggers: sched.Triggers, Do: []config.Step{{}}},
		{ID: "j", Enabled: true, Triggers: sched.Triggers, Do: []config.Step{{Action: "notify_webhook", Set: &config.SetStep{Topic: "t"}}}},
		{ID: "bad id", Enabled: true, Triggers: sched.Triggers, Do: sched.Do},
		{ID: "k", Enabled: true, Triggers: []platform.AutomationTrigger{{Type: "state", Condition: &config.Condition{Topic: "t", Op: "bogus"}}}, Do: sched.Do},
		{ID: "l", Enabled: true, Triggers: sched.Triggers, Do: nil},
	}
	for i, a := range bad {
		if err := Validate(&a, cfg); err == nil {
			t.Errorf("case %d (%s): expected validation error", i, a.ID)
		}
	}
}

// waitRun receives one run record or fails after the timeout.
func waitRun(t *testing.T, ch <-chan RunRecord, timeout time.Duration) RunRecord {
	t.Helper()
	select {
	case rec := <-ch:
		return rec
	case <-time.After(timeout):
		t.Fatal("timed out waiting for automation run")
		return RunRecord{}
	}
}

func TestStateTriggerForMsCooldownAndManual(t *testing.T) {
	store, runner, db, cfg, log := testEnv(t)
	auto := platform.Automation{
		ID:         "motion_light",
		Name:       "Motion light",
		Enabled:    true,
		ForMs:      40,
		CooldownMs: 5000,
		Triggers: []platform.AutomationTrigger{{
			Type:      "state",
			Condition: &config.Condition{Topic: "sensor.motion", Op: "eq", Value: true},
		}},
		Do: []config.Step{
			{Set: &config.SetStep{Topic: "auto.light", Value: true}},
			{Action: "note", Params: map[string]string{"src": "motion"}},
		},
	}
	if err := db.Update(func(d *platform.Data) error {
		d.Automations = append(d.Automations, auto)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eng := New(store, runner, db, func() *config.Config { return cfg }, log)
	ch, unsub := eng.Subscribe()
	defer unsub()
	eng.Start()
	defer eng.Stop()

	// ForMs delays the run: nothing should fire immediately.
	store.Set("sensor.motion", true, "test")
	select {
	case rec := <-ch:
		t.Fatalf("automation fired before forMs elapsed: %+v", rec)
	case <-time.After(15 * time.Millisecond):
	}

	rec := waitRun(t, ch, 2*time.Second)
	if !rec.OK || rec.AutomationID != auto.ID || rec.Trigger != "state" || len(rec.Steps) != 2 {
		t.Fatalf("unexpected run: %+v", rec)
	}
	if v, _ := store.Get("auto.light"); v != true {
		t.Fatalf("auto.light = %v", v)
	}
	if v, _ := store.Get("auto.note"); v != "motion" {
		t.Fatalf("auto.note = %v", v)
	}
	snap := db.Snapshot().Automations[0]
	if snap.RunCount != 1 || !snap.LastOK || snap.LastRun == 0 {
		t.Fatalf("stats not persisted: %+v", snap)
	}

	// Cooldown suppresses a second run.
	store.Set("sensor.motion", false, "test")
	store.Set("sensor.motion", true, "test")
	select {
	case rec := <-ch:
		t.Fatalf("cooldown did not suppress run: %+v", rec)
	case <-time.After(150 * time.Millisecond):
	}

	// Manual runs bypass triggers and cooldown.
	manual, err := eng.RunNow(auto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !manual.OK || manual.Trigger != "manual" || manual.ID == "" {
		t.Fatalf("manual run: %+v", manual)
	}
	if runs := eng.Runs(10); len(runs) < 2 || runs[0].Trigger != "manual" {
		t.Fatalf("runs = %+v", runs)
	}
	if _, err := eng.RunNow("missing"); err == nil {
		t.Fatal("expected unknown automation error")
	}
}

func TestScheduleTick(t *testing.T) {
	store, runner, db, cfg, log := testEnv(t)
	every := platform.Automation{
		ID:       "every10",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{{Type: "schedule", EverySec: 10}},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "sched.every", Value: 1}}},
	}
	at := platform.Automation{
		ID:       "atnoon",
		Enabled:  true,
		Triggers: []platform.AutomationTrigger{{Type: "schedule", At: "12:00"}},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "sched.noon", Value: 1}}},
	}
	disabled := platform.Automation{
		ID:       "off",
		Enabled:  false,
		Triggers: []platform.AutomationTrigger{{Type: "schedule", EverySec: 5}},
		Do:       []config.Step{{Set: &config.SetStep{Topic: "sched.off", Value: 1}}},
	}
	if err := db.Update(func(d *platform.Data) error {
		d.Automations = append(d.Automations, every, at, disabled)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	eng := New(store, runner, db, func() *config.Config { return cfg }, log)
	ch, unsub := eng.Subscribe()
	defer unsub()

	t0 := time.Date(2026, 1, 5, 11, 59, 0, 0, time.Local)
	eng.tick(t0)
	select {
	case rec := <-ch:
		t.Fatalf("unexpected immediate run: %+v", rec)
	case <-time.After(30 * time.Millisecond):
	}

	eng.tick(t0.Add(5 * time.Second))
	select {
	case rec := <-ch:
		t.Fatalf("unexpected early run: %+v", rec)
	case <-time.After(30 * time.Millisecond):
	}

	eng.tick(t0.Add(10 * time.Second))
	rec := waitRun(t, ch, 2*time.Second)
	if rec.AutomationID != "every10" || rec.Trigger != "schedule" || !rec.OK {
		t.Fatalf("unexpected run: %+v", rec)
	}
	// Disable the interval automation so it does not race with the noon check.
	if err := db.Update(func(d *platform.Data) error {
		for i := range d.Automations {
			if d.Automations[i].ID == "every10" {
				d.Automations[i].Enabled = false
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// At 12:00:00 the daily automation fires.
	eng.tick(time.Date(2026, 1, 5, 12, 0, 0, 0, time.Local))
	rec = waitRun(t, ch, 2*time.Second)
	if rec.AutomationID != "atnoon" || rec.Trigger != "schedule" || !rec.OK {
		t.Fatalf("unexpected noon run: %+v", rec)
	}
	if v, _ := store.Get("sched.noon"); v != int64(1) {
		// Values rendered from JSON numbers are float64; either numeric form is fine.
		if f, ok := v.(float64); !ok || f != 1 {
			t.Fatalf("sched.noon = %#v", v)
		}
	}

	// nextSchedule respects weekdays.
	dow := t0.Weekday()
	allowed := []int{(int(dow) + 1) % 7}
	next := nextSchedule(platform.AutomationTrigger{Type: "schedule", At: "08:00", Days: allowed}, t0)
	if next.IsZero() {
		t.Fatal("expected next occurrence")
	}
	if int(next.Weekday()) != allowed[0] || next.Hour() != 8 || !next.After(t0) {
		t.Fatalf("next = %v (want weekday %d at 08:00)", next, allowed[0])
	}

	// A subsequent noon tick on the same day must not fire again.
	eng.tick(time.Date(2026, 1, 5, 12, 0, 1, 0, time.Local))
	select {
	case rec := <-ch:
		t.Fatalf("same-day noon fired twice: %+v", rec)
	case <-time.After(40 * time.Millisecond):
	}
}
