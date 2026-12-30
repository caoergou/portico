package gateway

import (
	"encoding/json"
	"math/big"
	"strings"

	"github.com/caoergou/tollarch/internal/meter"
)

// minCacheReports is how many requests must have reported their cached input
// before the share of it says something.
const minCacheReports = 5

type sessionHealth struct {
	DiagnosticModel   string        `json:"diagnostic_model,omitempty"`
	ContextCliff      *sessionCliff `json:"context_cliff,omitempty"`
	TotalTurns        int           `json:"total_turns"`
	SampleCoverage    *float64      `json:"sample_coverage"`
	CacheHealth       string        `json:"cache_health"`
	CacheHealthReason string        `json:"cache_health_reason,omitempty"`
	// Historical savings do not establish an achievable alternative hit rate.
	EstimatedExtraMicrodollars map[string]int64 `json:"estimated_extra_microdollars"`

	cached, tokens big.Int
	lastModel      sessionModel
	recent         [8]sessionSample
	consecutive    int
}

type sessionModel struct{ supplier, upstream string }
type sessionSample struct {
	total, read int64
	paired      bool
}

// Apply the channel normalization once per attempt. Only the final attempt
// can supply the request's pair, and only after retries with no usage.
func (s *sessionTotals) sample(usage []meter.Dim, input, read *float64, zero, invalid bool) sessionSample {
	if zero && read == nil && !invalid {
		usage = append(usage, meter.Dim{Dim: "cache_read_tokens"})
	}
	var report channelStats
	report.addCacheUsage(usage)
	s.CacheReports += report.CacheReports
	if invalid || input == nil || report.pairedInput > 1<<53-1 {
		return sessionSample{}
	}
	if report.CacheInputReports == 0 {
		total := *input
		for _, d := range usage {
			if d.Dim == "cache_write_tokens" {
				total += d.Quantity
			}
		}
		return sessionSample{total: int64(total)}
	}
	return sessionSample{total: int64(report.pairedInput), read: int64(report.pairedCached), paired: report.pairedInput > 0}
}

func (s *sessionTotals) observeSample(model sessionModel, sample sessionSample) {
	if s.lastModel != model || !sample.paired || model.upstream == "" {
		s.consecutive = 0
	}
	if !sample.paired {
		return
	}
	s.CacheInputReports++
	s.cached.Add(&s.cached, big.NewInt(sample.read))
	s.tokens.Add(&s.tokens, big.NewInt(sample.total))
	if model.upstream == "" {
		return
	}
	s.lastModel = model
	if s.consecutive == len(s.recent) {
		copy(s.recent[:], s.recent[1:])
	} else {
		s.consecutive++
	}
	s.recent[s.consecutive-1] = sample
}

func windowHitRate(turns []sessionSample) *big.Rat {
	// Eight safe-integer counts fit in int64. Whole sessions need wider sums.
	var cached, total int64
	for _, t := range turns {
		cached += t.read
		total += t.total
	}
	return big.NewRat(cached, total)
}

func (s *sessionTotals) finishHealth() {
	s.TotalTurns = s.Requests
	if s.Requests > 0 {
		coverage := float64(s.CacheInputReports) / float64(s.Requests)
		s.SampleCoverage = &coverage
	}
	s.CacheHealth, s.CacheHealthReason = "insufficient", ""
	if s.CacheInputReports == 0 {
		return
	}
	rate := new(big.Rat).SetFrac(&s.cached, &s.tokens)
	fraction, _ := rate.Float64()
	s.CacheInputFraction = &fraction
	if s.CacheInputReports < minCacheReports {
		return
	}
	s.CacheHealth = "normal"
	if rate.Cmp(big.NewRat(2, 5)) < 0 {
		s.CacheHealth, s.CacheHealthReason = "degraded", "low_hit_rate"
	} else if s.consecutive == len(s.recent) {
		previous, latest := windowHitRate(s.recent[:5]), windowHitRate(s.recent[5:])
		if previous.Sub(previous, latest).Cmp(big.NewRat(3, 10)) >= 0 {
			s.CacheHealth, s.CacheHealthReason = "degraded", "sudden_drop"
		}
	}
}

type sessionCliff struct {
	Status          string `json:"status"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	ThresholdTokens int64  `json:"threshold_tokens"`
}

func (t sessionSample) contextCliff(raw json.RawMessage, label string) *sessionCliff {
	var threshold int64
	if len(raw) == 0 || json.Unmarshal(raw, &threshold) != nil || threshold <= 0 || threshold > 1<<53-1 ||
		strings.TrimSpace(label) == "" || t.total*20 < threshold*17 {
		return nil
	}
	status := "approaching"
	if t.total >= threshold {
		status = "triggered"
	}
	return &sessionCliff{Status: status, Model: label, InputTokens: t.total, ThresholdTokens: threshold}
}
