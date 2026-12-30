package subscription

import (
	"errors"
	"math"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/extension"
)

var (
	invalid             = errors.New("invalid subscription report")
	ErrReportUnreadable = errors.New("subscription report could not be read")
)

type Report struct {
	Withdrawn   bool      `json:"withdrawn,omitempty"`
	Entitlement string    `json:"entitlement_ref,omitempty"`
	Allowance   string    `json:"allowance_ref,omitempty"`
	Origin      string    `json:"origin,omitempty"`
	Series      string    `json:"series,omitempty"`
	DebitOrder  []string  `json:"debit_order,omitempty"`
	Plugin      string    `json:"plugin"`
	Resource    string    `json:"resource"`
	State       string    `json:"state"`
	Observed    time.Time `json:"observed_at"`
	ValidUntil  time.Time `json:"valid_until"`
	Overage     string    `json:"overage"`
	Windows     []Window  `json:"windows"`
	Resets      []Grant   `json:"resets"` // nil means unreported; [] means none
}

type Window struct {
	RollingSeconds *int       `json:"rolling_seconds,omitempty"`
	Subject        string     `json:"subject_ref,omitempty"`
	Currency       string     `json:"currency,omitempty"`
	Scope          string     `json:"scope,omitempty"`
	Models         []string   `json:"models,omitempty"`
	Tool           string     `json:"tool,omitempty"`
	Timezone       string     `json:"timezone,omitempty"`
	Schedule       string     `json:"schedule,omitempty"`
	ID             string     `json:"id"`
	Kind           string     `json:"kind"`
	Unit           string     `json:"unit"`
	Used           *float64   `json:"used"`
	Total          *float64   `json:"total"`
	Start          *time.Time `json:"start"`
	End            *time.Time `json:"end"`
	Next           *time.Time `json:"next_restore"`
	Blocked        bool       `json:"blocked"`
}

type Grant struct {
	Usable     *int       `json:"usable,omitempty"`
	Automatic  *bool      `json:"automatic,omitempty"`
	Restarts   *bool      `json:"restarts_period,omitempty"`
	ConsumedAt *time.Time `json:"consumed_at,omitempty"`
	ID         string     `json:"id"`
	Count      *int       `json:"count"`
	Covers     []string   `json:"covers"`
	Expires    *time.Time `json:"expires_at"`
	Available  *bool      `json:"available"`
}

func readReport(path, source string, now time.Time) (Report, error) {
	if !extension.ValidID(source) {
		return Report{}, invalid
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return Report{}, ErrReportUnreadable
	}
	defer root.Close()
	data, err := extension.Read(root, "reports/"+source+".usage.json")
	if err != nil {
		return Report{}, ErrReportUnreadable
	}
	var r Report
	if extension.Decode(data, &r) != nil || !r.valid(now) {
		return Report{}, invalid
	}
	return r, nil
}

func (r Report) valid(now time.Time) bool {
	if !r.validTerms() || !extension.ValidReference(r.Plugin) || !extension.ValidID(r.Resource) || r.Observed.IsZero() || r.Observed.After(now.Add(time.Minute)) ||
		!r.ValidUntil.After(r.Observed) || r.ValidUntil.Sub(r.Observed) > 48*time.Hour ||
		!slices.Contains([]string{"unknown", "on", "off"}, r.Overage) {
		return false
	}
	if r.State == "reauth" || r.State == "unavailable" {
		return len(r.Windows) == 0 && r.Resets == nil
	}
	if r.State != "ok" || len(r.Windows) == 0 || len(r.Windows) > 32 || len(r.Resets) > 64 {
		return false
	}
	ids := map[string]bool{}
	for _, w := range r.Windows {
		if !w.validScope() || !extension.ValidID(w.ID) || ids[w.ID] || !slices.Contains([]string{"fixed", "rolling", "bonus", "usage", "resetting", "expiring"}, w.Kind) ||
			!slices.Contains([]string{"credits", "requests", "percent", "tokens", "input-tokens", "images", "currency", "concurrency"}, w.Unit) || w.Used == nil || *w.Used < 0 || *w.Used > 1e15 ||
			(w.Total != nil && (*w.Total < 0 || *w.Total > 1e15)) {
			return false
		}
		if w.Unit == "percent" && (w.Total == nil || *w.Total != 100) {
			return false
		}
		// A capacity report is a reading at the supplier's timestamp.
		// Clock skew and preannounced grants cannot make future credit usable.
		if w.Start != nil && (w.End != nil && !w.Start.Before(*w.End) ||
			w.Kind != "usage" && (r.Observed.Before(*w.Start) || now.Before(*w.Start))) {
			return false
		}
		// Some readers know only the next boundary. Preserve whether it
		// renews capacity or ends it, without estimating a window start.
		if (w.Kind == "resetting" || w.Kind == "expiring") && (w.Start != nil || w.End == nil || w.Total == nil) {
			return false
		}
		if w.Kind == "fixed" && (w.Start == nil || w.End == nil) {
			return false
		}
		if w.Kind == "rolling" && (w.Start != nil || w.End != nil) || w.Kind != "rolling" && w.Next != nil {
			return false
		}
		if w.Kind == "usage" && w.Total != nil {
			return false
		}
		ids[w.ID] = true
	}
	batches := map[string]bool{}
	for _, grant := range r.Resets {
		if !extension.ValidID(grant.ID) || batches[grant.ID] || grant.Count == nil || *grant.Count < 0 || *grant.Count > 100000 ||
			!grant.validTerms(r.Observed) || len(grant.Covers) == 0 || len(grant.Covers) > len(ids) {
			return false
		}
		batches[grant.ID] = true
		seen := map[string]bool{}
		for _, id := range grant.Covers {
			if !ids[id] || seen[id] {
				return false
			}
			seen[id] = true
		}
	}
	return true
}

type Balance struct {
	Window
	Remaining  *float64   `json:"remaining"`
	Pace       *float64   `json:"pace_points"`
	Rate       *float64   `json:"per_hour"`
	Exhaustion *time.Time `json:"exhaustion"`
	Expired    bool       `json:"expired"`
}

type Snapshot struct {
	Limit         *Constraint `json:"limit,omitempty"`
	Origin        string      `json:"origin,omitempty"`
	DebitOrder    []string    `json:"debit_order,omitempty"`
	ExpiredGrants []Grant     `json:"expired_resets,omitempty"`
	State         string      `json:"state"`
	Overage       string      `json:"overage,omitempty"`
	Observed      *time.Time  `json:"observed_at,omitempty"`
	ValidUntil    *time.Time  `json:"valid_until,omitempty"`
	Windows       []Balance   `json:"windows,omitempty"`
	Resets        []Grant     `json:"resets"`
	Count         *int        `json:"reset_count"`
	Available     *int        `json:"available_resets"`
}

// The two samples must refer to the very same window. A gift, reset,
// plan change or late report breaks the series, as does a stale source.
func balance(w Window, r, previous Report, now time.Time) Balance {
	b := Balance{Window: w}
	if w.Kind != "usage" && w.End != nil && !now.Before(*w.End) {
		b.Expired = true
		return b
	}
	if b.Next != nil && !now.Before(*b.Next) {
		b.Next = nil
	}
	if w.Total == nil || w.Used == nil {
		return b
	}
	left := math.Max(0, *w.Total-*w.Used)
	b.Remaining = &left
	if *w.Total <= 0 || left == 0 {
		b.Blocked = true
	}
	if w.Kind != "fixed" || *w.Total <= 0 || w.Unit == "concurrency" {
		return b
	}
	delta := 100 * (*w.Used / *w.Total - float64(r.Observed.Sub(*w.Start))/float64(w.End.Sub(*w.Start)))
	if !math.IsInf(delta, 0) && !math.IsNaN(delta) {
		b.Pace = &delta
	}
	span := r.Observed.Sub(previous.Observed)
	if previous.Plugin != r.Plugin || previous.Resource != r.Resource || previous.Entitlement != r.Entitlement ||
		previous.Allowance != r.Allowance || previous.State != "ok" ||
		span < time.Minute || span > time.Hour || !r.Observed.Before(previous.ValidUntil) ||
		r.Series != previous.Series || r.Origin != previous.Origin || !slices.Equal(previous.DebitOrder, r.DebitOrder) ||
		r.Overage != previous.Overage || !reflect.DeepEqual(previous.Resets, r.Resets) {
		return b
	}
	for _, p := range previous.Windows {
		if p.ID != w.ID || p.Kind != w.Kind || p.Unit != w.Unit || p.Total == nil || *p.Total != *w.Total ||
			p.Subject != w.Subject || p.Currency != w.Currency || p.Scope != w.Scope || p.Schedule != w.Schedule || p.Timezone != w.Timezone ||
			p.Tool != w.Tool || !slices.Equal(p.Models, w.Models) || p.Start == nil || p.End == nil || p.Used == nil || !p.Start.Equal(*w.Start) || !p.End.Equal(*w.End) ||
			*p.Used > *w.Used || p.Blocked && !b.Blocked {
			continue
		}
		speed := (*w.Used - *p.Used) / span.Hours()
		b.Rate = &speed
		if !b.Blocked && speed > 0 && left/speed < w.End.Sub(r.Observed).Hours() {
			at := r.Observed.Add(time.Duration(left / speed * float64(time.Hour)))
			if at.After(now) {
				b.Exhaustion = &at
			}
		}
	}
	return b
}

func (r Report) Snapshot(previous Report, now time.Time) Snapshot {
	s := Snapshot{Origin: r.Origin, State: r.State, Observed: &r.Observed, ValidUntil: &r.ValidUntil, Overage: r.Overage}
	if !now.Before(r.ValidUntil) {
		s.State = "stale"
		return s
	}
	if s.State != "ok" {
		return s
	}
	s.DebitOrder = r.DebitOrder
	for _, w := range r.Windows {
		s.Windows = append(s.Windows, balance(w, r, previous, now))
	}
	if r.Resets != nil {
		n, usable := 0, 0
		known := true
		s.Resets = []Grant{}
		for _, g := range r.Resets {
			if g.Expires != nil && !now.Before(*g.Expires) {
				s.ExpiredGrants = append(s.ExpiredGrants, g)
				continue
			}
			n += *g.Count
			if v := g.usable(); v == nil {
				known = false
			} else {
				usable += *v
			}
			s.Resets = append(s.Resets, g)
		}
		s.Count = &n
		if known {
			s.Available = &usable
		}
	}
	limit := s.Constraint("", "")
	if limit.Primary != "" {
		s.Limit = &limit
	}
	return s
}

// Sample state is bounded and ephemeral; report files remain the source of truth.
type Samples struct {
	Current, Previous Report
	conflict, gap     bool
}

func (s *Samples) Read(path, source, id, resource string, now time.Time) (Snapshot, error) {
	return s.ReadChecked(path, source, id, resource, now, nil)
}

// ReadChecked applies any durable checks before using the report as a source
// of headroom or a baseline for a new consumption estimate.
func (s *Samples) ReadChecked(path, source, id, resource string, now time.Time, accept func(Report) bool) (Snapshot, error) {
	r, err := readReport(path, source, now)
	if err != nil || r.Plugin != id || resource != "" && resource != r.Resource ||
		s.Current.Observed.After(r.Observed) {
		s.gap = true
		s.Previous = Report{}
		if err != nil {
			return Snapshot{State: "unavailable"}, err
		}
		return Snapshot{State: "unavailable"}, invalid
	}
	if accept != nil && !accept(r) {
		s.gap = true
		s.Previous = Report{}
		return Snapshot{State: "conflict"}, invalid
	}
	// Re-reading a file is not a new supplier observation. Neither file
	// ordering nor the time we happened to poll decides an ambiguous value.
	if r.Observed.Equal(s.Current.Observed) {
		if s.conflict || !reflect.DeepEqual(r, s.Current) {
			s.conflict = true
			s.Previous = Report{}
			return Snapshot{State: "conflict"}, invalid
		}
	} else {
		if !s.conflict && !s.gap {
			s.Previous = s.Current
		}
		s.Current = r
		s.conflict, s.gap = false, false
	}
	return r.Snapshot(s.Previous, now), nil
}
