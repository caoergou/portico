package gateway

import "github.com/caoergou/tollarch/internal/meter"

// channelStats accumulates normalized prompt-cache token pairing across attempts.
type channelStats struct {
	CacheReports      int
	CacheInputReports int
	CacheReadTokens   *float64
	pairedCached      float64
	pairedInput       float64
}

func (s *channelStats) addCacheUsage(dims []meter.Dim) {
	var cached, input *float64
	var written float64
	for _, d := range dims {
		if d.Quantity < 0 {
			continue
		}
		switch d.Dim {
		case "cache_read_tokens":
			cached = &d.Quantity
		case "input_tokens":
			// Protocol adapters normalize input_tokens to exclude cache reads and writes.
			input = &d.Quantity
		case "cache_write_tokens":
			written += d.Quantity
		}
	}
	if cached == nil {
		return
	}
	s.CacheReports++
	if s.CacheReadTokens == nil {
		s.CacheReadTokens = new(float64)
	}
	*s.CacheReadTokens += *cached
	if input != nil {
		s.CacheInputReports++
		s.pairedInput += *input + *cached + written
		s.pairedCached += *cached
	}
}
