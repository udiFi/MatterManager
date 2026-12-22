// Package relays implements the Relay Engine: it exposes writable device
// controls, toggles them and switches groups of relays together.
package relays

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"router-matter/internal/config"
	"router-matter/internal/devices"
	"router-matter/internal/logging"
	"router-matter/internal/platform"
	"router-matter/internal/state"
)

var (
	ErrUnknownRelay = errors.New("unknown relay")
	ErrUnknownGroup = errors.New("unknown relay group")
	ErrInvalidGroup = errors.New("invalid relay group")
)

// RelayInfo is one writable control with its live state.
type RelayInfo struct {
	Device     string `json:"device"`
	DeviceName string `json:"deviceName,omitempty"`
	Control    string `json:"control"`
	Name       string `json:"name,omitempty"`
	Type       string `json:"type"`
	Topic      string `json:"topic"`
	Value      any    `json:"value"`
	Known      bool   `json:"known"`
	On         bool   `json:"on"`
	Readback   bool   `json:"readback"`
	RoomID     string `json:"roomId,omitempty"`
}

// MemberResult is the outcome for one relay of a group.
type MemberResult struct {
	Device  string `json:"device"`
	Control string `json:"control"`
	OK      bool   `json:"ok"`
	Value   bool   `json:"value"`
	Error   string `json:"error,omitempty"`
}

// GroupResult is returned after switching a relay group.
type GroupResult struct {
	GroupID string         `json:"groupId"`
	Value   bool           `json:"value"`
	OK      bool           `json:"ok"`
	Results []MemberResult `json:"results"`
}

// Engine coordinates relay access.
type Engine struct {
	mu      sync.RWMutex
	cfg     *config.Config
	store   *state.Store
	devices *devices.Manager
	storeDB *platform.Store
	log     *logging.Logger
}

func New(cfg *config.Config, st *state.Store, dev *devices.Manager, db *platform.Store, log *logging.Logger) *Engine {
	if log == nil {
		log = logging.New(logging.NewSink(logging.LevelError), "relays")
	}
	return &Engine{cfg: cfg, store: st, devices: dev, storeDB: db, log: log}
}

func (e *Engine) UpdateConfig(cfg *config.Config) {
	e.mu.Lock()
	e.cfg = cfg
	e.mu.Unlock()
}

func (e *Engine) config() *config.Config {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.cfg
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "1", "true", "on", "up", "yes", "open", "connected":
			return true
		}
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	}
	return false
}

// List returns every configured control with current state.
func (e *Engine) List() []RelayInfo {
	cfg := e.config()
	if cfg == nil {
		return []RelayInfo{}
	}
	var meta map[string]platform.DeviceMeta
	if e.storeDB != nil {
		meta = e.storeDB.Snapshot().DeviceMeta
	}
	out := make([]RelayInfo, 0)
	for i := range cfg.Devices {
		d := &cfg.Devices[i]
		for j := range d.Controls {
			c := &d.Controls[j]
			topic := c.TopicFor(d.ID)
			val, known := e.store.Get(topic)
			info := RelayInfo{
				Device: d.ID, DeviceName: d.Name, Control: c.ID, Name: c.Name, Type: c.Type,
				Topic: topic, Value: val, Known: known, On: truthy(val), Readback: c.Read != nil,
			}
			if meta != nil {
				info.RoomID = meta[d.ID].RoomID
			}
			out = append(out, info)
		}
	}
	return out
}

func (e *Engine) findControl(deviceID, controlID string) (*config.Device, *config.Control) {
	cfg := e.config()
	if cfg == nil {
		return nil, nil
	}
	for i := range cfg.Devices {
		if cfg.Devices[i].ID != deviceID {
			continue
		}
		for j := range cfg.Devices[i].Controls {
			if cfg.Devices[i].Controls[j].ID == controlID {
				return &cfg.Devices[i], &cfg.Devices[i].Controls[j]
			}
		}
		return &cfg.Devices[i], nil
	}
	return nil, nil
}

// Set switches one relay.
func (e *Engine) Set(deviceID, controlID string, on bool) error {
	if e.devices == nil {
		return fmt.Errorf("devices are not available")
	}
	_, ctrl := e.findControl(deviceID, controlID)
	if ctrl == nil {
		dev, _ := e.findControl(deviceID, "")
		if dev == nil {
			return fmt.Errorf("%w: %s.%s", ErrUnknownRelay, deviceID, controlID)
		}
		return fmt.Errorf("%w: %s.%s", ErrUnknownRelay, deviceID, controlID)
	}
	if err := e.devices.SetControl(deviceID, controlID, on); err != nil {
		return err
	}
	e.log.Infof("relay %s.%s -> %v", deviceID, controlID, on)
	return nil
}

// Toggle flips one relay based on its last known topic value.
func (e *Engine) Toggle(deviceID, controlID string) (bool, error) {
	_, ctrl := e.findControl(deviceID, controlID)
	if ctrl == nil {
		return false, fmt.Errorf("%w: %s.%s", ErrUnknownRelay, deviceID, controlID)
	}
	cur, _ := e.store.Get(ctrl.TopicFor(deviceID))
	next := !truthy(cur)
	if err := e.Set(deviceID, controlID, next); err != nil {
		return next, err
	}
	return next, nil
}

// ValidateGroup checks a group definition and assigns timestamps.
func (e *Engine) ValidateGroup(g *platform.RelayGroup) error {
	if g == nil {
		return fmt.Errorf("%w: empty", ErrInvalidGroup)
	}
	if !platform.ValidID(g.ID) {
		return fmt.Errorf("%w: id must match [a-zA-Z0-9._-]", ErrInvalidGroup)
	}
	if strings.TrimSpace(g.Name) == "" {
		g.Name = g.ID
	}
	if len(g.Members) == 0 {
		return fmt.Errorf("%w: at least one member required", ErrInvalidGroup)
	}
	seen := map[string]bool{}
	for _, m := range g.Members {
		dev, ctrl := e.findControl(m.Device, m.Control)
		if dev == nil {
			return fmt.Errorf("%w: unknown device %q", ErrInvalidGroup, m.Device)
		}
		if ctrl == nil {
			return fmt.Errorf("%w: unknown control %q on device %q", ErrInvalidGroup, m.Control, m.Device)
		}
		key := m.Device + "\x00" + m.Control
		if seen[key] {
			return fmt.Errorf("%w: duplicate member %s.%s", ErrInvalidGroup, m.Device, m.Control)
		}
		seen[key] = true
	}
	return nil
}

// Groups returns configured relay groups.
func (e *Engine) Groups() []platform.RelayGroup {
	if e.storeDB == nil {
		return []platform.RelayGroup{}
	}
	groups := e.storeDB.Snapshot().RelayGroups
	if groups == nil {
		return []platform.RelayGroup{}
	}
	return groups
}

// CreateGroup validates and stores a new group.
func (e *Engine) CreateGroup(g platform.RelayGroup) (platform.RelayGroup, error) {
	if g.ID == "" {
		g.ID = platform.NewID("grp")
	}
	if err := e.ValidateGroup(&g); err != nil {
		return g, err
	}
	now := time.Now().UnixMilli()
	g.CreatedAt, g.UpdatedAt = now, now
	err := e.storeDB.Update(func(d *platform.Data) error {
		for _, existing := range d.RelayGroups {
			if existing.ID == g.ID {
				return fmt.Errorf("relay group %q already exists", g.ID)
			}
		}
		d.RelayGroups = append(d.RelayGroups, g)
		return nil
	})
	return g, err
}

// UpdateGroup replaces a group definition.
func (e *Engine) UpdateGroup(id string, g platform.RelayGroup) (platform.RelayGroup, error) {
	g.ID = id
	if err := e.ValidateGroup(&g); err != nil {
		return g, err
	}
	var out platform.RelayGroup
	now := time.Now().UnixMilli()
	err := e.storeDB.Update(func(d *platform.Data) error {
		for i := range d.RelayGroups {
			if d.RelayGroups[i].ID != id {
				continue
			}
			g.CreatedAt = d.RelayGroups[i].CreatedAt
			g.UpdatedAt = now
			d.RelayGroups[i] = g
			out = g
			return nil
		}
		return fmt.Errorf("%w: %s", ErrUnknownGroup, id)
	})
	return out, err
}

// DeleteGroup removes a group.
func (e *Engine) DeleteGroup(id string) error {
	return e.storeDB.Update(func(d *platform.Data) error {
		for i := range d.RelayGroups {
			if d.RelayGroups[i].ID == id {
				d.RelayGroups = append(d.RelayGroups[:i], d.RelayGroups[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("%w: %s", ErrUnknownGroup, id)
	})
}

// SwitchGroup turns all member relays on or off. When on is nil the group's
// current state is derived from its first member and inverted.
func (e *Engine) SwitchGroup(id string, on *bool) (GroupResult, error) {
	var group *platform.RelayGroup
	for _, g := range e.Groups() {
		if g.ID == id {
			copied := g
			group = &copied
			break
		}
	}
	if group == nil {
		return GroupResult{}, fmt.Errorf("%w: %s", ErrUnknownGroup, id)
	}
	target := false
	if on != nil {
		target = *on
	} else {
		first := group.Members[0]
		_, ctrl := e.findControl(first.Device, first.Control)
		if ctrl != nil {
			cur, _ := e.store.Get(ctrl.TopicFor(first.Device))
			target = !truthy(cur)
		}
	}
	res := GroupResult{GroupID: id, Value: target, OK: true, Results: make([]MemberResult, 0, len(group.Members))}
	for _, m := range group.Members {
		item := MemberResult{Device: m.Device, Control: m.Control, Value: target}
		if err := e.Set(m.Device, m.Control, target); err != nil {
			item.Error = err.Error()
			res.OK = false
		} else {
			item.OK = true
		}
		res.Results = append(res.Results, item)
	}
	return res, nil
}

// StatusCode is a helper returning the suggested HTTP status for a group
// result (kept as a method so callers do not need to duplicate the rule).
func (r GroupResult) StatusCode() int {
	if r.OK {
		return http.StatusOK
	}
	return http.StatusBadGateway
}
