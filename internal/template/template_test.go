package template

import (
	"reflect"
	"strconv"
	"testing"

	"router-matter/internal/state"
)

func TestRenderResolvesContextAndStore(t *testing.T) {
	st := state.New()
	st.Set("router.system.hostname", "router-1", "test")
	st.Set("state.rule", "on", "test")
	st.Set("sensor.temp", 21.5, "test")
	ctx := Context{
		Value:   map[string]any{"name": "kitchen", "items": []any{"a", "b"}},
		Prev:    map[string]any{"name": "hall"},
		Topic:   "sensor.motion",
		Params:  map[string]any{"level": 3},
		Trigger: "collector",
		Action:  "notify",
		OnOff:   true,
		Store:   st,
	}
	cases := []struct {
		tmpl string
		want string
	}{
		{"plain text", "plain text"},
		{"{{value.name}}", "kitchen"},
		{"{{value.items.1}}", "b"},
		{"{{prev.name}}", "hall"},
		{"{{params.level}}", "3"},
		{"{{topic}}", "sensor.motion"},
		{"{{topic.sensor.temp}}", "21.5"},
		{"{{router.system.hostname}}", "router-1"},
		{"{{state.rule}}", "on"},
		{"{{trigger}}", "collector"},
		{"{{action}}", "notify"},
		{"{{onOff}}", "true"},
		{"{{value.missing.key}}", ""},
		{"{{unknown.name}}", ""},
		{"x={{value.name}},y={{prev.name}}", "x=kitchen,y=hall"},
	}
	for _, tc := range cases {
		if got := Render(tc.tmpl, ctx); got != tc.want {
			t.Errorf("Render(%q) = %q, want %q", tc.tmpl, got, tc.want)
		}
	}
}

func TestRenderFilters(t *testing.T) {
	cases := []struct {
		tmpl  string
		value any
		want  string
	}{
		{"{{value|upper}}", "hello", "HELLO"},
		{"{{value|lower}}", "HeLLo", "hello"},
		{"{{value|urlencode}}", "a b&c", "a+b%26c"},
		{"{{value|shellquote}}", "it's", `'it'\''s'`},
		{"{{value|bool01}}", true, "1"},
		{"{{value|bool01}}", "off", "0"},
		{"{{value|bool10}}", true, "0"},
		{"{{value|bool10}}", false, "1"},
		{"{{value|not}}", true, "false"},
		{"{{value|not}}", "", "true"},
		{"{{value|default:fallback}}", nil, "fallback"},
		{"{{value|default:fallback}}", "", "fallback"},
		{"{{value|default:fallback}}", "x", "x"},
		{"{{value|round:2}}", 3.14159, "3.14"},
		{"{{value|round:0|int}}", 2.6, "3"},
		{"{{value|scale:0.1}}", 25, "2.5"},
		{"{{value|int}}", 3.9, "3"},
		{"{{value|json}}", map[string]any{"a": 1}, `{"a":1}`},
		{"{{value|upper|default:none}}", "ok", "OK"},
	}
	for _, tc := range cases {
		ctx := Context{Value: tc.value}
		if got := Render(tc.tmpl, ctx); got != tc.want {
			t.Errorf("Render(%q) with %#v = %q, want %q", tc.tmpl, tc.value, got, tc.want)
		}
	}
}

func TestRenderAnyDoesNotMutateInput(t *testing.T) {
	ctx := Context{Value: map[string]any{"x": 2.0}, Action: "act"}
	in := map[string]any{
		"s":    "v={{value.x}}",
		"list": []any{"{{value.x}}", 5.0, map[string]any{"k": "{{action}}"}},
	}
	out, ok := RenderAny(in, ctx).(map[string]any)
	if !ok {
		t.Fatal("RenderAny did not return a map")
	}
	if out["s"] != "v=2" {
		t.Errorf("rendered string = %v", out["s"])
	}
	list, _ := out["list"].([]any)
	if len(list) != 3 || list[0] != "2" || list[1] != 5.0 {
		t.Fatalf("rendered list = %#v", out["list"])
	}
	if nested, _ := list[2].(map[string]any); nested["k"] != "act" {
		t.Errorf("rendered nested map = %#v", list[2])
	}
	if in["s"] != "v={{value.x}}" {
		t.Errorf("input map was mutated: %v", in["s"])
	}
	origList := in["list"].([]any)
	if origList[0] != "{{value.x}}" {
		t.Errorf("input slice was mutated: %v", origList[0])
	}
}

func TestCoerce(t *testing.T) {
	cases := []struct {
		in   string
		want any
	}{
		{"true", true},
		{"false", false},
		{"null", nil},
		{"42", float64(42)},
		{"3.5", 3.5},
		{" 7 ", float64(7)},
		{`{"a":1}`, map[string]any{"a": float64(1)}},
		{`[1,2]`, []any{float64(1), float64(2)}},
		{"hello", "hello"},
		{"", ""},
		{"  padded  ", "  padded  "},
		{"{not json}", "{not json}"},
	}
	for _, tc := range cases {
		if got := Coerce(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Coerce(%q) = %#v (%T), want %#v", tc.in, got, got, tc.want)
		}
	}
}

func TestResolveEnvAndTime(t *testing.T) {
	t.Setenv("RM_TEMPLATE_TEST", "ok")
	if got := Render("{{env.RM_TEMPLATE_TEST}}", Context{}); got != "ok" {
		t.Fatalf("env lookup = %q", got)
	}
	if got := Render("{{now}}", Context{}); got == "" {
		t.Error("now rendered empty")
	} else if _, err := strconv.ParseInt(got, 10, 64); err != nil {
		t.Errorf("now = %q, want unix millis: %v", got, err)
	}
	if got := Render("{{unix}}", Context{}); got == "" {
		t.Error("unix rendered empty")
	} else if _, err := strconv.ParseInt(got, 10, 64); err != nil {
		t.Errorf("unix = %q, want seconds: %v", got, err)
	}
	if got := Render("{{iso}}", Context{}); len(got) < 20 {
		t.Errorf("iso = %q, want RFC3339 timestamp", got)
	}
}
