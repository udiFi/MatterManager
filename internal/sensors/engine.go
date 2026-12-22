// Package sensors implements the Sensor Engine: a catalogue of configured
// device sensors with live values, calibration metadata and safe edits of the
// calibration fields in the configuration.
package sensors

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"router-matter/internal/config"
	"router-matter/internal/state"
)

// Info is one configured sensor with its current value and calibration.
type Info struct {
	Device         string   `json:"device"`
	DeviceName     string   `json:"deviceName,omitempty"`
	Sensor         string   `json:"sensor"`
	Name           string   `json:"name,omitempty"`
	Type           string   `json:"type"`
	Topic          string   `json:"topic"`
	Value          any      `json:"value,omitempty"`
	Known          bool     `json:"known"`
	TS             int64    `json:"ts,omitempty"`
	Scale          float64  `json:"scale"`
	Offset         float64  `json:"offset"`
	Min            *float64 `json:"min,omitempty"`
	Max            *float64 `json:"max,omitempty"`
	FractionDigits int      `json:"fractionDigits,omitempty"`
	Unit           string   `json:"unit,omitempty"`
}

// Patch updates calibration fields. Nil fields are left unchanged.
type Patch struct {
	Scale          *float64 `json:"scale,omitempty"`
	Offset         *float64 `json:"offset,omitempty"`
	Min            *float64 `json:"min,omitempty"`
	Max            *float64 `json:"max,omitempty"`
	FractionDigits *int     `json:"fractionDigits,omitempty"`
	Unit           *string  `json:"unit,omitempty"`
	Name           *string  `json:"name,omitempty"`
}

// Engine exposes sensor data and calibration edits.
type Engine struct {
	store *state.Store
	cfgFn func() *config.Config
}

func New(store *state.Store, cfgFn func() *config.Config) *Engine {
	return &Engine{store: store, cfgFn: cfgFn}
}

// List returns all configured sensors sorted by device and sensor id.
func (e *Engine) List() []Info {
	cfg := e.cfgFn()
	if cfg == nil {
		return []Info{}
	}
	out := make([]Info, 0)
	for i := range cfg.Devices {
		d := &cfg.Devices[i]
		for j := range d.Sensors {
			sn := &d.Sensors[j]
			topic := sn.TopicFor(d.ID)
			entry, known := e.store.Entry(topic)
			info := Info{
				Device: d.ID, DeviceName: d.Name, Sensor: sn.ID, Name: sn.Name,
				Type: sn.Type, Topic: topic, Scale: sn.Scale, Offset: sn.Offset,
				FractionDigits: sn.Fraction, Unit: sn.Unit, Known: known,
			}
			if known {
				info.Value = entry.Value
				info.TS = entry.TS
			}
			if sn.Min != nil {
				v := *sn.Min
				info.Min = &v
			}
			if sn.Max != nil {
				v := *sn.Max
				info.Max = &v
			}
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Device != out[j].Device {
			return out[i].Device < out[j].Device
		}
		return out[i].Sensor < out[j].Sensor
	})
	return out
}

// Find returns one sensor entry by device and sensor id.
func (e *Engine) Find(deviceID, sensorID string) (Info, bool) {
	for _, info := range e.List() {
		if info.Device == deviceID && info.Sensor == sensorID {
			return info, true
		}
	}
	return Info{}, false
}

// CloneConfig deep-copies a configuration for mutation.
func CloneConfig(cfg *config.Config) (*config.Config, error) {
	if cfg == nil {
		return nil, fmt.Errorf("no configuration loaded")
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var out config.Config
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	out.Path = cfg.Path
	if out.Actions == nil {
		out.Actions = map[string]*config.Action{}
	}
	return &out, nil
}

// ApplyPatch returns a validated copy of cfg with the calibration updated. The
// input config is not modified; the caller persists and reloads the result.
func (e *Engine) ApplyPatch(cfg *config.Config, deviceID, sensorID string, p Patch) (*config.Config, error) {
	if strings.TrimSpace(deviceID) == "" || strings.TrimSpace(sensorID) == "" {
		return nil, fmt.Errorf("device and sensor are required")
	}
	next, err := CloneConfig(cfg)
	if err != nil {
		return nil, err
	}
	var found *config.Sensor
	for i := range next.Devices {
		if next.Devices[i].ID != deviceID {
			continue
		}
		for j := range next.Devices[i].Sensors {
			if next.Devices[i].Sensors[j].ID == sensorID {
				found = &next.Devices[i].Sensors[j]
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("unknown sensor %q on device %q", sensorID, deviceID)
		}
		break
	}
	if found == nil {
		return nil, fmt.Errorf("unknown sensor %q on device %q", sensorID, deviceID)
	}
	if p.Scale != nil {
		found.Scale = *p.Scale
	}
	if p.Offset != nil {
		found.Offset = *p.Offset
	}
	if p.Min != nil {
		v := *p.Min
		found.Min = &v
	}
	if p.Max != nil {
		v := *p.Max
		found.Max = &v
	}
	if p.FractionDigits != nil {
		if *p.FractionDigits < 0 || *p.FractionDigits > 6 {
			return nil, fmt.Errorf("fractionDigits: must be 0..6")
		}
		found.Fraction = *p.FractionDigits
	}
	if p.Unit != nil {
		found.Unit = strings.TrimSpace(*p.Unit)
	}
	if p.Name != nil {
		found.Name = strings.TrimSpace(*p.Name)
	}
	if errs, _ := config.Validate(next); len(errs) > 0 {
		return nil, fmt.Errorf("invalid configuration: %s", strings.Join(errs, "; "))
	}
	return next, nil
}
