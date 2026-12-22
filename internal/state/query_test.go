package state

import (
	"testing"
	"time"
)

func TestSeriesQueryRangeStatsAndDownsample(t *testing.T) {
	clock := int64(1000)
	nowMillis = func() int64 {
		clock += 10
		return clock
	}
	defer func() { nowMillis = func() int64 { return time.Now().UnixMilli() } }()

	s := New()
	// Set 100 distinct numeric samples with increasing timestamps.
	for i := 0; i < 100; i++ {
		s.Set("t", float64(i), "test")
	}
	s.Set("t", "not-a-number", "test")

	all := s.SeriesQuery("t", 0, 0, 0)
	if all.Total != 100 || len(all.Samples) != 100 || all.Stats == nil || all.Stats.Min != 0 || all.Stats.Max != 99 {
		t.Fatalf("unexpected all query: total=%d returned=%d stats=%+v", all.Total, len(all.Samples), all.Stats)
	}
	if all.Stats.Avg != 49.5 || all.Stats.First != 0 || all.Stats.Last != 99 {
		t.Fatalf("stats = %+v", all.Stats)
	}

	// Range filter using the timestamps of the first and last samples.
	from, to := all.Samples[10].TS, all.Samples[19].TS
	ranged := s.SeriesQuery("t", from, to, 0)
	if ranged.Total != 10 || len(ranged.Samples) != 10 || ranged.Stats.Min != 10 || ranged.Stats.Max != 19 {
		t.Fatalf("ranged = total %d samples %d stats %+v", ranged.Total, len(ranged.Samples), ranged.Stats)
	}

	// Downsampling to 10 points keeps the full-range stats.
	down := s.SeriesQuery("t", 0, 0, 10)
	if !down.Downsampled || len(down.Samples) != 10 || down.Returned != 10 || down.Total != 100 {
		t.Fatalf("down = %+v", down)
	}
	if down.Stats == nil || down.Stats.Min != 0 || down.Stats.Max != 99 || down.Stats.Count != 100 {
		t.Fatalf("down stats = %+v", down.Stats)
	}
	// Buckets average 0..9, 10..19, ... so the first bucket is 4.5.
	if down.Samples[0].Value != 4.5 || down.Samples[9].Value != 94.5 {
		t.Fatalf("bucket values = %v %v", down.Samples[0].Value, down.Samples[9].Value)
	}

	empty := s.SeriesQuery("missing", 0, 0, 10)
	if empty.Total != 0 || len(empty.Samples) != 0 || empty.Stats != nil {
		t.Fatalf("empty = %+v", empty)
	}

	if !s.Delete("t") {
		t.Fatal("expected Delete to report an existing topic")
	}
	if v, ok := s.Get("t"); ok || v != nil {
		t.Fatalf("topic still present: %v %v", v, ok)
	}
	if s.Delete("t") {
		t.Fatal("expected second Delete to be false")
	}
}
