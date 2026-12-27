package state

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func withClock(t *testing.T, clock *int64) {
	t.Helper()
	prev := nowMillis
	nowMillis = func() int64 { return *clock }
	t.Cleanup(func() { nowMillis = prev })
}

func TestOpenHistoryRoundTrip(t *testing.T) {
	clock := int64(1_000_000)
	withClock(t, &clock)
	path := filepath.Join(t.TempDir(), "history.jsonl")
	opts := PersistOptions{Path: path, MaxSamples: 5, MaxBytes: 4096}

	s, err := OpenHistory(opts)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	s.Set("sensor.t", 21.5, "device:kitchen")
	clock += 1000
	s.Set("sensor.t", 22.25, "device:kitchen")
	clock += 1000
	s.Set("router.wan.up", true, "collector")
	clock += 1000
	s.Set("router.name", "router", "config")
	if err := s.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	reopened, err := OpenHistory(opts)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()

	if v, ok := reopened.Get("sensor.t"); !ok || v != 22.25 {
		t.Fatalf("sensor.t = %v (ok=%v)", v, ok)
	}
	if v, ok := reopened.Get("router.wan.up"); !ok || v != true {
		t.Fatalf("router.wan.up = %v (ok=%v)", v, ok)
	}
	if v, ok := reopened.Get("router.name"); !ok || v != "router" {
		t.Fatalf("router.name = %v (ok=%v)", v, ok)
	}
	if e, ok := reopened.Entry("sensor.t"); !ok || e.Source != "device:kitchen" {
		t.Fatalf("sensor.t entry = %+v (ok=%v)", e, ok)
	}
	series := reopened.Series("sensor.t")
	if len(series) != 2 || series[0].Value != 21.5 || series[1].Value != 22.25 {
		t.Fatalf("series = %+v", series)
	}
	if got := reopened.Series("router.name"); len(got) != 0 {
		t.Fatalf("non-numeric topic must not have samples: %+v", got)
	}

	// Re-setting the same value must not grow the log.
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Set("sensor.t", 22.25, "device:kitchen") {
		t.Fatal("unchanged value reported as changed")
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if after.Size() != before.Size() {
		t.Fatalf("log grew on unchanged value: %d -> %d", before.Size(), after.Size())
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("history log permissions = %v", info.Mode().Perm())
		}
	}
}

func TestOpenHistoryRetentionCompactionAndCorruption(t *testing.T) {
	base := int64(10_000_000_000)
	clock := base
	withClock(t, &clock)
	path := filepath.Join(t.TempDir(), "history.jsonl")
	opts := PersistOptions{Path: path, MaxSamples: 3, MaxAge: 5 * time.Minute, MaxBytes: 4096}

	s, err := OpenHistory(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		s.Set("sensor.h", float64(i), "test")
		clock += 60_000
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Append a corrupt line: it must be ignored on load.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{not json\n{\"topic\":\"partial\"\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	reopened, err := OpenHistory(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	series := reopened.Series("sensor.h")
	if len(series) != 3 {
		t.Fatalf("series length = %d, want 3: %+v", len(series), series)
	}
	for _, sample := range series {
		if sample.TS < clock-int64((5*time.Minute).Milliseconds()) {
			t.Fatalf("expired sample kept: %+v (now=%d)", sample, clock)
		}
	}
	if series[2].Value != 9 {
		t.Fatalf("last sample = %+v", series[2])
	}
	// The log is compacted after load: only the retained samples plus the
	// current-value line remain, and the corrupt lines are gone.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := countLines(raw); got > 4 {
		t.Fatalf("log was not compacted, %d lines:\n%s", got, raw)
	}

	// Deleted topics must not come back after a restart.
	reopened.Delete("sensor.h")
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenHistory(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if _, ok := again.Get("sensor.h"); ok {
		t.Fatal("deleted topic restored")
	}
	if len(again.Series("sensor.h")) != 0 {
		t.Fatal("deleted series restored")
	}
}

func TestOpenHistoryCompactsLargeLog(t *testing.T) {
	clock := int64(50_000_000)
	withClock(t, &clock)
	path := filepath.Join(t.TempDir(), "history.jsonl")
	opts := PersistOptions{Path: path, MaxSamples: 10, MaxBytes: 4096}
	s, err := OpenHistory(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 400; i++ {
		clock += 500
		s.Set("sensor.busy", float64(i), "test")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Compaction must keep the log far smaller than the 400 appended records
	// (which would be roughly 25 KB uncompressed).
	if info.Size() > 8<<10 {
		t.Fatalf("log was not compacted: %d bytes", info.Size())
	}
	reopened, err := OpenHistory(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	series := reopened.Series("sensor.busy")
	if len(series) != 10 || series[9].Value != 399 {
		t.Fatalf("series after compaction = %+v", series)
	}
}

func TestSetLimitsTrimsAndCompacts(t *testing.T) {
	clock := int64(20_000_000)
	withClock(t, &clock)
	path := filepath.Join(t.TempDir(), "history.jsonl")
	opts := PersistOptions{Path: path, MaxSamples: 20, MaxBytes: 64 << 10}
	s, err := OpenHistory(opts)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		clock += 1000
		s.Set("sensor.p", float64(i), "test")
	}
	s.SetLimits(3, 3*time.Second)
	if got := len(s.Series("sensor.p")); got != 3 {
		t.Fatalf("series length after SetLimits = %d, want 3", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenHistory(PersistOptions{Path: path, MaxSamples: 20, MaxBytes: 64 << 10})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	series := reopened.Series("sensor.p")
	if len(series) != 3 || series[2].Value != 11 {
		t.Fatalf("persisted series after SetLimits = %+v", series)
	}
}

func countLines(b []byte) int {
	n := 0
	for _, c := range b {
		if c == '\n' {
			n++
		}
	}
	return n
}
