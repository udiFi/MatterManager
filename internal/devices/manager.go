// Package devices polls external HTTP devices and turns their responses into
// state topics. Besides read-only sensors it can switch relay/outlet controls.
package devices

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/httpengine"
	"router-matter/internal/logging"
	"router-matter/internal/state"
)

const (
	maxBodyBytes = httpengine.DeviceMaxBody
	userAgent    = httpengine.DefaultUserAgent
)

var (
	// ErrUnknownDevice is returned when a control operation targets an unknown device.
	ErrUnknownDevice = errors.New("unknown device")
	// ErrUnknownControl is returned when a device has no such control.
	ErrUnknownControl = errors.New("unknown control")
	// ErrCommandMissing is returned when a control direction has no command.
	ErrCommandMissing = errors.New("control command is not configured")
)

// Status is the last known polling result for one device.
type Status struct {
	ID            string            `json:"id"`
	LastRun       int64             `json:"lastRun"`
	LastMS        int64             `json:"lastMs"`
	LastError     string            `json:"lastError,omitempty"`
	Values        map[string]any    `json:"values"`
	Topics        map[string]string `json:"topics"`
	Controls      map[string]any    `json:"controls"`
	ControlTopics map[string]string `json:"controlTopics"`
}

// Manager keeps one polling loop per enabled device.
type Manager struct {
	mu     sync.RWMutex
	cfg    *config.Config
	store  *state.Store
	log    *logging.Logger
	engine *httpengine.Engine

	smu    sync.RWMutex
	status map[string]*Status

	cancel  context.CancelFunc
	wg      sync.WaitGroup
	running bool
}

// NewManager creates a manager for the given configuration.
func NewManager(cfg *config.Config, store *state.Store, log *logging.Logger) *Manager {
	return NewManagerWithEngine(cfg, store, log, httpengine.Default)
}

// NewManagerWithEngine creates a manager that performs HTTP requests through
// the supplied engine (so platform statistics include device traffic).
func NewManagerWithEngine(cfg *config.Config, store *state.Store, log *logging.Logger, engine *httpengine.Engine) *Manager {
	if engine == nil {
		engine = httpengine.Default
	}
	return &Manager{cfg: cfg, store: store, log: log, engine: engine, status: map[string]*Status{}}
}

// Engine returns the HTTP engine used for polling and control.
func (m *Manager) Engine() *httpengine.Engine { return m.engine }

// Start begins polling loops for every enabled device.
func (m *Manager) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.startLocked()
}

func (m *Manager) startLocked() {
	m.stopLocked()
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.running = true
	m.smu.Lock()
	m.status = map[string]*Status{}
	m.smu.Unlock()
	for i := range m.cfg.Devices {
		d := m.cfg.Devices[i]
		m.smu.Lock()
		m.status[d.ID] = &Status{
			ID:            d.ID,
			Values:        map[string]any{},
			Topics:        map[string]string{},
			Controls:      map[string]any{},
			ControlTopics: map[string]string{},
		}
		m.smu.Unlock()
		if !d.IsEnabled() {
			continue
		}
		m.wg.Add(1)
		go m.run(ctx, d)
	}
}

// Stop ends all polling loops.
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

func (m *Manager) stopLocked() {
	if m.cancel != nil {
		m.cancel()
		m.wg.Wait()
		m.cancel = nil
	}
	m.running = false
}

// UpdateConfig applies a new configuration and restarts the loops.
func (m *Manager) UpdateConfig(cfg *config.Config) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cfg = cfg
	m.startLocked()
}

// Snapshot returns the latest status of every configured device.
func (m *Manager) Snapshot() map[string]Status {
	m.smu.RLock()
	defer m.smu.RUnlock()
	out := make(map[string]Status, len(m.status))
	for id, st := range m.status {
		cp := *st
		cp.Values = make(map[string]any, len(st.Values))
		for k, v := range st.Values {
			cp.Values[k] = v
		}
		cp.Topics = make(map[string]string, len(st.Topics))
		for k, v := range st.Topics {
			cp.Topics[k] = v
		}
		cp.Controls = make(map[string]any, len(st.Controls))
		for k, v := range st.Controls {
			cp.Controls[k] = v
		}
		cp.ControlTopics = make(map[string]string, len(st.ControlTopics))
		for k, v := range st.ControlTopics {
			cp.ControlTopics[k] = v
		}
		out[id] = cp
	}
	return out
}

// Poll fetches one device immediately.
func (m *Manager) Poll(id string) error {
	m.mu.RLock()
	var dev *config.Device
	for i := range m.cfg.Devices {
		if m.cfg.Devices[i].ID == id {
			d := m.cfg.Devices[i]
			dev = &d
			break
		}
	}
	m.mu.RUnlock()
	if dev == nil {
		return fmt.Errorf("unknown device %q", id)
	}
	if !dev.IsEnabled() {
		return fmt.Errorf("device %q is disabled", id)
	}
	return m.pollOne(context.Background(), *dev)
}

func (m *Manager) run(ctx context.Context, d config.Device) {
	defer m.wg.Done()
	interval := time.Duration(d.Interval()) * time.Second
	_ = m.pollOne(ctx, d)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = m.pollOne(ctx, d)
		}
	}
}

func (m *Manager) pollOne(ctx context.Context, d config.Device) error {
	if !d.IsEnabled() {
		return nil
	}
	started := time.Now()
	body, err := m.fetch(ctx, d)
	elapsed := time.Since(started)
	st := &Status{
		ID: d.ID, LastRun: started.UnixMilli(), LastMS: elapsed.Milliseconds(),
		Values:        map[string]any{},
		Topics:        map[string]string{},
		Controls:      map[string]any{},
		ControlTopics: map[string]string{},
	}

	// Keep the last good values so a failed or partial poll still shows them.
	m.smu.RLock()
	if prev, ok := m.status[d.ID]; ok {
		for k, v := range prev.Values {
			st.Values[k] = v
		}
		for k, v := range prev.Topics {
			st.Topics[k] = v
		}
		for k, v := range prev.Controls {
			st.Controls[k] = v
		}
		for k, v := range prev.ControlTopics {
			st.ControlTopics[k] = v
		}
	}
	m.smu.RUnlock()

	if err != nil {
		st.LastError = err.Error()
		m.saveStatus(st)
		m.log.Warnf("device %s: %v", d.ID, err)
		return err
	}

	var problems []string
	for i := range d.Sensors {
		sn := &d.Sensors[i]
		topic := sn.TopicFor(d.ID)
		st.Topics[sn.ID] = topic
		val, perr := Parse(body, sn)
		if perr != nil {
			problems = append(problems, sn.ID+": "+perr.Error())
			continue
		}
		st.Values[sn.ID] = val
		if m.store != nil {
			m.store.Set(topic, val, "device:"+d.ID)
		}
	}
	for j := range d.Controls {
		ctrl := &d.Controls[j]
		topic := ctrl.TopicFor(d.ID)
		st.ControlTopics[ctrl.ID] = topic
		if ctrl.Read == nil {
			continue
		}
		raw, perr := Parse(body, ctrl.Read)
		if perr != nil {
			problems = append(problems, "control "+ctrl.ID+": "+perr.Error())
			continue
		}
		val, ok := controlBool(raw)
		if !ok {
			problems = append(problems, fmt.Sprintf("control %s: cannot interpret %v as on/off", ctrl.ID, raw))
			continue
		}
		st.Controls[ctrl.ID] = val
		if m.store != nil {
			m.store.Set(topic, val, "device:"+d.ID)
		}
	}
	if len(problems) > 0 {
		st.LastError = strings.Join(problems, "; ")
		m.log.Warnf("device %s: %s", d.ID, st.LastError)
	}
	m.saveStatus(st)
	return nil
}

func (m *Manager) saveStatus(st *Status) {
	m.smu.Lock()
	m.status[st.ID] = st
	m.smu.Unlock()
}

func (m *Manager) fetch(ctx context.Context, d config.Device) ([]byte, error) {
	method := strings.ToUpper(d.Method)
	if method == "" {
		method = http.MethodGet
	}
	headers := map[string]string{}
	for k, v := range d.Headers {
		headers[k] = v
	}
	req := httpengine.Request{
		Method:       method,
		URL:          d.URL,
		Headers:      headers,
		TimeoutMs:    d.Timeout() * 1000,
		MaxBodyBytes: maxBodyBytes,
	}
	if method == http.MethodPost && d.Body != "" {
		req.Body = d.Body
		req.ContentType = "application/json"
	}
	res := m.engine.Do(ctx, req)
	if res.Status < 200 || res.Status >= 300 {
		if res.Status == 0 {
			if res.Error == "" {
				res.Error = "request failed"
			}
			return nil, errors.New(res.Error)
		}
		return nil, fmt.Errorf("HTTP %d", res.Status)
	}
	if res.Error != "" {
		return nil, errors.New(res.Error)
	}
	return []byte(res.Body), nil
}

func (m *Manager) findControl(deviceID, controlID string) (config.Device, *config.Control, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for i := range m.cfg.Devices {
		if m.cfg.Devices[i].ID != deviceID {
			continue
		}
		d := m.cfg.Devices[i]
		for j := range d.Controls {
			if d.Controls[j].ID == controlID {
				ctrl := d.Controls[j]
				return d, &ctrl, nil
			}
		}
		return config.Device{}, nil, fmt.Errorf("%w %q on device %q", ErrUnknownControl, controlID, deviceID)
	}
	return config.Device{}, nil, fmt.Errorf("%w %q", ErrUnknownDevice, deviceID)
}

// SetControl sends the on/off HTTP command for a device control and
// optimistically publishes the new state to the control topic.
func (m *Manager) SetControl(deviceID, controlID string, on bool) error {
	d, ctrl, err := m.findControl(deviceID, controlID)
	if err != nil {
		return err
	}
	cmd := ctrl.On
	if !on {
		cmd = ctrl.Off
	}
	if cmd == nil {
		direction := "off"
		if on {
			direction = "on"
		}
		return fmt.Errorf("%w: %s.%s %s", ErrCommandMissing, deviceID, controlID, direction)
	}
	if err := m.sendControl(d, *cmd, on); err != nil {
		werr := fmt.Errorf("control %s: %w", controlID, err)
		m.noteControlError(deviceID, werr)
		m.log.Warnf("device %s: %v", deviceID, werr)
		return werr
	}
	topic := ctrl.TopicFor(d.ID)
	if m.store != nil {
		m.store.Set(topic, on, "device:"+d.ID)
	}
	m.recordControlState(d.ID, ctrl.ID, topic, on)
	return nil
}

func (m *Manager) sendControl(d config.Device, cmd config.ControlCommand, value bool) error {
	rawURL, err := cmd.URLFor(d.URL, value)
	if err != nil {
		return err
	}
	method := cmd.HTTPMethod()
	headers := map[string]string{}
	for k, v := range d.Headers {
		headers[k] = v
	}
	body := ""
	if method == http.MethodPost {
		body = config.ExpandControlTemplate(cmd.Body, value)
	}
	req := httpengine.Request{
		Method:       method,
		URL:          rawURL,
		Headers:      headers,
		TimeoutMs:    d.Timeout() * 1000,
		MaxBodyBytes: maxBodyBytes,
	}
	if body != "" {
		req.Body = body
		req.ContentType = "application/json"
	}
	for k, v := range cmd.Headers {
		req.Headers[k] = config.ExpandControlTemplate(v, value)
	}
	res := m.engine.Do(context.Background(), req)
	if res.Status < 200 || res.Status >= 300 {
		if res.Status == 0 {
			if res.Error == "" {
				res.Error = "request failed"
			}
			return errors.New(res.Error)
		}
		return fmt.Errorf("HTTP %d", res.Status)
	}
	if res.Error != "" {
		return errors.New(res.Error)
	}
	return nil
}

func (m *Manager) ensureStatusLocked(deviceID string) *Status {
	st, ok := m.status[deviceID]
	if !ok || st == nil {
		st = &Status{
			ID:            deviceID,
			Values:        map[string]any{},
			Topics:        map[string]string{},
			Controls:      map[string]any{},
			ControlTopics: map[string]string{},
		}
		m.status[deviceID] = st
	}
	if st.Values == nil {
		st.Values = map[string]any{}
	}
	if st.Topics == nil {
		st.Topics = map[string]string{}
	}
	if st.Controls == nil {
		st.Controls = map[string]any{}
	}
	if st.ControlTopics == nil {
		st.ControlTopics = map[string]string{}
	}
	return st
}

func (m *Manager) recordControlState(deviceID, controlID, topic string, on bool) {
	m.smu.Lock()
	defer m.smu.Unlock()
	st := m.ensureStatusLocked(deviceID)
	st.Controls[controlID] = on
	st.ControlTopics[controlID] = topic
	if strings.HasPrefix(st.LastError, "control "+controlID+":") {
		st.LastError = ""
	}
}

func (m *Manager) noteControlError(deviceID string, err error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	st := m.ensureStatusLocked(deviceID)
	st.LastError = err.Error()
}

// controlBool normalizes relay readback values to a boolean state.
func controlBool(v any) (bool, bool) {
	switch typed := v.(type) {
	case bool:
		return typed, true
	case float64:
		return typed != 0, true
	case int:
		return typed != 0, true
	case string:
		s := strings.ToLower(strings.TrimSpace(typed))
		switch s {
		case "1", "true", "on", "yes", "up", "open", "connected":
			return true, true
		case "0", "false", "off", "no", "down", "closed", "disconnected", "":
			return false, true
		}
		if f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64); err == nil {
			return f != 0, true
		}
	}
	return false, false
}
