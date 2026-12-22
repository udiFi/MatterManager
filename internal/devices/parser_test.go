package devices

import (
	"testing"

	"router-matter/internal/config"
)

func fptr(v float64) *float64 { return &v }

func TestParseJSONPath(t *testing.T) {
	body := []byte(`{"data":{"sensors":[{"t":21.5},{"t":22}]},"ok":true}`)
	cases := []struct {
		path string
		want any
	}{
		{"data.sensors[0].t", 21.5},
		{"$.data.sensors.1.t", 22.0},
		{"data.sensors[1].t", 22.0},
		{"ok", true},
	}
	for _, c := range cases {
		got, err := Parse(body, &config.Sensor{Format: "json", Path: c.path})
		if err != nil {
			t.Fatalf("%s: %v", c.path, err)
		}
		if got != c.want {
			t.Errorf("%s: got %v (%T), want %v", c.path, got, got, c.want)
		}
	}
}

func TestParseJSONMissing(t *testing.T) {
	if _, err := Parse([]byte(`{"a":1}`), &config.Sensor{Format: "json", Path: "b.c"}); err == nil {
		t.Fatal("expected error for missing path")
	}
	if _, err := Parse([]byte(`not json`), &config.Sensor{Format: "json", Path: "a"}); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestParseJSONCoercion(t *testing.T) {
	body := []byte(`{"t":"21,5","n":3}`)
	sn := &config.Sensor{Format: "json", Path: "t", Scale: 2, Offset: 1, Fraction: 1}
	got, err := Parse(body, sn)
	if err != nil {
		t.Fatal(err)
	}
	if got != 44.0 {
		t.Errorf("got %v, want 44", got)
	}
	sn = &config.Sensor{Format: "json", Path: "n", Min: fptr(10)}
	if got, _ := Parse(body, sn); got != 10.0 {
		t.Errorf("min clamp: got %v, want 10", got)
	}
	sn = &config.Sensor{Format: "json", Path: "n", Max: fptr(2)}
	if got, _ := Parse(body, sn); got != 2.0 {
		t.Errorf("max clamp: got %v, want 2", got)
	}
}

func TestParseTextDelimiters(t *testing.T) {
	body := []byte("temp\t23.5\nhum\t41\nname\tliving room\n")
	cases := []struct {
		sn   config.Sensor
		want any
	}{
		{config.Sensor{Format: "text", Line: 1, Delimiter: "tab", Index: 1}, 23.5},
		{config.Sensor{Format: "text", Line: 2, Delimiter: `\t`, Index: 1}, 41.0},
		{config.Sensor{Format: "text", Line: 3, Delimiter: "tab", Index: 1}, "living room"},
		{config.Sensor{Format: "text", Line: 1, Delimiter: "tab", Index: 0}, "temp"},
	}
	for i, c := range cases {
		got, err := Parse(body, &c.sn)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if got != c.want {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestParseTextSpaceAndRegex(t *testing.T) {
	body := []byte("temperature: 23.5 C humidity: 41 %")
	got, err := Parse(body, &config.Sensor{Format: "text", Regex: `temperature:\s*([0-9.]+)`})
	if err != nil {
		t.Fatal(err)
	}
	if got != 23.5 {
		t.Errorf("regex: got %v, want 23.5", got)
	}
	got, err = Parse([]byte("23.5 41 80"), &config.Sensor{Format: "text", Delimiter: "space", Index: 2})
	if err != nil {
		t.Fatal(err)
	}
	if got != 80.0 {
		t.Errorf("space: got %v, want 80", got)
	}
}

func TestParseTextErrors(t *testing.T) {
	if _, err := Parse([]byte("a b"), &config.Sensor{Format: "text", Delimiter: "space", Index: 5}); err == nil {
		t.Fatal("expected index error")
	}
	if _, err := Parse([]byte("a\nb"), &config.Sensor{Format: "text", Line: 9}); err == nil {
		t.Fatal("expected line error")
	}
	if _, err := Parse([]byte("abc"), &config.Sensor{Format: "text", Regex: `\d+`}); err == nil {
		t.Fatal("expected regex mismatch error")
	}
}

func TestParseWholeText(t *testing.T) {
	got, err := Parse([]byte(" hello world \n"), &config.Sensor{Format: "text"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "hello world" {
		t.Errorf("got %q", got)
	}
}
