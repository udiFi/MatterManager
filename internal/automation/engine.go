// Package automation implements the platform Automation Engine: rules that
// react to state conditions or schedules and run config-compatible steps
// (action, http, set). Rules and their run statistics are persisted in the
// platform store; the last runs are kept in memory and broadcast to
// subscribers.
package automation

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/config"
	"router-matter/internal/filters"
	"router-matter/internal/logging"
	"router-matter/internal/platform"
	"router-matter/internal/state"
	"router-matter/internal/template"
)

const (
	maxRuns       = 200
	scheduleLimit = 7 * 24 * time.Hour
)

var atPattern = regexp.MustCompile(`^([01]?[0-9]|2[0-3]):([0-5][0-9])$`)

// RunStep is the outcome of one automation step.
type RunStep struct {
	Kind   string `json:"kind"` // set | http | action
	Action string `json:"action,omitempty"`
	Topic  string `json:"topic,omitempty"`
	OK     bool   `json:"ok"`
	Code   int    `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
	MS     int64  `json:"ms,omitempty"`
}

// RunRecord describes one automation execution.
type RunRecord struct {
	ID           string    `json:"id"`
	AutomationID string    `json:"automationId"`
	Name         string    `json:"name,omitempty"`
	Trigger      string    `json:"trigger"` // state | schedule | manual
	OK           bool      `json:"ok"`
	TS           int64     `json:"ts"`
	MS           int64     `json:"ms"`
	Topic        string    `json:"topic,omitempty"`
	Value        any       `json:"value,omitempty"`
	Error        string    `json:"error,omitempty"`
	Steps        []RunStep `json:"steps,omitempty"`
}

type condState struct {
	mu     sync.Mutex
	active bool
	timer  *time.Timer
}

type schedState struct {
	next time.Time
	spec string
}

// Engine evaluates and runs platform automations.
type Engine struct {
	store   *state.Store
	actions *actions.Runner
	db      *platform.Store
	cfgFn   func() *config.Config
	log     *logging.Logger

	mu            sync.Mutex
	cond          map[string]*condState
	schedule      map[string]*schedState
	cooldown      map[string]int64 // automation id -> last trigger time (unix ms)
	runs          []RunRecord
	runSeq        int64
	runsPath      string
	statePath     string
	runsFileLines int
	cancel        context.CancelFunc
	storeUn       func()
	wg            sync.WaitGroup

	subMu   sync.Mutex
	subs    map[int]chan RunRecord
	nextSub int
}

// New creates an automation engine. cfgFn supplies the currently loaded
// configuration (used to resolve action ids at execution time).
func New(store *state.Store, runner *actions.Runner, db *platform.Store, cfgFn func() *config.Config, log *logging.Logger) *Engine {
	if log == nil {
		log = logging.New(logging.NewSink(logging.LevelError), "automation")
	}
	e := &Engine{
		store:    store,
		actions:  runner,
		db:       db,
		cfgFn:    cfgFn,
		log:      log,
		cond:     map[string]*condState{},
		schedule: map[string]*schedState{},
		cooldown: map[string]int64{},
		subs:     map[int]chan RunRecord{},
	}
	e.initPersistence()
	return e
}

// Start subscribes to state changes and starts the schedule ticker.
func (e *Engine) Start() {
	e.mu.Lock()
	if e.cancel != nil {
		e.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.mu.Unlock()

	changes, unsub := e.store.Subscribe(512)
	e.mu.Lock()
	e.storeUn = unsub
	e.mu.Unlock()

	e.wg.Add(2)
	go func() {
		defer e.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case change, ok := <-changes:
				if !ok {
					return
				}
				e.handleChange(change)
			}
		}
	}()
	go func() {
		defer e.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				e.tick(now)
			}
		}
	}()
}

// Stop cancels background work and pending ForMs timers.
func (e *Engine) Stop() {
	e.mu.Lock()
	cancel := e.cancel
	e.cancel = nil
	unsub := e.storeUn
	e.storeUn = nil
	conds := e.cond
	e.cond = map[string]*condState{}
	e.schedule = map[string]*schedState{}
	e.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if unsub != nil {
		unsub()
	}
	for _, cs := range conds {
		cs.mu.Lock()
		if cs.timer != nil {
			cs.timer.Stop()
			cs.timer = nil
		}
		cs.mu.Unlock()
	}
	e.wg.Wait()
}

func (e *Engine) automations() []platform.Automation {
	if e.db == nil {
		return nil
	}
	return e.db.Snapshot().Automations
}

func (e *Engine) find(id string) *platform.Automation {
	for _, a := range e.automations() {
		if a.ID == id {
			copied := a
			return &copied
		}
	}
	return nil
}

// Validate checks an automation definition against the current configuration.
func Validate(a *platform.Automation, cfg *config.Config) error {
	if a == nil {
		return fmt.Errorf("empty automation")
	}
	if a.ID != "" && !platform.ValidID(a.ID) {
		return fmt.Errorf("id must match [a-zA-Z0-9._-]")
	}
	if len(a.Triggers) == 0 {
		return fmt.Errorf("at least one trigger is required")
	}
	for i, tr := range a.Triggers {
		where := fmt.Sprintf("triggers[%d]", i)
		switch tr.Type {
		case "state":
			if tr.Condition == nil {
				return fmt.Errorf("%s.condition: required for state trigger", where)
			}
			if err := validateCondition(*tr.Condition, where+".condition"); err != nil {
				return err
			}
		case "schedule":
			hasEvery := tr.EverySec > 0
			hasAt := strings.TrimSpace(tr.At) != ""
			if !hasEvery && !hasAt {
				return fmt.Errorf("%s: schedule needs everySec or at (HH:MM)", where)
			}
			if hasEvery && hasAt {
				return fmt.Errorf("%s: use either everySec or at, not both", where)
			}
			if hasEvery && time.Duration(tr.EverySec)*time.Second > scheduleLimit {
				return fmt.Errorf("%s.everySec: must be <= %d", where, int(scheduleLimit/time.Second))
			}
			if hasAt {
				if _, _, ok := parseAt(tr.At); !ok {
					return fmt.Errorf("%s.at: must be HH:MM", where)
				}
			}
			for _, d := range tr.Days {
				if d < 0 || d > 6 {
					return fmt.Errorf("%s.days: weekdays must be 0..6", where)
				}
			}
		default:
			return fmt.Errorf("%s.type: must be state or schedule", where)
		}
	}
	if a.ForMs < 0 || a.ForMs > 86400000 {
		return fmt.Errorf("forMs: must be 0..86400000")
	}
	if a.CooldownMs < 0 || a.CooldownMs > 86400000 {
		return fmt.Errorf("cooldownMs: must be 0..86400000")
	}
	if len(a.Do) == 0 {
		return fmt.Errorf("do: at least one step is required")
	}
	for i, step := range a.Do {
		where := fmt.Sprintf("do[%d]", i)
		kinds := 0
		if step.Action != "" {
			kinds++
			if cfg != nil {
				if _, ok := cfg.Actions[step.Action]; !ok {
					return fmt.Errorf("%s.action: unknown action %q", where, step.Action)
				}
			}
		}
		if step.HTTP != nil {
			kinds++
			if strings.TrimSpace(step.HTTP.URL) == "" {
				return fmt.Errorf("%s.http.url: required", where)
			}
		}
		if step.Set != nil {
			kinds++
			if strings.TrimSpace(step.Set.Topic) == "" {
				return fmt.Errorf("%s.set.topic: required", where)
			}
		}
		if kinds == 0 {
			return fmt.Errorf("%s: needs action, http or set", where)
		}
		if kinds > 1 {
			return fmt.Errorf("%s: use only one of action, http or set", where)
		}
	}
	return nil
}

func validateCondition(c config.Condition, where string) error {
	if len(c.All) > 0 && len(c.Any) > 0 {
		return fmt.Errorf("%s: use either all or any, not both", where)
	}
	if len(c.All) > 0 {
		for i, sub := range c.All {
			if err := validateCondition(sub, fmt.Sprintf("%s.all[%d]", where, i)); err != nil {
				return err
			}
		}
		return nil
	}
	if len(c.Any) > 0 {
		for i, sub := range c.Any {
			if err := validateCondition(sub, fmt.Sprintf("%s.any[%d]", where, i)); err != nil {
				return err
			}
		}
		return nil
	}
	if strings.TrimSpace(c.Topic) == "" {
		return fmt.Errorf("%s.topic: required", where)
	}
	op := c.Op
	if op == "" {
		op = "eq"
	}
	valid := false
	for _, allowed := range config.FilterOps {
		if op == allowed {
			valid = true
			break
		}
	}
	if !valid {
		return fmt.Errorf("%s.op: must be one of %s", where, strings.Join(config.FilterOps, ", "))
	}
	return nil
}

// TopicsForAutomation lists the state topics referenced by state triggers.
func TopicsForAutomation(a platform.Automation) []string {
	var out []string
	for _, tr := range a.Triggers {
		if tr.Type == "state" && tr.Condition != nil {
			out = append(out, filters.TopicsForCondition(*tr.Condition)...)
		}
	}
	return out
}

func (e *Engine) handleChange(change state.Change) {
	for _, a := range e.automations() {
		if !a.Enabled {
			continue
		}
		for _, tr := range a.Triggers {
			if tr.Type != "state" || tr.Condition == nil {
				continue
			}
			matched := false
			for _, pattern := range filters.TopicsForCondition(*tr.Condition) {
				if state.Match(pattern, change.Topic) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
			e.evaluate(a, tr, change)
		}
	}
}

func (e *Engine) evaluate(a platform.Automation, tr platform.AutomationTrigger, change state.Change) {
	e.mu.Lock()
	cs := e.cond[a.ID]
	if cs == nil {
		cs = &condState{}
		e.cond[a.ID] = cs
	}
	e.mu.Unlock()

	ok := filters.EvalCondition(*tr.Condition, e.store)
	cs.mu.Lock()
	if !ok {
		cs.active = false
		if cs.timer != nil {
			cs.timer.Stop()
			cs.timer = nil
		}
		cs.mu.Unlock()
		return
	}
	if cs.active {
		cs.mu.Unlock()
		return
	}
	cs.active = true
	cs.mu.Unlock()

	fire := func() {
		cur := e.find(a.ID)
		if cur == nil || !cur.Enabled {
			return
		}
		if !filters.EvalCondition(*tr.Condition, e.store) {
			return
		}
		cooldown := time.Duration(cur.CooldownMs) * time.Millisecond
		e.mu.Lock()
		last := e.cooldown[cur.ID]
		if cooldown > 0 && last > 0 && time.Since(time.UnixMilli(last)) < cooldown {
			e.mu.Unlock()
			return
		}
		e.cooldown[cur.ID] = time.Now().UnixMilli()
		e.saveStateLocked()
		e.mu.Unlock()
		ctx := template.Context{
			Value:   change.Value,
			Prev:    change.Prev,
			Topic:   change.Topic,
			Params:  map[string]any{"automation": cur.ID},
			Trigger: "automation:" + cur.ID,
			Store:   e.store,
		}
		go e.execute(*cur, "state", ctx)
	}
	if a.ForMs > 0 {
		cs.mu.Lock()
		if cs.timer != nil {
			cs.timer.Stop()
		}
		cs.timer = time.AfterFunc(time.Duration(a.ForMs)*time.Millisecond, fire)
		cs.mu.Unlock()
	} else {
		fire()
	}
}

func parseAt(raw string) (int, int, bool) {
	m := atPattern.FindStringSubmatch(strings.TrimSpace(raw))
	if m == nil {
		return 0, 0, false
	}
	hour, minute := 0, 0
	fmt.Sscanf(m[1], "%d", &hour)
	fmt.Sscanf(m[2], "%d", &minute)
	return hour, minute, true
}

func daysAllowed(days []int, weekday time.Weekday) bool {
	if len(days) == 0 {
		return true
	}
	for _, d := range days {
		if d == int(weekday) {
			return true
		}
	}
	return false
}

// nextSchedule computes the next occurrence strictly after now. It returns the
// zero time for invalid triggers.
func nextSchedule(tr platform.AutomationTrigger, now time.Time) time.Time {
	if tr.EverySec > 0 {
		return now.Add(time.Duration(tr.EverySec) * time.Second)
	}
	hour, minute, ok := parseAt(tr.At)
	if !ok {
		return time.Time{}
	}
	for offset := 0; offset <= 7; offset++ {
		day := now.AddDate(0, 0, offset)
		candidate := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, now.Location())
		if !candidate.After(now) {
			continue
		}
		if daysAllowed(tr.Days, candidate.Weekday()) {
			return candidate
		}
	}
	return time.Time{}
}

// missedGrace is how late a persisted schedule may be after a restart and
// still run once as a catch-up. Older misses are skipped and rescheduled.
const missedGrace = time.Hour

// scheduleSpec fingerprints a schedule trigger so that a persisted next-run
// time is discarded when the trigger definition was edited while stopped.
func scheduleSpec(tr platform.AutomationTrigger) string {
	days := make([]string, len(tr.Days))
	for i, d := range tr.Days {
		days[i] = fmt.Sprintf("%d", d)
	}
	return fmt.Sprintf("every=%d;at=%s;days=%s", tr.EverySec, strings.TrimSpace(tr.At), strings.Join(days, ","))
}

// tick checks schedules at the supplied time. The background loop calls it
// every second; tests call it directly.
func (e *Engine) tick(now time.Time) {
	active := map[string]bool{}
	for _, a := range e.automations() {
		if !a.Enabled {
			continue
		}
		for idx, tr := range a.Triggers {
			if tr.Type != "schedule" {
				continue
			}
			key := fmt.Sprintf("%s#%d", a.ID, idx)
			active[key] = true
			spec := scheduleSpec(tr)
			e.mu.Lock()
			ss := e.schedule[key]
			dirty := false
			if ss == nil {
				ss = &schedState{next: nextSchedule(tr, now), spec: spec}
				e.schedule[key] = ss
				dirty = true
			} else if ss.spec != spec {
				// Brand-new schedule or its definition changed: discard any
				// persisted next time and start from the current definition.
				ss.next = nextSchedule(tr, now)
				ss.spec = spec
				dirty = true
			}
			due := false
			if !ss.next.IsZero() && !now.Before(ss.next) {
				if late := now.Sub(ss.next); late > missedGrace {
					e.log.Warnf("automation %s schedule %s missed by %s, skipping catch-up", a.ID, key, late.Round(time.Second))
				} else {
					due = true
				}
				ss.next = nextSchedule(tr, now)
				dirty = true
			}
			if dirty {
				e.saveStateLocked()
			}
			e.mu.Unlock()
			if !due {
				continue
			}
			cur := e.find(a.ID)
			if cur == nil || !cur.Enabled {
				continue
			}
			ctx := template.Context{
				Params:  map[string]any{"automation": cur.ID},
				Trigger: "automation:" + cur.ID,
				Store:   e.store,
			}
			go e.execute(*cur, "schedule", ctx)
		}
	}
	e.mu.Lock()
	dirty := false
	for key := range e.schedule {
		if !active[key] {
			delete(e.schedule, key)
			dirty = true
		}
	}
	if dirty {
		e.saveStateLocked()
	}
	e.mu.Unlock()
}

// RunNow executes an automation immediately and returns its run record.
func (e *Engine) RunNow(id string) (RunRecord, error) {
	a := e.find(id)
	if a == nil {
		return RunRecord{}, fmt.Errorf("unknown automation %q", id)
	}
	if e.actions == nil {
		return RunRecord{}, fmt.Errorf("actions are not available")
	}
	ctx := template.Context{
		Params:  map[string]any{"automation": a.ID},
		Trigger: "automation:" + a.ID,
		Store:   e.store,
	}
	return e.execute(*a, "manual", ctx), nil
}

// execute runs the steps of an automation and records the outcome.
func (e *Engine) execute(a platform.Automation, trigger string, ctx template.Context) RunRecord {
	started := time.Now()
	e.mu.Lock()
	e.runSeq++
	seq := e.runSeq
	e.mu.Unlock()
	rec := RunRecord{
		ID:           fmt.Sprintf("run-%d", seq),
		AutomationID: a.ID,
		Name:         a.Name,
		Trigger:      trigger,
		TS:           started.UnixMilli(),
		Topic:        ctx.Topic,
		Value:        ctx.Value,
		Steps:        make([]RunStep, 0, len(a.Do)),
	}
	if ctx.Store == nil {
		ctx.Store = e.store
	}
	if ctx.Params == nil {
		ctx.Params = map[string]any{"automation": a.ID}
	}
	allOK := true
	firstErr := ""
	for _, step := range a.Do {
		stepStart := time.Now()
		var sr RunStep
		switch {
		case step.Set != nil:
			topic := template.Render(step.Set.Topic, ctx)
			var value any
			if step.Set.ValueFrom != "" {
				value, _ = e.store.Get(step.Set.ValueFrom)
			} else if s, ok := step.Set.Value.(string); ok {
				value = template.Coerce(template.Render(s, ctx))
			} else {
				value = step.Set.Value
			}
			if topic == "" {
				sr = RunStep{Kind: "set", OK: false, Error: "empty topic"}
			} else {
				e.store.Set(topic, value, "automation:"+a.ID)
				sr = RunStep{Kind: "set", Topic: topic, OK: true}
			}
		case step.HTTP != nil:
			tmp := &config.Action{
				Type: "http", Method: step.HTTP.Method, URL: step.HTTP.URL,
				Headers: step.HTTP.Headers, Body: step.HTTP.Body, TimeoutMs: step.HTTP.Timeout,
			}
			res := e.actions.RunInline(tmp, ctx)
			sr = RunStep{Kind: "http", OK: res.OK, Code: res.Code, Error: res.Error}
		case step.Action != "":
			if e.actions == nil {
				sr = RunStep{Kind: "action", Action: step.Action, OK: false, Error: "actions are not available"}
				break
			}
			params := map[string]any{"automation": a.ID}
			for k, v := range ctx.Params {
				params[k] = v
			}
			for k, v := range step.Params {
				params[k] = template.Render(v, ctx)
			}
			nested := ctx
			nested.Params = params
			res := e.actions.Run(step.Action, nested)
			sr = RunStep{Kind: "action", Action: step.Action, OK: res.OK, Code: res.Code, Error: res.Error}
		default:
			sr = RunStep{Kind: "unknown", OK: false, Error: "empty step"}
		}
		sr.MS = time.Since(stepStart).Milliseconds()
		if !sr.OK {
			allOK = false
			if firstErr == "" {
				firstErr = fmt.Sprintf("step %d (%s): %s", len(rec.Steps), sr.Kind, sr.Error)
			}
		}
		rec.Steps = append(rec.Steps, sr)
	}
	rec.OK = allOK
	rec.Error = firstErr
	rec.MS = time.Since(started).Milliseconds()

	e.mu.Lock()
	e.runs = append([]RunRecord{rec}, e.runs...)
	if len(e.runs) > maxRuns {
		e.runs = e.runs[:maxRuns]
	}
	e.persistRunLocked(rec)
	e.mu.Unlock()

	if e.db != nil {
		_ = e.db.Update(func(d *platform.Data) error {
			for i := range d.Automations {
				if d.Automations[i].ID != a.ID {
					continue
				}
				d.Automations[i].LastRun = rec.TS
				d.Automations[i].LastOK = rec.OK
				d.Automations[i].LastError = rec.Error
				d.Automations[i].RunCount++
				break
			}
			return nil
		})
	}

	e.subMu.Lock()
	for _, ch := range e.subs {
		select {
		case ch <- rec:
		default:
		}
	}
	e.subMu.Unlock()

	if rec.OK {
		e.log.Infof("automation %s ran (%s, %d ms)", a.ID, trigger, rec.MS)
	} else {
		e.log.Warnf("automation %s failed (%s): %s", a.ID, trigger, rec.Error)
	}
	return rec
}

// Runs returns recorded runs, newest first.
func (e *Engine) Runs(limit int) []RunRecord {
	e.mu.Lock()
	defer e.mu.Unlock()
	if limit <= 0 || limit > len(e.runs) {
		limit = len(e.runs)
	}
	out := make([]RunRecord, limit)
	copy(out, e.runs[:limit])
	return out
}

// Subscribe returns a channel that receives every new run record.
func (e *Engine) Subscribe() (<-chan RunRecord, func()) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	id := e.nextSub
	e.nextSub++
	ch := make(chan RunRecord, 32)
	e.subs[id] = ch
	return ch, func() {
		e.subMu.Lock()
		if existing, ok := e.subs[id]; ok {
			delete(e.subs, id)
			close(existing)
		}
		e.subMu.Unlock()
	}
}

// jsonText renders v for logging.
func jsonText(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(data)
}
