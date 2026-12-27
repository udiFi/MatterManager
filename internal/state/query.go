package state

// SeriesStats summarizes the numeric samples inside a requested range.
type SeriesStats struct {
	Count int     `json:"count"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Avg   float64 `json:"avg"`
	First float64 `json:"first"`
	Last  float64 `json:"last"`
}

// SeriesResult is the response of SeriesQuery: filtered history optionally
// downsampled to at most MaxPoints buckets, plus statistics over the full
// filtered range.
type SeriesResult struct {
	Topic       string       `json:"topic"`
	Total       int          `json:"total"`
	Returned    int          `json:"returned"`
	Downsampled bool         `json:"downsampled"`
	From        int64        `json:"from,omitempty"`
	To          int64        `json:"to,omitempty"`
	Stats       *SeriesStats `json:"stats,omitempty"`
	Samples     []Sample     `json:"samples"`
}

// SeriesQuery returns the numeric history of topic between since and until
// (inclusive, 0 means unbounded). When maxPoints > 0 and more samples fall in
// the range, consecutive samples are averaged into at most maxPoints buckets.
func (s *Store) SeriesQuery(topic string, since, until int64, maxPoints int) SeriesResult {
	s.mu.RLock()
	series := s.history[topic]
	filtered := make([]Sample, 0, len(series))
	for _, sample := range series {
		if since > 0 && sample.TS < since {
			continue
		}
		if until > 0 && sample.TS > until {
			continue
		}
		filtered = append(filtered, sample)
	}
	s.mu.RUnlock()

	out := SeriesResult{Topic: topic, Total: len(filtered), From: since, To: until, Samples: []Sample{}}
	if len(filtered) == 0 {
		return out
	}
	stats := &SeriesStats{Count: len(filtered), Min: filtered[0].Value, Max: filtered[0].Value, First: filtered[0].Value, Last: filtered[len(filtered)-1].Value}
	sum := 0.0
	for _, sample := range filtered {
		sum += sample.Value
		if sample.Value < stats.Min {
			stats.Min = sample.Value
		}
		if sample.Value > stats.Max {
			stats.Max = sample.Value
		}
	}
	stats.Avg = sum / float64(len(filtered))
	out.Stats = stats

	if maxPoints <= 0 || len(filtered) <= maxPoints {
		out.Samples = filtered
		out.Returned = len(filtered)
		return out
	}
	out.Downsampled = true
	bucketSize := (len(filtered) + maxPoints - 1) / maxPoints
	for start := 0; start < len(filtered); start += bucketSize {
		end := start + bucketSize
		if end > len(filtered) {
			end = len(filtered)
		}
		total := 0.0
		for _, sample := range filtered[start:end] {
			total += sample.Value
		}
		out.Samples = append(out.Samples, Sample{
			TS:    filtered[end-1].TS,
			Value: total / float64(end-start),
		})
	}
	out.Returned = len(out.Samples)
	return out
}

// Delete removes a topic and its history. It does not emit a change event.
func (s *Store) Delete(topic string) bool {
	s.mu.Lock()
	_, existed := s.values[topic]
	delete(s.values, topic)
	delete(s.history, topic)
	if existed {
		s.updated = nowMillis()
	}
	persistent := s.persist != nil
	s.mu.Unlock()
	if existed && persistent {
		// Rewrite the log so the deleted topic does not come back after a
		// restart.
		s.compact()
	}
	return existed
}
