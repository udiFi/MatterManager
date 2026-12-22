// Package template renders "{{expr|filter:arg}}" placeholders used by actions
// and filters.
package template

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"router-matter/internal/state"
)

type Context struct {
	Value   any
	Prev    any
	Topic   string
	Params  map[string]any
	Trigger string
	Action  string
	OnOff   bool
	Store   *state.Store
}

var placeholder = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

// Render replaces all placeholders in s.
func Render(s string, ctx Context) string {
	if !strings.Contains(s, "{{") {
		return s
	}
	return placeholder.ReplaceAllStringFunc(s, func(match string) string {
		inner := placeholder.FindStringSubmatch(match)[1]
		parts := strings.Split(inner, "|")
		value := resolve(strings.TrimSpace(parts[0]), ctx)
		value = applyFilters(value, parts[1:])
		return stringify(value)
	})
}

// RenderAny renders strings recursively inside maps and slices.
func RenderAny(v any, ctx Context) any {
	switch typed := v.(type) {
	case string:
		return Render(typed, ctx)
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = RenderAny(item, ctx)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, item := range typed {
			out[k] = RenderAny(item, ctx)
		}
		return out
	default:
		return v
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
		return fmt.Sprint(typed)
	}
}

func lookup(container any, path []string) any {
	cur := container
	for _, key := range path {
		if cur == nil {
			return nil
		}
		switch node := cur.(type) {
		case map[string]any:
			cur = node[key]
		case map[string]string:
			cur = node[key]
		case []any:
			idx, err := strconv.Atoi(key)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		case state.Entry:
			cur = node.Value
		default:
			return nil
		}
	}
	return cur
}

func resolve(expr string, ctx Context) any {
	parts := strings.Split(expr, ".")
	head := parts[0]
	switch head {
	case "value":
		return lookup(ctx.Value, parts[1:])
	case "prev":
		return lookup(ctx.Prev, parts[1:])
	case "params", "param":
		return lookup(ctx.Params, parts[1:])
	case "topic":
		if len(parts) == 1 {
			return ctx.Topic
		}
		if ctx.Store != nil {
			v, _ := ctx.Store.Get(strings.Join(parts[1:], "."))
			return v
		}
		return nil
	case "state", "router", "device", "filters":
		if ctx.Store != nil {
			v, _ := ctx.Store.Get(strings.Join(parts, "."))
			return v
		}
		return nil
	case "env":
		return os.Getenv(strings.Join(parts[1:], "."))
	case "now":
		return time.Now().UnixMilli()
	case "unix":
		return time.Now().Unix()
	case "iso":
		return time.Now().UTC().Format(time.RFC3339)
	case "trigger":
		return ctx.Trigger
	case "action":
		return ctx.Action
	case "onOff":
		return ctx.OnOff
	default:
		return lookup(map[string]any{
			"value": ctx.Value, "prev": ctx.Prev, "topic": ctx.Topic,
			"params": ctx.Params, "trigger": ctx.Trigger, "action": ctx.Action, "onOff": ctx.OnOff,
		}, parts)
	}
}

func applyFilters(value any, filters []string) any {
	out := value
	for _, raw := range filters {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		name, arg, hasArg := strings.Cut(raw, ":")
		name = strings.TrimSpace(name)
		switch name {
		case "json":
			data, err := json.Marshal(out)
			if err == nil {
				out = string(data)
			} else {
				out = ""
			}
		case "bool01":
			out = boolText(out, "1", "0")
		case "bool10":
			out = boolText(out, "0", "1")
		case "not":
			b := truthy(out)
			if b {
				out = false
			} else {
				out = true
			}
		case "upper":
			out = strings.ToUpper(stringify(out))
		case "lower":
			out = strings.ToLower(stringify(out))
		case "urlencode":
			out = url.QueryEscape(stringify(out))
		case "shellquote":
			out = "'" + strings.ReplaceAll(stringify(out), "'", `'\''`) + "'"
		case "default":
			if hasArg && (out == nil || stringify(out) == "") {
				out = arg
			}
		case "round":
			digits := 0
			if hasArg {
				digits, _ = strconv.Atoi(arg)
			}
			if f, ok := number(out); ok {
				pow := math.Pow(10, float64(digits))
				out = math.Round(f*pow) / pow
			}
		case "scale":
			factor := 1.0
			if hasArg {
				factor, _ = strconv.ParseFloat(arg, 64)
			}
			if f, ok := number(out); ok {
				out = f * factor
			}
		case "int":
			if f, ok := number(out); ok {
				out = int64(f)
			}
		}
	}
	return out
}

func boolText(v any, yes, no string) string {
	if truthy(v) {
		return yes
	}
	return no
}

func truthy(v any) bool {
	switch typed := v.(type) {
	case bool:
		return typed
	case string:
		s := strings.ToLower(strings.TrimSpace(typed))
		return s == "true" || s == "1" || s == "on" || s == "yes" || s == "up"
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case nil:
		return false
	default:
		return true
	}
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

// Coerce turns rendered text into bool/number/JSON where appropriate.
func Coerce(s string) any {
	trimmed := strings.TrimSpace(s)
	switch trimmed {
	case "true":
		return true
	case "false":
		return false
	case "null":
		return nil
	}
	if trimmed != "" {
		if f, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return f
		}
	}
	if (strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}")) ||
		(strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]")) {
		var out any
		if err := json.Unmarshal([]byte(trimmed), &out); err == nil {
			return out
		}
	}
	return s
}
