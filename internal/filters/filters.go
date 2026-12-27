// Package filters implements the rule engine that reacts to state changes.
package filters

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"router-matter/internal/actions"
	"router-matter/internal/config"
	"router-matter/internal/logging"
	"router-matter/internal/state"
	"router-matter/internal/template"
)

type Trigger struct {
	TS    string           `json:"ts"`
	ID    string           `json:"id"`
	Name  string           `json:"name,omitempty"`
	Topic string           `json:"topic,omitempty"`
	Value any              `json:"value,omitempty"`
	Steps []map[string]any `json:"steps"`
}

type fstate struct {
	active bool
	timer  *time.Timer
	fired  int64
	mu     sync.Mutex
}

type Engine struct {
	mu      sync.RWMutex
	cfg     *config.Config
	store   *state.Store
	actions *actions.Runner
	log     *logging.Logger
	states  map[string]*fstate

	subMu   sync.Mutex
	subs    map[int]chan Trigger
	nextSub int

	cancel  func()
	stopped atomic.Bool
}

func New(cfg *config.Config, store *state.Store, runner *actions.Runner, log *logging.Logger) *Engine {
	return &Engine{
		cfg:     cfg,
		store:   store,
		actions: runner,
		log:     log,
		states:  map[string]*fstate{},
		subs:    map[int]chan Trigger{},
	}
}

func (e *Engine) UpdateConfig(cfg *config.Config) {
	e.mu.Lock()
	old := e.states
	e.cfg = cfg
	e.states = map[string]*fstate{}
	e.mu.Unlock()
	stopStates(old)
}

func (e *Engine) Subscribe() (<-chan Trigger, func()) {
	e.subMu.Lock()
	defer e.subMu.Unlock()
	id := e.nextSub
	e.nextSub++
	ch := make(chan Trigger, 32)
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

func (e *Engine) Start() {
	e.stopped.Store(false)
	changes, cancel := e.store.Subscribe(1024)
	e.cancel = cancel
	go func() {
		for change := range changes {
			e.handle(change)
		}
	}()
}

func (e *Engine) Stop() {
	e.stopped.Store(true)
	if e.cancel != nil {
		e.cancel()
	}
	e.mu.Lock()
	old := e.states
	e.states = map[string]*fstate{}
	e.mu.Unlock()
	stopStates(old)
}

// stopStates cancels pending forMs timers after the state map was detached.
func stopStates(states map[string]*fstate) {
	for _, st := range states {
		st.mu.Lock()
		st.active = false
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.mu.Unlock()
	}
}

func (e *Engine) config() *config.Config {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cfg
}

func (e *Engine) handle(change state.Change) {
	cfg := e.config()
	if cfg == nil {
		return
	}
	for i := range cfg.Filters {
		f := &cfg.Filters[i]
		if !f.IsEnabled() {
			continue
		}
		topics := conditionTopics(f.When)
		if len(topics) > 0 {
			matched := false
			for _, pattern := range topics {
				if state.Match(pattern, change.Topic) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		e.evaluate(f, change)
	}
}

func (e *Engine) evaluate(f *config.Filter, change state.Change) {
	e.mu.Lock()
	if e.stopped.Load() {
		e.mu.Unlock()
		return
	}
	st := e.states[f.ID]
	if st == nil {
		st = &fstate{}
		e.states[f.ID] = st
	}
	e.mu.Unlock()

	st.mu.Lock()
	if e.stopped.Load() {
		st.mu.Unlock()
		return
	}
	ok := evalCondition(f.When, e.store)
	if !ok {
		st.active = false
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.mu.Unlock()
		return
	}
	if st.active {
		st.mu.Unlock()
		return
	}
	st.active = true

	fire := func() {
		st.mu.Lock()
		defer st.mu.Unlock()
		if !st.active || e.stopped.Load() || !evalCondition(f.When, e.store) {
			return
		}
		cooldown := time.Duration(f.CooldownMs) * time.Millisecond
		if cooldown > 0 && time.Since(time.UnixMilli(st.fired)) < cooldown {
			return
		}
		st.fired = time.Now().UnixMilli()
		go e.fire(f, change)
	}
	if f.ForMs > 0 {
		st.timer = time.AfterFunc(time.Duration(f.ForMs)*time.Millisecond, fire)
		st.mu.Unlock()
		return
	}
	st.mu.Unlock()
	fire()
}

func (e *Engine) fire(f *config.Filter, change state.Change) {
	ctx := template.Context{
		Value:   change.Value,
		Prev:    change.Prev,
		Topic:   change.Topic,
		Params:  map[string]any{"filter": f.ID},
		Trigger: "filter:" + f.ID,
		Store:   e.store,
	}
	trigger := Trigger{
		TS:    time.Now().UTC().Format(time.RFC3339Nano),
		ID:    f.ID,
		Name:  f.Name,
		Topic: change.Topic,
		Value: change.Value,
	}
	e.log.Infof("filter %s fired (%s=%s)", f.ID, change.Topic, jsonText(change.Value))

	for _, step := range f.Do {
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
			e.store.Set(topic, value, "filter:"+f.ID)
			trigger.Steps = append(trigger.Steps, map[string]any{"set": topic, "ok": true})
		case step.Action != "":
			params := map[string]any{"filter": f.ID}
			for k, v := range step.Params {
				params[k] = v
			}
			ctx.Params = params
			res := e.actions.Run(step.Action, ctx)
			entry := map[string]any{"action": step.Action, "ok": res.OK}
			if res.Error != "" {
				entry["error"] = res.Error
			}
			trigger.Steps = append(trigger.Steps, entry)
		case step.HTTP != nil:
			// Reuse the action runner through a synthetic action.
			tmp := &config.Action{
				Type: "http", Method: step.HTTP.Method, URL: template.Render(step.HTTP.URL, ctx),
				Headers: step.HTTP.Headers, Body: step.HTTP.Body, TimeoutMs: step.HTTP.Timeout,
			}
			res := e.actions.RunInline(tmp, ctx)
			entry := map[string]any{"http": true, "ok": res.OK, "code": res.Code}
			if res.Error != "" {
				entry["error"] = res.Error
			}
			trigger.Steps = append(trigger.Steps, entry)
		}
	}

	e.subMu.Lock()
	for _, ch := range e.subs {
		select {
		case ch <- trigger:
		default:
		}
	}
	e.subMu.Unlock()
}

// EvalCondition evaluates a configured condition against the current state.
func EvalCondition(c config.Condition, store *state.Store) bool { return evalCondition(c, store) }

// TopicsForCondition returns the topic patterns referenced by a condition.
func TopicsForCondition(c config.Condition) []string { return conditionTopics(c) }

func conditionTopics(c config.Condition) []string {
	if len(c.All) > 0 {
		var out []string
		for _, sub := range c.All {
			out = append(out, conditionTopics(sub)...)
		}
		return out
	}
	if len(c.Any) > 0 {
		var out []string
		for _, sub := range c.Any {
			out = append(out, conditionTopics(sub)...)
		}
		return out
	}
	if c.Topic != "" {
		return []string{c.Topic}
	}
	return nil
}

func evalCondition(c config.Condition, store *state.Store) bool {
	if len(c.All) > 0 {
		for _, sub := range c.All {
			if !evalCondition(sub, store) {
				return false
			}
		}
		return true
	}
	if len(c.Any) > 0 {
		for _, sub := range c.Any {
			if evalCondition(sub, store) {
				return true
			}
		}
		return false
	}
	actual, exists := store.Get(c.Topic)
	op := c.Op
	if op == "" {
		op = "eq"
	}
	if op == "exists" {
		expect := true
		if b, ok := c.Value.(bool); ok {
			expect = b
		}
		return (actual != nil && exists) == expect
	}
	if !exists {
		return false
	}
	expected := c.Value
	if c.ValueFrom != "" {
		expected, _ = store.Get(c.ValueFrom)
	}

	switch op {
	case "eq":
		if af, ok := number(actual); ok {
			if ef, ok2 := number(expected); ok2 {
				return af == ef
			}
		}
		return equal(actual, expected)
	case "ne":
		if af, ok := number(actual); ok {
			if ef, ok2 := number(expected); ok2 {
				return af != ef
			}
		}
		return !equal(actual, expected)
	case "gt", "gte", "lt", "lte":
		af, ok1 := number(actual)
		ef, ok2 := number(expected)
		if !ok1 || !ok2 {
			return false
		}
		switch op {
		case "gt":
			return af > ef
		case "gte":
			return af >= ef
		case "lt":
			return af < ef
		default:
			return af <= ef
		}
	case "contains":
		return contains(actual, expected)
	case "regex":
		re, err := regexp.Compile(strings.TrimSpace(stringify(expected)))
		if err != nil {
			return false
		}
		return re.MatchString(stringify(actual))
	case "changed":
		return true
	}
	return false
}

func equal(a, b any) bool {
	ja, err1 := json.Marshal(a)
	jb, err2 := json.Marshal(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return string(ja) == string(jb)
}

func contains(actual, expected any) bool {
	switch typed := actual.(type) {
	case string:
		return strings.Contains(typed, stringify(expected))
	case []any:
		for _, item := range typed {
			if equal(item, expected) {
				return true
			}
		}
	case map[string]any:
		_, ok := typed[stringify(expected)]
		return ok
	}
	return false
}

func number(v any) (float64, bool) {
	switch typed := v.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func stringify(v any) string {
	switch typed := v.(type) {
	case nil:
		return ""
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	default:
		data, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return strings.Trim(string(data), `"`)
	}
}

func jsonText(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		return "?"
	}
	return string(data)
}
