package devices

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"router-matter/internal/config"
)

// Parse extracts one sensor value from a raw device response.
func Parse(body []byte, sn *config.Sensor) (any, error) {
	format := sn.Format
	if format == "" {
		format = "json"
	}
	var raw any
	switch format {
	case "json":
		raw = extractJSON(body, sn.Path)
		if raw == nil {
			return nil, fmt.Errorf("json path %q not found", sn.Path)
		}
	case "text":
		text, err := extractText(string(body), sn)
		if err != nil {
			return nil, err
		}
		raw = text
	default:
		return nil, fmt.Errorf("unknown format %q", format)
	}
	return coerce(raw, sn)
}

func extractJSON(body []byte, path string) any {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil
	}
	tokens := splitPath(path)
	cur := doc
	for _, tok := range tokens {
		switch node := cur.(type) {
		case map[string]any:
			v, ok := node[tok]
			if !ok {
				return nil
			}
			cur = v
		case []any:
			idx, err := strconv.Atoi(tok)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		default:
			return nil
		}
	}
	return cur
}

// splitPath turns "a.b[0].c" or "$.a.0.c" into lookup tokens.
func splitPath(path string) []string {
	path = strings.TrimSpace(path)
	if path == "" || path == "$" || path == "." {
		return nil
	}
	var out []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range path {
		switch r {
		case '.', '$':
			flush()
		case '[':
			flush()
		case ']':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

var delimiterNames = map[string]string{
	"space":     " ",
	"tab":       "\t",
	"newline":   "\n",
	"line":      "\n",
	"comma":     ",",
	"semicolon": ";",
	"pipe":      "|",
	"whole":     "",
	"none":      "",
}

func resolveDelimiter(name string) string {
	name = strings.TrimSpace(name)
	if d, ok := delimiterNames[strings.ToLower(name)]; ok {
		return d
	}
	switch name {
	case `\t`:
		return "\t"
	case `\n`:
		return "\n"
	case `\r`:
		return "\r"
	}
	return name
}

func extractText(text string, sn *config.Sensor) (string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	chunk := text
	if sn.Line > 0 {
		lines := strings.Split(text, "\n")
		if sn.Line > len(lines) {
			return "", fmt.Errorf("line %d not found (response has %d lines)", sn.Line, len(lines))
		}
		chunk = lines[sn.Line-1]
	}
	if delim := resolveDelimiter(sn.Delimiter); delim != "" && delim != "whole" {
		fields := strings.Split(chunk, delim)
		idx := sn.Index
		if idx < 0 || idx >= len(fields) {
			return "", fmt.Errorf("index %d out of range (found %d fields)", idx, len(fields))
		}
		chunk = fields[idx]
	}
	chunk = strings.TrimSpace(chunk)
	if sn.Regex != "" {
		re, err := regexp.Compile(sn.Regex)
		if err != nil {
			return "", fmt.Errorf("regex: %w", err)
		}
		m := re.FindStringSubmatch(chunk)
		if m == nil {
			return "", fmt.Errorf("regex did not match")
		}
		if len(m) > 1 {
			return strings.TrimSpace(m[1]), nil
		}
		return strings.TrimSpace(m[0]), nil
	}
	return chunk, nil
}

func coerce(raw any, sn *config.Sensor) (any, error) {
	switch v := raw.(type) {
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return nil, err
		}
		return applyNumber(f, sn), nil
	case float64:
		return applyNumber(v, sn), nil
	case bool:
		return v, nil
	case nil:
		return nil, fmt.Errorf("value is empty")
	case string:
		return coerceString(v, sn), nil
	default:
		return fmt.Sprintf("%v", v), nil
	}
}

func coerceString(s string, sn *config.Sensor) any {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", "."), 64); err == nil {
		return applyNumber(f, sn)
	}
	switch strings.ToLower(s) {
	case "true", "on", "yes", "1":
		if strings.EqualFold(s, "1") {
			return applyNumber(1, sn)
		}
		return true
	case "false", "off", "no":
		return false
	}
	return s
}

func applyNumber(f float64, sn *config.Sensor) float64 {
	mul := sn.Scale
	if mul == 0 {
		mul = 1
	}
	f = f*mul + sn.Offset
	if sn.Min != nil && f < *sn.Min {
		f = *sn.Min
	}
	if sn.Max != nil && f > *sn.Max {
		f = *sn.Max
	}
	if sn.Fraction > 0 && sn.Fraction <= 6 {
		p := math.Pow(10, float64(sn.Fraction))
		f = math.Round(f*p) / p
	}
	return f
}
