package gateway

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

// The gateway judges every provider account here, once for all pages: the
// overview, System health, the provider list, the page of a provider and the
// models only display it (INV-13, INV-14). "Health of the providers" in
// docs/api.md is the definition.

const (
	healthPeriod          = 24 * time.Hour
	healthMinSamples      = 20   // counted requests before a failure rate says anything
	healthWarnFailureRate = 0.05 // from here on a provider is supplierWarning
	healthCritFailureRate = 0.20 // from here on a provider is supplierDegraded
)

// States that only an account has: no request reaches it, or one of its models.
const (
	providerCredentialError = "credential_error"
	providerCooldown        = "cooldown"
)

// callResult is what one call showed about the provider.
type callResult int

const (
	callSilent callResult = iota // the client ended it, or the request itself was refused
	callAnswered
	callFailed
)

// resultOf reads one call. canceled means the client ended the request
// and this was its last recorded call. The client can leave after a
// rejection, before a backup goes out.
func resultOf(a meter.Attempt, canceled bool) callResult {
	switch {
	case a.Status == "ok":
		return callAnswered
	case a.EndedBy == meter.EndedByClient, !providerSideFailure(a):
		return callSilent
	case !canceled, a.EndedBy == meter.EndedByProvider, a.EndedBy == meter.EndedByGateway:
		return callFailed
	case stageCause(a) == causeUnreachable, a.TimedOut:
		return callFailed
	case a.FailureStage != "":
		return callSilent
	case a.HTTPStatus >= 400, a.FailureClass != "":
		return callFailed
	case a.RequestLine != "" && a.RepliedMS != nil && (a.Status == "error" || a.Stream != nil):
		// Model handlers record the stream flag even on buffered calls.
		// describeAttempt records an interruption before settlement, so
		// a later cancellation cannot erase this failed exchange.
		return callFailed
	}
	// An older record may only name the caller on the request. Timing
	// alone shows that headers arrived, not how the reply ended.
	return callSilent
}

// canceledRequest reports whether the client ended the request.
func canceledRequest(status, recorded string, attempts []meter.Attempt) bool {
	return rowCause(meter.Row{Status: status, Error: recorded, Attempts: attempts}) == causeCanceled
}

// lastCallCanceled supplies the request-level fallback for stats and request filters.
// Search records interrupted reads in FailureStage, without the timing and
// stream fields of a model call. A search reply read without interruption
// can still be unusable before the caller leaves.
func lastCallCanceled(capability, status, recorded string, attempts []meter.Attempt) bool {
	if capability == access.WebSearch && len(attempts) > 0 {
		last := attempts[len(attempts)-1]
		if last.HTTPStatus > 0 && last.FailureStage == "" {
			return false
		}
	}
	return canceledRequest(status, recorded, attempts)
}

// callCause names why a call failed at the provider.
func callCause(a meter.Attempt) string {
	return cmp.Or(stageCause(a), causeForFailureClass(a.FailureClass), causeProvider)
}

// eachResult visits what a finished request showed about each group of its
// calls, such as the calls to one account. The last call of a group that says
// something decides; a group without one is not visited.
func eachResult[K comparable](row meter.Row, group func(meter.Attempt) K, visit func(K, meter.Attempt, callResult)) {
	canceled := canceledRequest(row.Status, row.Error, row.Attempts)
	eachGroupResult(row, canceled, group, visit)
}

// The provider filter can judge an already completed search reply even
// when the request as a whole was canceled.
func eachGroupResult[K comparable](row meter.Row, canceled bool, group func(meter.Attempt) K, visit func(K, meter.Attempt, callResult)) {
	if auditOutcome(row.Status) == "pending" {
		return
	}
	last := len(row.Attempts) - 1
	seen := make(map[K]bool, 1)
	for i, a := range slices.Backward(row.Attempts) {
		k := group(a)
		if seen[k] {
			continue
		}
		if result := resultOf(a, canceled && i == last); result != callSilent {
			seen[k] = true
			visit(k, a, result)
		}
	}
}

// callFigures count requests by their result. A request counts once.
type callFigures struct {
	Requests      int     `json:"requests"`
	Failures      int     `json:"failures"`
	FailureRate   float64 `json:"failure_rate"`
	TopCause      string  `json:"top_cause,omitempty"`
	TopCauseCount int     `json:"top_cause_count,omitempty"`
	causes        map[string]int
	latencies     []int64
}

func (f *callFigures) add(failed bool, cause string) {
	f.Requests++
	if failed {
		f.Failures++
		if f.causes == nil {
			f.causes = map[string]int{}
		}
		f.causes[cause]++
		if n := f.causes[cause]; n > f.TopCauseCount || n == f.TopCauseCount && cause < f.TopCause {
			f.TopCause, f.TopCauseCount = cause, n
		}
	}
	f.FailureRate = float64(f.Failures) / float64(f.Requests)
}

// failureLevel judges a failure rate. It is empty below healthMinSamples requests.
func failureLevel(requests, failures int) string {
	if requests < healthMinSamples {
		return ""
	}
	switch rate := float64(failures) / float64(requests); {
	case rate >= healthCritFailureRate:
		return supplierDegraded
	case rate >= healthWarnFailureRate:
		return supplierWarning
	}
	return supplierWorking
}

// rateState is the state of figures that stand for no account in particular.
func rateState(requests, failures int) string {
	switch level := failureLevel(requests, failures); level {
	case "":
		return "insufficient_samples"
	case supplierWorking:
		return "healthy"
	default:
		return level
	}
}

type providerModel struct{ account, model string }

// recentCalls is what the requests of the last 24 hours showed.
type recentCalls struct {
	from, to time.Time
	rows     []Channel
	accounts map[string]*callFigures
	models   map[providerModel]*callFigures
	all      callFigures
	unsent   int
	log      *supplierLog // of these 24 hours alone until complete
}

func newRecentCalls(rows []Channel, now time.Time) *recentCalls {
	return &recentCalls{from: now.Add(-healthPeriod), to: now, rows: rows,
		accounts: map[string]*callFigures{}, models: map[providerModel]*callFigures{}, log: newSupplierLog(rows)}
}

// add takes the requests newest first, as the log needs them.
func (c *recentCalls) add(row meter.Row) {
	if row.Time.Before(c.from) || !row.Time.Before(c.to) {
		return
	}
	c.log.add(meter.StatsRow{Time: row.Time, RequestID: row.RequestID, Status: row.Status, ErrorCode: row.Error, Attempts: row.Attempts})
	if !strings.HasPrefix(row.Capability, "model:") {
		return
	}
	if flowOutcome(row) == "unsent" {
		c.unsent++
	}
	counted, failed, cause := false, false, ""
	eachResult(row, auditAccount, func(id string, a meter.Attempt, result callResult) {
		figures := c.accounts[id]
		if figures == nil {
			figures = &callFigures{}
			c.accounts[id] = figures
		}
		figures.add(result == callFailed, callCause(a))
		if a.LatencyMS > 0 {
			figures.latencies = append(figures.latencies, a.LatencyMS)
		}
		counted = true
		if result == callFailed && !failed {
			failed, cause = true, callCause(a)
		}
	})
	if counted {
		c.all.add(failed, cause)
	}
	eachResult(row, callModel, func(m providerModel, a meter.Attempt, result callResult) {
		if c.models[m] == nil {
			c.models[m] = &callFigures{}
		}
		c.models[m].add(result == callFailed, callCause(a))
	})
}

func callModel(a meter.Attempt) providerModel { return providerModel{auditAccount(a), a.UpstreamModel} }

// recentCalls reads what every verdict rests on. It is nil when a record cannot
// be read: then nothing is known about a provider that routing uses.
func (g *Gateway) recentCalls(ctx context.Context, rows []Channel, now time.Time) *recentCalls {
	if g.Ledger == nil {
		return nil
	}
	calls := newRecentCalls(rows, now)
	if err := g.Ledger.VisitRequestEvents(ctx, calls.from, now, calls.add); err != nil {
		slog.Warn("could not read the requests of the last 24 hours", "error", err)
		return nil
	}
	return g.completeCalls(ctx, calls)
}

const (
	supplierLogKept  = time.Hour
	supplierLogRetry = time.Minute // after a failed read of 30 days, which every page would repeat
)

// supplierLogCache keeps the last complete log of 30 days. Pages that ask every
// 30 seconds add the last 24 hours to it instead of reading all of it again.
// All answers use it, so that they agree while a record cannot be read.
type supplierLogCache struct {
	mu         sync.Mutex
	at, failed time.Time
	log        *supplierLog
}

// keep takes the log of a read of 30 days at now, or nil when that failed.
func (c *supplierLogCache) keep(log *supplierLog, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(log, now)
}

func (c *supplierLogCache) set(log *supplierLog, now time.Time) {
	if log == nil {
		c.failed = now
		return
	}
	c.log, c.at, c.failed = log, now, time.Time{}
}

func within(at, now time.Time, period time.Duration) bool {
	age := now.Sub(at)
	return age >= 0 && age < period
}

// completeCalls continues the log of the last 24 hours with older results
// where these decide nothing. A result that is older than a day does not change,
// so a kept log is as good as a new one as long as the routes are the same. It
// returns nil without older results.
func (g *Gateway) completeCalls(ctx context.Context, calls *recentCalls) *recentCalls {
	c := &g.supplierLogs
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.log == nil || !within(c.at, calls.to, supplierLogKept) || !maps.Equal(c.log.upstream, calls.log.upstream) {
		if within(c.failed, calls.to, supplierLogRetry) {
			return nil
		}
		log := newSupplierLog(calls.rows)
		if err := g.Ledger.VisitStatsAndTests(ctx, statsStart(calls.to), calls.to, log.add, log.add); err != nil {
			slog.Warn("could not read the results of the last 30 days", "error", err)
			if ctx.Err() == nil { // a reader who left says nothing about the records
				c.set(nil, calls.to)
			}
			return nil
		}
		c.set(log, calls.to)
	}
	log := newSupplierLog(calls.rows)
	for id := range log.upstream {
		log.results[id] = slices.Clone(calls.log.results[id])
		for _, older := range c.log.results[id] {
			if older.At.Before(calls.from) && !log.decided(id) {
				log.results[id] = append(log.results[id], older)
			}
		}
	}
	log.configured = maps.Clone(calls.log.configured)
	for id, history := range c.log.configured {
		for _, older := range history {
			if older.At.Before(calls.from) && !older.At.Before(statsStart(calls.to)) && !decidedResults(log.configured[id]) {
				log.configured[id] = append(log.configured[id], older)
			}
		}
	}
	calls.log = log
	return calls
}

// worstModel is the model whose failure rate decides the state of its account.
type worstModel struct {
	Model         string `json:"model"`
	UpstreamModel string `json:"upstream_model"`
	callFigures
}

type providerHealth struct {
	Connection    string     `json:"connection"` // as in the account filter of the request records
	Name          string     `json:"name"`
	State         string     `json:"state"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	DisabledAt    *time.Time `json:"disabled_at,omitempty"` // when every model became off
	Models        int        `json:"models"`                // that are on
	Failing       int        `json:"failing"`               // of these
	callFigures
	P50        *int64      `json:"p50_latency_ms"`
	P95        *int64      `json:"p95_latency_ms"`
	WorstModel *worstModel `json:"worst_model,omitempty"`
	FromConfig bool        `json:"from_config,omitempty"` // it has no page of its own
}

type healthVerdict struct {
	State            string           `json:"state"` // unreachable | failing | degraded | warning | insufficient_samples | healthy | unknown
	From             time.Time        `json:"from"`
	To               time.Time        `json:"to"`
	Reachable        bool             `json:"reachable"`
	AlertCount       int              `json:"alert_count"`
	ProviderRequests int              `json:"provider_requests"`
	ProviderFailures int              `json:"provider_failures"`
	UnsentRequests   int              `json:"unsent_requests"`
	FailureRate      float64          `json:"failure_rate"`
	MinSamples       int              `json:"min_samples"`
	WarnThreshold    float64          `json:"warn_threshold"`
	CritThreshold    float64          `json:"crit_threshold"`
	TopCause         string           `json:"top_cause,omitempty"`
	TopCauseCount    int              `json:"top_cause_count,omitempty"`
	Providers        []providerHealth `json:"providers"`
}

// providerOrder has the state that needs a look first.
var providerOrder = []string{
	providerCredentialError, supplierFailing, supplierDegraded, providerCooldown, supplierWarning,
	supplierUnknown, supplierWorking, supplierUntested, supplierDisabled,
}

// accountState is why requests pass over an account, or over one of its
// models. It is empty while routing uses all that are on. rows are all routes.
func accountState(account string, rows []Channel, statuses map[string]channelStatusEntry) (state string, until *time.Time) {
	routes := slices.DeleteFunc(slices.Clone(rows), func(c Channel) bool { return c.ConnectionID != account })
	on := slices.DeleteFunc(slices.Clone(routes), func(c Channel) bool { return !c.Enabled })
	if len(routes) > 0 && len(on) == 0 {
		return supplierDisabled, nil
	}
	for _, c := range on {
		switch r := statuses[c.ID]; r.State {
		case "failed", "missing_credential", "missing_seal_key", "unopenable_credential", "credential_origin_mismatch":
			return providerCredentialError, nil
		case "cooldown":
			state = providerCooldown
			if r.CooldownUntil != nil && (until == nil || r.CooldownUntil.Before(*until)) {
				until = r.CooldownUntil
			}
		}
	}
	return state, until
}

// The last active route may have been archived. It no longer appears in
// routing or model alerts, but still records when the account went off.
func accountDisabledSince(c Connection) *time.Time {
	if at, ok := c.disabledSince[""]; ok {
		return &at
	}
	routes := make([]reachRoute, 0, len(c.Deployments))
	for _, d := range c.Deployments {
		routes = append(routes, reachRoute{Enabled: d.Enabled, DisabledAt: d.DisabledAt, everEnabled: d.EverEnabled})
	}
	return routesDisabledSince(routes)
}

// judgeProviders gives the verdict. rows are the routes with their statuses,
// views the suppliers they make up. calls is nil when the records could not be read.
func (g *Gateway) judgeProviders(conns []Connection, rows []Channel, statuses map[string]channelStatusEntry, views []supplierView, calls *recentCalls, now time.Time, alerts int) healthVerdict {
	v := healthVerdict{From: now.Add(-healthPeriod), To: now, Reachable: alerts == 0, AlertCount: alerts, Providers: []providerHealth{},
		MinSamples: healthMinSamples, WarnThreshold: healthWarnFailureRate, CritThreshold: healthCritFailureRate}
	results, figures := accountResults(views), map[string]*callFigures{}
	if calls != nil {
		figures = calls.accounts
		v.ProviderRequests, v.ProviderFailures, v.FailureRate = calls.all.Requests, calls.all.Failures, calls.all.FailureRate
		v.TopCause, v.TopCauseCount, v.UnsentRequests = calls.all.TopCause, calls.all.TopCauseCount, calls.unsent
	}
	for _, c := range conns {
		p, result := newProviderHealth(c.ID, c.Name, figures[c.ID]), results[c.ID]
		p.Models, p.Failing = result.Models, result.Failing
		if p.State, p.CooldownUntil = accountState(c.ID, rows, statuses); p.State == "" {
			p.judge(cmp.Or(result.Status, supplierUnknown), views)
		} else if p.State == supplierDisabled {
			p.DisabledAt = accountDisabledSince(c)
		}
		v.Providers = append(v.Providers, p)
	}
	for _, m := range g.Plugins() {
		if m.Kind != manifest.KindModel {
			continue
		}
		p := newProviderHealth(m.ID, m.Name, figures[m.ID])
		p.FromConfig = true
		switch {
		case len(m.MissingSecrets()) > 0:
			if calls == nil || len(calls.log.configured[m.ID]) == 0 {
				continue
			}
			p.State = providerCredentialError
		case calls == nil:
			p.State = supplierUnknown
		default:
			state, _ := resultStatus(calls.log.configured[m.ID])
			p.judge(state, nil)
		}
		v.Providers = append(v.Providers, p)
	}
	slices.SortFunc(v.Providers, func(a, b providerHealth) int {
		return cmp.Or(cmp.Compare(slices.Index(providerOrder, a.State), slices.Index(providerOrder, b.State)),
			cmp.Compare(b.FailureRate, a.FailureRate), strings.Compare(a.Name, b.Name), strings.Compare(a.Connection, b.Connection))
	})
	v.State = v.overall(calls != nil)
	return v
}

func newProviderHealth(id, name string, f *callFigures) providerHealth {
	p := providerHealth{Connection: id, Name: name}
	if f != nil {
		p.callFigures = *f
		if f.Requests >= healthMinSamples {
			latencies := slices.Sorted(slices.Values(f.latencies))
			p.P50, p.P95 = statsPercentile(latencies, 50), statsPercentile(latencies, 95)
		}
	}
	return p
}

// judge joins the results of the models with the failure rate of the account.
// The rate counts also when the models that the account has now were never
// called, but a good one does not make them work.
func (p *providerHealth) judge(models string, views []supplierView) {
	p.State = models
	rank := func(state string) int { return slices.Index(providerOrder, state) }
	if own := failureLevel(p.Requests, p.Failures); (own == supplierWarning || own == supplierDegraded) && rank(own) <= rank(models) {
		p.State = own
		return
	}
	if models != supplierWarning && models != supplierDegraded {
		return
	}
	for _, view := range views {
		if view.ConnectionID == p.Connection && view.Status == models && view.Recent != nil &&
			(p.WorstModel == nil || view.Recent.FailureRate > p.WorstModel.FailureRate) {
			p.WorstModel = &worstModel{view.Model, view.UpstreamModel, *view.Recent}
		}
	}
}

func (v healthVerdict) overall(known bool) string {
	worst, judged := "", false
	for _, p := range v.Providers {
		worst = cmp.Or(worst, p.State)
		judged = judged || p.Requests >= healthMinSamples
	}
	switch {
	case !v.Reachable, worst == providerCredentialError, worst == providerCooldown:
		return "unreachable"
	case worst == supplierFailing, worst == supplierDegraded, worst == supplierWarning:
		return worst
	case !known:
		return supplierUnknown
	case judged:
		return "healthy"
	}
	return rateState(v.ProviderRequests, v.ProviderFailures)
}

// currentHealth is the verdict for an answer that has no suppliers of its own.
// calls is nil when the records could not be read.
func (g *Gateway) currentHealth(conns []Connection, rows []Channel, calls *recentCalls, now time.Time, alerts int) healthVerdict {
	health := g.routerHealth(rows, false)
	reach := newRouteReach(channelRoutes(rows), health, nil)
	statuses := make(map[string]channelStatusEntry, len(rows))
	for i, c := range rows {
		statuses[c.ID] = currentRouteStatus(reach, reach.routes[i], now)
	}
	return g.judgeProviders(conns, rows, statuses, supplierViews(rows, statuses, health, calls), calls, now, alerts)
}
