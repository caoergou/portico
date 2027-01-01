package gateway

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

type modelActivity struct {
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	Requests int       `json:"requests"`
	// Each request is in one of these, see outcomeOf. The success rate is about the first two.
	Successful int `json:"successful"`
	Failed     int `json:"failed"`
	Canceled   int `json:"canceled"`
	Rejected   int `json:"rejected"`
	Unsent     int `json:"unsent"`
	Running    int `json:"running"`
	meter.CostSummary
	MedianCost        *float64 `json:"median_cost_microdollars"`
	CacheShare        *float64 `json:"cached_input_share"` // from minCacheReports on
	CacheInputReports int      `json:"cache_input_reports"`
	Failovers         int      `json:"failovers"` // switches to a backup, away from the chosen account
	statsSpeed
	modelTiming
	TotalP95   *int64           `json:"total_p95_ms"`
	Buckets    []activityBucket `json:"buckets"`
	Members    []activityMember `json:"members"`
	Causes     []activityCause  `json:"causes"`
	Accounts   []auditChoice    `json:"accounts"`
	Rows       []activityRecord `json:"rows"`
	FailedRows []activityRecord `json:"failed_rows"`
}

type activityBucket struct {
	Time   time.Time `json:"time"`
	End    time.Time `json:"end"`
	Calls  int       `json:"calls"`
	Failed int       `json:"failed"`
	meter.CostSummary
}

type activityMember struct {
	ServiceAccount *callerAccount `json:"service_account,omitempty"`
	kind           *string
	User           string `json:"user"`
	Name           string `json:"name,omitempty"`
	Requests       int    `json:"requests"`
	meter.CostSummary
}
type activityCause struct {
	Cause    string `json:"cause"`
	Requests int    `json:"requests"`
}
type activityRecord struct {
	ServiceAccount *callerAccount    `json:"service_account,omitempty"`
	RequestID      string            `json:"request_id"`
	User           string            `json:"user"`
	Name           string            `json:"name,omitempty"`
	Time           time.Time         `json:"time"`
	Capability     string            `json:"capability"`
	RequestedModel string            `json:"requested_model,omitempty"`
	Status         string            `json:"status"`
	Cause          string            `json:"cause,omitempty"`
	Client         string            `json:"client,omitempty"`
	Origin         string            `json:"origin,omitempty"`
	LatencyMS      int64             `json:"latency_ms,omitempty"`
	Dims           []meter.Dim       `json:"dims,omitempty"`
	Microdollars   *int64            `json:"microdollars,omitempty"`
	Currency       string            `json:"currency,omitempty"`
	PriceSource    string            `json:"price_source,omitempty"`
	CostPending    bool              `json:"cost_pending,omitempty"`
	CostEstimated  bool              `json:"cost_estimated,omitempty"`
	Charge         string            `json:"charge,omitempty"`
	CostStatus     string            `json:"cost_status"`
	Attempts       []activityAttempt `json:"attempts,omitempty"`
}
type activityAttempt struct {
	ConnectionID string `json:"connection_id,omitempty"`
	AccountName  string `json:"account_name,omitempty"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	Status       string `json:"status"`
	LatencyMS    int64  `json:"latency_ms,omitempty"`
}

func addRecent(rows []meter.Row, row meter.Row) []meter.Row {
	i := len(rows)
	for i > 0 && !row.Time.Before(rows[i-1].Time) {
		i--
	}
	if i >= 10 {
		return rows
	}
	if len(rows) < 10 {
		rows = append(rows, meter.Row{})
	}
	copy(rows[i+1:], rows[i:])
	rows[i] = row
	return rows
}

func recentActivity(rows []meter.Row, names, people map[string]string, service func(*string, string) *callerAccount) []activityRecord {
	result := make([]activityRecord, 0, len(rows))
	for _, r := range rows {
		record := activityRecord{ServiceAccount: service(r.PrincipalKind, r.User), RequestID: r.RequestID, User: r.User, Name: people[r.User], Time: r.Time, Capability: r.Capability, RequestedModel: r.RequestedModel,
			Status: r.Status, Cause: rowCause(r), Client: r.Client, Origin: r.Origin, LatencyMS: r.LatencyMS, Dims: r.Dims, Microdollars: r.Microdollars, Currency: shownCurrency(r), PriceSource: r.PriceSource,
			CostPending: r.CostPending, CostEstimated: r.CostEstimated, Charge: memberCharge(r), CostStatus: costVerdict(r)}
		for _, a := range r.Attempts {
			record.Attempts = append(record.Attempts, activityAttempt{auditAccount(a), attemptAccountName(a, names), a.HTTPStatus, a.Status, a.LatencyMS})
		}
		result = append(result, record)
	}
	return result
}

// readerDays gives where the days of the reader start within a period. The first
// one can have begun before it. It is nil when raw leaves out a day.
func readerDays(raw []string, from, to time.Time) []time.Time {
	at := func(i int) time.Time {
		t, _ := time.Parse(time.RFC3339, raw[i])
		return t
	}
	for len(raw) > 1 && !at(1).After(from) {
		raw = raw[1:]
	}
	for len(raw) > 0 && !at(len(raw)-1).Before(to) {
		raw = raw[:len(raw)-1]
	}
	if len(raw) == 0 || at(0).After(from) {
		return nil
	}
	starts, err := parseDayStarts(raw, at(0), to)
	if err != nil {
		return nil
	}
	starts[0] = from
	return starts
}

func (g *Gateway) handleModelActivity(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	model := q.Get("model")
	if model == "" {
		writeErr(w, badRequestError{param: "model", hint: "Send the recorded model name."})
		return
	}
	to, step := g.router().nowTime().UTC().Truncate(time.Millisecond), 24*time.Hour
	var from time.Time
	switch q.Get("period") {
	case "", "7d":
		from = daysUntil(to, 7)
	case "24h":
		from, step = to.Add(-24*time.Hour), time.Hour
	case "30d":
		from = statsStart(to) // as in the list of the models
	default:
		writeErr(w, badRequestError{param: "period", hint: "Select 24h, 7d or 30d."})
		return
	}
	f := auditFilter{from: from, to: to, resolvedModel: model, attemptAccount: q.Get("attempt_account")}
	activity := modelActivity{From: from, To: to, CostSummary: meter.CostSummary{Cost: map[string]float64{}}, Accounts: []auditChoice{}, Members: []activityMember{}, Causes: []activityCause{}}
	var starts []time.Time
	if days := q["day_start"]; len(days) > 0 && step > time.Hour {
		if starts = readerDays(days, from, to); starts == nil {
			writeErr(w, badRequestError{param: "day_start", hint: "Send day_start for every day of the period, in order, as RFC 3339 times with the reader's offset. The first one is not after the start of the period."})
			return
		}
	} else {
		for at := from; at.Before(to); at = at.Add(step) {
			starts = append(starts, at)
		}
	}
	for i, at := range starts {
		end := to
		if i+1 < len(starts) {
			end = starts[i+1].UTC()
		}
		activity.Buckets = append(activity.Buckets, activityBucket{Time: at.UTC(), End: end, CostSummary: meter.CostSummary{Cost: map[string]float64{}}})
	}
	if g.Ledger == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	members := map[string]*activityMember{}
	causes := map[string]int{}
	accounts := map[string]string{}
	names := g.connectionNames()
	var measurements modelSpeedSamples
	var cache channelStats
	var settled []int64
	recent, failed := make([]meter.Row, 0, 10), make([]meter.Row, 0, 10)
	err := g.Ledger.EachModelRecord(r.Context(), model, meter.UsageFilter{From: from, To: to}, func(row meter.Row) {
		if !f.inScope(row) || !f.fromOrigin(row) || !matchesResolvedModel(row, model) {
			return
		}
		for _, a := range row.Attempts {
			if id := auditAccount(a); id != "" {
				accounts[id] = firstNonEmptyStr(names[id], attemptAccountName(a, names), id)
			}
		}
		whole := row
		row, ok := forModelAccount(row, f.attemptAccount)
		if !ok {
			return
		}
		bar, atStart := slices.BinarySearchFunc(starts, row.Time, time.Time.Compare)
		if !atStart {
			bar--
		}
		b := &activity.Buckets[bar]
		b.Calls++
		activity.Requests++
		recent = addRecent(recent, whole)
		switch outcome, cause := outcomeOf(whole, f.attemptAccount); outcome {
		case statusUnanswered:
			failed = addRecent(failed, whole)
			b.Failed++
			activity.Failed++
			causes[cause]++
		case statusAnswered:
			activity.Successful++
		case statusCanceled:
			activity.Canceled++
		case statusRejected:
			activity.Rejected++
		case statusUnsent:
			activity.Unsent++
		default:
			activity.Running++
		}
		if members[row.User] == nil {
			members[row.User] = &activityMember{User: row.User, kind: row.PrincipalKind}
		}
		member := members[row.User]
		member.Requests++
		cost := requestCost(row)
		member.Add(cost)
		activity.Add(cost)
		b.Add(cost)
		if modelCostSample(row) {
			settled = append(settled, *row.Microdollars)
		}
		measurements.observeRequest(row)
		if reportsCache(row) {
			cache.addCacheUsage(row.Dims)
		}
		for i, a := range whole.Attempts {
			if (f.attemptAccount == "" || auditAccount(a) == f.attemptAccount) && statsFailoverTo(whole.Attempts, i, statsUpstreamID(a)) != "" {
				activity.Failovers++
			}
		}
	})
	if err != nil || r.Context().Err() != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if len(measurements.ttft) >= minimumModelSamples {
		activity.statsSpeed = measurements.summary()
	} else {
		activity.SpeedSamples = new(len(measurements.ttft))
	}
	activity.modelTiming = measurements.timing()
	if len(measurements.totals) >= minimumModelSamples {
		activity.TotalP95 = statsPercentile(measurements.totals, 95)
	}
	activity.MedianCost = modelMedian(settled)
	if activity.CacheInputReports = cache.CacheInputReports; activity.CacheInputReports >= minCacheReports {
		activity.CacheShare = new(cache.pairedCached / cache.pairedInput)
	}
	for cause, n := range causes {
		activity.Causes = append(activity.Causes, activityCause{cause, n})
	}
	slices.SortFunc(activity.Causes, func(a, b activityCause) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.Cause, b.Cause))
	})
	for id, name := range accounts {
		activity.Accounts = append(activity.Accounts, auditChoice{id, name})
	}
	slices.SortFunc(activity.Accounts, func(a, b auditChoice) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID)) })
	// Who is not in the directory any more has no name.
	people := map[string]string{}
	for _, p := range g.Access.People() {
		people[p.User] = cmp.Or(p.Name, p.User)
	}
	service := g.callerAccounts(r.Context())
	for _, m := range members {
		m.ServiceAccount, m.Name = service(m.kind, m.User), people[m.User]
		activity.Members = append(activity.Members, *m)
	}
	slices.SortFunc(activity.Members, func(a, b activityMember) int {
		return cmp.Or(cmp.Compare(b.Requests, a.Requests), cmp.Compare(a.User, b.User))
	})
	activity.Members = activity.Members[:min(10, len(activity.Members))]
	activity.Rows = recentActivity(recent, names, people, service)
	activity.FailedRows = recentActivity(failed, names, people, service)
	writeJSON(w, 200, activity)
}
