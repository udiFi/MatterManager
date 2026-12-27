package filters

import (
	"reflect"
	"testing"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

func newTestEngine(t *testing.T, cfg *config.Config, store *state.Store) *Engine {
	t.Helper()
	if cfg.Actions == nil {
		cfg.Actions = map[string]*config.Action{}
	}
	log := logging.New(logging.NewSink(logging.LevelError), "test")
	runner := actions.New(cfg, store, log)
	return New(cfg, store, runner, log)
}

func TestEvalConditionOperators(t *testing.T) {
	st := state.New()
	st.Set("num", 10, "test")
	st.Set("str", "Hello World", "test")
	st.Set("flag", true, "test")
	st.Set("list", []any{"a", "b"}, "test")
	st.Set("obj", map[string]any{"k": 1}, "test")
	st.Set("target", 10, "test")
	st.Set("anything", 1, "test")

	cases := []struct {
		name string
		cond config.Condition
		want bool
	}{
		{"eq numeric string", config.Condition{Topic: "num", Op: "eq", Value: "10"}, true},
		{"eq default op", config.Condition{Topic: "flag", Value: true}, true},
		{"eq mismatch", config.Condition{Topic: "num", Op: "eq", Value: 11}, false},
		{"ne", config.Condition{Topic: "num", Op: "ne", Value: 11}, true},
		{"ne equal", config.Condition{Topic: "num", Op: "ne", Value: 10}, false},
		{"gt", config.Condition{Topic: "num", Op: "gt", Value: 9}, true},
		{"gt boundary", config.Condition{Topic: "num", Op: "gt", Value: 10}, false},
		{"gte", config.Condition{Topic: "num", Op: "gte", Value: 10}, true},
		{"lt", config.Condition{Topic: "num", Op: "lt", Value: 11}, true},
		{"lte", config.Condition{Topic: "num", Op: "lte", Value: 10}, true},
		{"gt non-number", config.Condition{Topic: "str", Op: "gt", Value: 1}, false},
		{"valueFrom", config.Condition{Topic: "num", Op: "eq", ValueFrom: "target"}, true},
		{"exists true", config.Condition{Topic: "flag", Op: "exists"}, true},
		{"exists missing", config.Condition{Topic: "missing", Op: "exists"}, false},
		{"not exists", config.Condition{Topic: "missing", Op: "exists", Value: false}, true},
		{"missing topic eq", config.Condition{Topic: "missing", Op: "eq", Value: 1}, false},
		{"contains string", config.Condition{Topic: "str", Op: "contains", Value: "World"}, true},
		{"contains string miss", config.Condition{Topic: "str", Op: "contains", Value: "world"}, false},
		{"contains slice", config.Condition{Topic: "list", Op: "contains", Value: "b"}, true},
		{"contains slice miss", config.Condition{Topic: "list", Op: "contains", Value: "c"}, false},
		{"contains map key", config.Condition{Topic: "obj", Op: "contains", Value: "k"}, true},
		{"contains map miss", config.Condition{Topic: "obj", Op: "contains", Value: "x"}, false},
		{"regexp", config.Condition{Topic: "str", Op: "regex", Value: "^Hello\\s+W"}, true},
		{"regexp invalid", config.Condition{Topic: "str", Op: "regex", Value: "("}, false},
		{"changed", config.Condition{Topic: "anything", Op: "changed"}, true},
		{"unknown op", config.Condition{Topic: "num", Op: "bogus", Value: 10}, false},
		{"all", config.Condition{All: []config.Condition{
			{Topic: "num", Op: "eq", Value: 10},
			{Topic: "flag", Op: "eq", Value: true},
		}}, true},
		{"all false", config.Condition{All: []config.Condition{
			{Topic: "num", Op: "eq", Value: 10},
			{Topic: "flag", Op: "eq", Value: false},
		}}, false},
		{"any", config.Condition{Any: []config.Condition{
			{Topic: "num", Op: "eq", Value: 0},
			{Topic: "flag", Op: "eq", Value: true},
		}}, true},
		{"any false", config.Condition{Any: []config.Condition{
			{Topic: "num", Op: "eq", Value: 0},
			{Topic: "flag", Op: "eq", Value: false},
		}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := EvalCondition(tc.cond, st); got != tc.want {
				t.Fatalf("EvalCondition(%+v) = %v, want %v", tc.cond, got, tc.want)
			}
		})
	}
}

func TestTopicsForCondition(t *testing.T) {
	cond := config.Condition{All: []config.Condition{
		{Topic: "a.b"},
		{Any: []config.Condition{{Topic: "c.*"}, {Topic: "d"}}},
	}}
	got := TopicsForCondition(cond)
	want := []string{"a.b", "c.*", "d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TopicsForCondition = %v, want %v", got, want)
	}
	if got := TopicsForCondition(config.Condition{Op: "changed"}); len(got) != 0 {
		t.Fatalf("TopicsForCondition(empty) = %v", got)
	}
}

func waitTrigger(t *testing.T, ch <-chan Trigger, timeout time.Duration) Trigger {
	t.Helper()
	select {
	case trig := <-ch:
		return trig
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for filter trigger")
		return Trigger{}
	}
}

// waitFilterActive blocks until the engine has processed enough store changes
// for the filter's active state to reach want.
func waitFilterActive(t *testing.T, eng *Engine, id string, want bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		eng.mu.Lock()
		fs := eng.states[id]
		eng.mu.Unlock()
		if fs != nil {
			fs.mu.Lock()
			got := fs.active
			fs.mu.Unlock()
			if got == want {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("filter %s active state did not become %v", id, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestEngineFiresOnStateChange(t *testing.T) {
	st := state.New()
	cfg := config.Default()
	cfg.Filters = []config.Filter{{
		ID:   "f1",
		Name: "Motion",
		When: config.Condition{Topic: "sensor.motion", Op: "eq", Value: true},
		Do: []config.Step{{
			Set: &config.SetStep{Topic: "out.filtered", Value: "{{value}}@{{topic}}"},
		}},
	}}
	eng := newTestEngine(t, cfg, st)
	ch, unsub := eng.Subscribe()
	defer unsub()
	eng.Start()
	// A non-matching change must not trigger the filter.
	st.Set("sensor.other", true, "test")
	st.Set("sensor.motion", true, "test")
	trig := waitTrigger(t, ch, 2*time.Second)
	if trig.ID != "f1" || trig.Name != "Motion" || trig.Topic != "sensor.motion" || trig.Value != true {
		t.Fatalf("unexpected trigger: %+v", trig)
	}
	if len(trig.Steps) != 1 || trig.Steps[0]["set"] != "out.filtered" {
		t.Fatalf("unexpected trigger steps: %+v", trig.Steps)
	}
	v, ok := st.Get("out.filtered")
	if !ok || v != "true@sensor.motion" {
		t.Fatalf("out.filtered = %v (exists=%v)", v, ok)
	}
	// An already-active condition does not fire again.
	st.Set("sensor.motion", true, "test")
	select {
	case extra := <-ch:
		t.Fatalf("unexpected second trigger for an already-active filter: %+v", extra)
	case <-time.After(100 * time.Millisecond):
	}
	eng.Stop()
}

func TestEngineForMsCancelsAndFires(t *testing.T) {
	st := state.New()
	cfg := config.Default()
	cfg.Filters = []config.Filter{{
		ID:    "delay",
		When:  config.Condition{Topic: "door.open", Op: "eq", Value: true},
		ForMs: 150,
		Do:    []config.Step{{Set: &config.SetStep{Topic: "out.door", Value: true}}},
	}}
	eng := newTestEngine(t, cfg, st)
	ch, unsub := eng.Subscribe()
	defer unsub()
	eng.Start()
	defer eng.Stop()

	// Condition becomes false before forMs elapses: timer must be cancelled.
	st.Set("door.open", true, "test")
	st.Set("door.open", false, "test")
	select {
	case trig := <-ch:
		t.Fatalf("filter fired after condition cleared: %+v", trig)
	case <-time.After(250 * time.Millisecond):
	}

	// Condition stays true for forMs: filter fires once.
	st.Set("door.open", true, "test")
	trig := waitTrigger(t, ch, 3*time.Second)
	if trig.ID != "delay" {
		t.Fatalf("unexpected trigger: %+v", trig)
	}
	if v, ok := st.Get("out.door"); !ok || v != true {
		t.Fatalf("out.door = %v (exists=%v)", v, ok)
	}
	select {
	case extra := <-ch:
		t.Fatalf("filter fired more than once: %+v", extra)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestEngineCooldown(t *testing.T) {
	st := state.New()
	cfg := config.Default()
	cfg.Filters = []config.Filter{{
		ID:         "cd",
		When:       config.Condition{Topic: "sensor.motion", Op: "eq", Value: true},
		CooldownMs: 5000,
		Do:         []config.Step{{Set: &config.SetStep{Topic: "out.motion", Value: true}}},
	}}
	eng := newTestEngine(t, cfg, st)
	ch, unsub := eng.Subscribe()
	defer unsub()
	eng.Start()
	defer eng.Stop()

	st.Set("sensor.motion", true, "test")
	waitTrigger(t, ch, 2*time.Second)

	// A second transition inside the cooldown window is suppressed.
	st.Set("sensor.motion", false, "test")
	waitFilterActive(t, eng, "cd", false)
	st.Set("sensor.motion", true, "test")
	waitFilterActive(t, eng, "cd", true)
	select {
	case trig := <-ch:
		t.Fatalf("filter fired during cooldown: %+v", trig)
	case <-time.After(100 * time.Millisecond):
	}

	// Backdate the last fired timestamp to simulate the cooldown expiring,
	// then verify that a fresh transition fires again.
	eng.mu.Lock()
	fs := eng.states["cd"]
	eng.mu.Unlock()
	if fs == nil {
		t.Fatal("filter state missing")
	}
	fs.mu.Lock()
	fs.fired = time.Now().Add(-10 * time.Second).UnixMilli()
	fs.mu.Unlock()

	st.Set("sensor.motion", false, "test")
	waitFilterActive(t, eng, "cd", false)
	st.Set("sensor.motion", true, "test")
	trig := waitTrigger(t, ch, 2*time.Second)
	if trig.ID != "cd" {
		t.Fatalf("unexpected trigger after cooldown: %+v", trig)
	}
}

func TestEngineStopCancelsPendingTimers(t *testing.T) {
	st := state.New()
	cfg := config.Default()
	cfg.Filters = []config.Filter{{
		ID:    "pending",
		When:  config.Condition{Topic: "x", Op: "eq", Value: true},
		ForMs: 120,
		Do:    []config.Step{{Set: &config.SetStep{Topic: "out.x", Value: true}}},
	}}
	eng := newTestEngine(t, cfg, st)
	ch, unsub := eng.Subscribe()
	defer unsub()
	eng.Start()
	st.Set("x", true, "test")
	eng.Stop()
	select {
	case trig := <-ch:
		t.Fatalf("filter fired after Stop: %+v", trig)
	case <-time.After(250 * time.Millisecond):
	}
}
