package gateway

import (
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/meter"
)

// The same allowlist serves members and administrators. Each step represents
// one ledger event, including all retries that preceded settlement.
type sessionCharge struct {
	sample        sessionSample // validated final-attempt evidence for the timeline
	ContextCliff  *sessionCliff `json:"context_cliff,omitempty"`
	Microdollars  *int64        `json:"microdollars"`
	Currency      string        `json:"currency,omitempty"`
	CostPending   bool          `json:"cost_pending"`
	CostEstimated bool          `json:"cost_estimated,omitempty"`
	// Charge is the verdict of memberCharge, empty when the cost is a known amount.
	Charge       string `json:"charge,omitempty"`
	attemptCount int
	evidence     []sessionDim
	Retries      int `json:"retries"`
	Failovers    int `json:"failovers"`
	// Reason names why the request did not succeed, as in the member's usage.
	Reason string `json:"reason,omitempty"`
}

type sessionTotals struct {
	sessionHealth
	Requests                 int               `json:"requests"`
	Errors                   int               `json:"errors"`
	Denied                   int               `json:"denied"`
	Retries                  int               `json:"retries"`
	Failovers                int               `json:"failovers"`
	CostMicrodollars         map[string]int64  `json:"cost_microdollars"`
	MostExpensiveRequestID   map[string]string `json:"most_expensive_request_id"`
	PendingCostRows          int               `json:"pending_cost_rows"`
	EstimatedRequests        int               `json:"estimated_requests,omitempty"`
	UnpricedRows             int               `json:"unpriced_rows"`
	LatencyMS                int64             `json:"latency_ms"`
	TTFTP50                  *int64            `json:"ttft_p50_ms"`
	CacheReports             int               `json:"cache_reports"`
	CacheInputReports        int               `json:"cache_input_reports"`
	CacheInputFraction       *float64          `json:"cache_input_fraction"`
	CacheSavingsMicrodollars map[string]int64  `json:"cache_savings_microdollars"`
	CacheSavingsPending      int               `json:"cache_savings_pending"`

	highest map[string]int64
	savings map[string]*big.Rat
	partial map[string]*big.Rat
	ttft    []int64
}

// Pointers retain the distinction between omitted fields and explicit zeros.
type sessionDim struct {
	Dim         string   `json:"dim"`
	Quantity    *float64 `json:"quantity"`
	Cost        *float64 `json:"cost"`
	Currency    string   `json:"currency"`
	UnitPrice   *float64 `json:"unit_price"`
	PriceStatus string   `json:"price_status"`
}

// Historical quotes are evidence only. Neither quantities nor prices are
// used to recalculate a settled charge.
type sessionRate struct {
	Dim       string  `json:"dim"`
	Currency  string  `json:"currency"`
	UnitPrice float64 `json:"unit_price"`
}

func (d sessionDim) knownRate() bool {
	return (d.PriceStatus == "" || d.PriceStatus == "known") && sessionCurrency(d.Currency) != "" && d.UnitPrice != nil && *d.UnitPrice >= 0
}

func sessionCurrency(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if len(code) != 3 || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
		return ""
	}
	return code
}

func (s *sessionTotals) add(ev meter.LedgerEvent) (sessionCharge, error) {
	return s.addProjected(ev, "", false)
}

func (s *sessionTotals) addProjected(ev meter.LedgerEvent, label string, admin bool) (sessionCharge, error) {
	var raw []struct {
		meter.Attempt
		// A malformed optional threshold must not hide a valid settlement.
		Threshold json.RawMessage `json:"context_threshold_tokens"`
		Evidence  []sessionDim    `json:"dims"`
	}
	var dims []sessionDim
	if ev.AttemptsJSON != "" && json.Unmarshal([]byte(ev.AttemptsJSON), &raw) != nil ||
		ev.DimsJSON != "" && json.Unmarshal([]byte(ev.DimsJSON), &dims) != nil {
		return sessionCharge{}, errors.New("invalid session ledger evidence")
	}
	// Some history contains only token columns. They can establish a hit
	// rate for a single attempt but carry no historical prices.
	annotated := len(raw) == 1 && (raw[0].CacheReadZero || len(raw[0].Threshold) > 0)
	if len(dims) == 0 && len(raw) <= 1 && (ev.CacheReadTokens != nil || annotated) {
		if ev.CacheReadTokens != nil {
			cached := float64(*ev.CacheReadTokens)
			dims = []sessionDim{{Dim: "cache_read_tokens", Quantity: &cached}}
		}
		if ev.InputTokens != nil {
			input := float64(*ev.InputTokens)
			dims = append(dims, sessionDim{Dim: "input_tokens", Quantity: &input})
		}
		if ev.CacheWriteTokens != nil {
			written := float64(*ev.CacheWriteTokens)
			dims = append(dims, sessionDim{Dim: "cache_write_tokens", Quantity: &written})
		}
	}

	step := sessionCharge{Retries: max(0, len(raw)-1), Reason: memberRefusalReason(ev.Status, ev.ErrorCode)}
	step.attemptCount, step.evidence = len(raw), dims
	attempts := make([]meter.Attempt, len(raw))
	var sample sessionSample
	model := sessionModel{ev.Plugin, ev.UpstreamModel}
	ambiguous := false
	for i, a := range raw {
		attempts[i] = a.Attempt
		// A legacy row may have only aggregate dimensions. Never pair an
		// input rate or quantity on one attempt with a read on another.
		if len(raw) == 1 && len(a.Evidence) == 0 {
			a.Evidence = dims
		}
		if i < len(raw)-1 && (len(a.Evidence) != 0 || a.CacheReadZero) {
			ambiguous = true
		}
		attempts[i].Dims, sample = s.observeUsage(a.Evidence, a.CacheReadZero)
		if ms, _, ok := attempts[i].SpeedSample(); ok && ms >= 0 {
			s.ttft = append(s.ttft, ms)
		}
	}
	row, charge := eventCharge(ev)
	step.Charge = charge
	// Only the calls tell that the client left.
	if rowCause(row) == causeCanceled {
		step.Reason = memberReasons[causeCanceled]
	}
	if len(raw) == 0 {
		_, sample = s.observeUsage(dims, false)
	} else {
		last := attempts[len(attempts)-1]
		model = sessionModel{last.SupplierID, last.UpstreamModel}
		if len(raw) == 1 && model.upstream == "" {
			model.upstream = ev.UpstreamModel
		}
		if model.supplier == "" {
			model.supplier = statsUpstreamID(last)
		}
	}
	if ambiguous || ev.Status == "pending" || ev.Status == "denied" {
		sample = sessionSample{}
	}
	step.sample = sample
	// A tool or skill has its own cost and latency but says nothing
	// about the most recent model or its cache.
	if sessionToolName(ev.Capability) == nil {
		s.observeSample(model, sample)
		if admin {
			label = model.upstream
		}
		// The list's Model can describe the first entry in the period. Keep
		// the latest step's role-safe label separate even below the threshold.
		s.DiagnosticModel = ""
		if ev.Status != "denied" && ev.Status != "pending" {
			s.DiagnosticModel = label
		}
		if len(raw) > 0 {
			step.ContextCliff = sample.contextCliff(raw[len(raw)-1].Threshold, label)
		}
		s.ContextCliff = step.ContextCliff
	}

	for i, a := range attempts {
		if statsFailoverTo(attempts, i, statsUpstreamID(a)) != "" {
			step.Failovers++
		}
	}
	s.Requests++
	s.Retries += step.Retries
	s.Failovers += step.Failovers
	s.LatencyMS += min(max(ev.LatencyMS, 0), math.MaxInt64-s.LatencyMS)
	switch eventStatus(ev.Status) {
	case "error":
		s.Errors++
	case "denied":
		s.Denied++
	}
	// What was not billed adds nothing, also when the record holds a zero: no
	// amount, no currency and no place among the most expensive.
	if charge == chargeNotBilled {
		return step, nil
	}
	amount, cur, settled := row.SettledAmount()
	if !settled {
		step.CostPending = true
		s.PendingCostRows++
		if charge == chargeUnpriced {
			s.UnpricedRows++
		}
		// Match the ledger's known subtotal, while leaving the incomplete
		// step unpriced. Attempts can repeat row evidence and never add cost.
		if ev.Status != "pending" {
			for _, d := range dims {
				code := sessionCurrency(d.Currency)
				if d.Cost != nil && *d.Cost >= 0 && code != "" && (d.PriceStatus == "" || d.PriceStatus == "known") {
					if s.partial == nil {
						s.partial = map[string]*big.Rat{}
					}
					if s.partial[code] == nil {
						s.partial[code] = new(big.Rat)
					}
					s.partial[code].Add(s.partial[code], sessionDecimal(*d.Cost))
				}
			}
		}
		return step, nil
	}
	if charge == chargeSearchFee {
		s.PendingCostRows++
	}
	step.Microdollars, step.Currency = &amount, cur
	if row.CostEstimated && charge == "" {
		step.CostEstimated = true
		s.EstimatedRequests++
	}
	if s.CostMicrodollars == nil {
		s.CostMicrodollars = map[string]int64{}
		s.MostExpensiveRequestID = map[string]string{}
		s.highest = map[string]int64{}
	}
	s.CostMicrodollars[cur] += min(amount, math.MaxInt64-s.CostMicrodollars[cur])
	if hi, ok := s.highest[cur]; !ok || amount > hi {
		s.highest[cur], s.MostExpensiveRequestID[cur] = amount, ev.RequestID
	}
	return step, nil
}

func (s *sessionTotals) observeUsage(dims []sessionDim, zero bool) ([]meter.Dim, sessionSample) {
	usage := make([]meter.Dim, 0, len(dims))
	var input, read sessionDim
	invalid := false
	for _, d := range dims {
		valid := d.Quantity != nil && *d.Quantity >= 0 && *d.Quantity <= 1<<53-1 && math.Trunc(*d.Quantity) == *d.Quantity
		if d.Dim == "input_tokens" && (!valid || input.Quantity != nil) ||
			d.Dim == "cache_read_tokens" && (!valid || read.Quantity != nil) {
			invalid = true
		}
		if !valid {
			continue
		}
		usage = append(usage, meter.Dim{Dim: d.Dim, Quantity: *d.Quantity})
		d.Currency = sessionCurrency(d.Currency)
		if !d.knownRate() {
			d.UnitPrice = nil
		}
		switch d.Dim {
		case "input_tokens":
			input = d
		case "cache_read_tokens":
			read = d
		}
	}
	invalid = invalid || (zero && read.Quantity != nil && *read.Quantity != 0)
	sample := s.sample(usage, input.Quantity, read.Quantity, zero, invalid)
	if read.Quantity == nil {
		return usage, sample
	}
	if invalid || input.UnitPrice == nil || read.UnitPrice == nil || input.Currency != read.Currency {
		s.CacheSavingsPending++
		return usage, sample
	}
	// Accumulate the historical rate difference at decimal precision. A
	// fractional microdollar can become material over many cache hits.
	if s.savings == nil {
		s.savings = map[string]*big.Rat{}
	}
	total := s.savings[read.Currency]
	if total == nil {
		total = new(big.Rat)
		s.savings[read.Currency] = total
	}
	total.Add(total, cacheSaving(*input.UnitPrice, *read.UnitPrice, *read.Quantity))
	return usage, sample
}

// cacheSaving is what reading tokens from the cache cost less than sending them
// as ordinary input. It is never negative.
func cacheSaving(inputPrice, readPrice, tokens float64) *big.Rat {
	delta := new(big.Rat).Sub(sessionDecimal(inputPrice), sessionDecimal(readPrice))
	if delta.Sign() <= 0 {
		return new(big.Rat)
	}
	return delta.Mul(delta, big.NewRat(int64(tokens), 1))
}

func (s *sessionTotals) finish() {
	slices.Sort(s.ttft)
	s.TTFTP50 = statsPercentile(s.ttft, 50)
	s.finishHealth()
	if len(s.savings) > 0 {
		s.CacheSavingsMicrodollars = make(map[string]int64, len(s.savings))
	}
	for cur, v := range s.savings {
		s.CacheSavingsMicrodollars[cur] = sessionMicro(v)
	}
	for cur, v := range s.partial {
		if s.CostMicrodollars == nil {
			s.CostMicrodollars = map[string]int64{}
		}
		s.CostMicrodollars[cur] += min(sessionMicro(v), math.MaxInt64-s.CostMicrodollars[cur])
	}
	s.partial = nil
}

func sessionDecimal(price float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(price, 'g', -1, 64))
	return r
}

func sessionMicro(v *big.Rat) int64 {
	micro := new(big.Rat).Mul(v, big.NewRat(1_000_000, 1))
	micro.Add(micro, big.NewRat(1, 2))
	n := new(big.Int).Quo(micro.Num(), micro.Denom())
	if n.IsInt64() {
		return n.Int64()
	}
	return math.MaxInt64
}
