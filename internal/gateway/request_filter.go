package gateway

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

// auditFilter selects request records. The list, its summary, its chart and the
// CSV export all read it, so they always describe the same requests.
type auditFilter struct {
	funding, subscription                        string
	user, capability, status, requestID          string
	model, account, search                       string
	providerModel                                string // the ID at the provider, of an attempt
	resolvedModel, sample, cause, attemptAccount string
	client, ip, requestType                      string
	origin                                       string // meter.Origin*, originAll, or empty for everything except tests
	cost                                         string // a verdict of costVerdict, costUnknown or costUncounted
	explainCosts                                 bool   // also collect why costs are unknown
	multiple                                     bool   // more than one attempt
	from, to                                     time.Time
	// since and until narrow the listed rows to one bar of the chart. The
	// summary keeps the whole selection, so the other bars stay in place.
	since, until time.Time
	// dayStart is a moment at which a day starts for the reader. The bars of a
	// selection without a start are counted from it.
	dayStart      time.Time
	limit, offset int
	includeConfig bool
}

// isFalseQueryFlag reports explicit opt-out query values ("0" or "false").
func isFalseQueryFlag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "false":
		return true
	default:
		return false
	}
}

func parseAudit(r *http.Request, maxLimit int) (auditFilter, error) {
	q := r.URL.Query()
	f := auditFilter{funding: q.Get("funding"), subscription: q.Get("subscription"),
		resolvedModel: q.Get("resolved_model"), attemptAccount: q.Get("attempt_account"), sample: q.Get("sample"), cause: q.Get("cause"),
		requestType: q.Get("type"), user: q.Get("user"), capability: q.Get("capability"), status: q.Get("status"), requestID: q.Get("request_id"),
		model: q.Get("model"), account: q.Get("account"), providerModel: q.Get("provider_model"), search: strings.ToLower(strings.TrimSpace(q.Get("q"))),
		multiple: q.Get("multiple") == "1", client: q.Get("client"), cost: q.Get("cost"), origin: q.Get("origin"),
		includeConfig: !isFalseQueryFlag(q.Get("include_config")),
	}
	switch f.sample {
	case "", "spend", "total", "streaming", "non_stream", "cache", "median_cost":
	default:
		return f, badRequestError{hint: "Send a supported model measurement.", param: "sample"}
	}
	switch f.requestType {
	case "", "model", "images", "search", "mcp", "skill", "other":
	default:
		return f, badRequestError{hint: "Send type as model, images, search, mcp, skill or other.", param: "type"}
	}
	switch f.cost {
	case "", costKnown, costEstimated, costNotBilled, costUnknown, costUncounted:
	default:
		if !isCostUnknown(f.cost) {
			return f, badRequestError{hint: "Send cost as known, estimated, unknown, uncounted, not_billed, unpriced, unpriced_search_fee, no_usage, ended or running.", param: "cost"}
		}
	}
	switch f.origin {
	case "":
		// A record asked for by its ID is shown whatever it is.
		if f.requestID != "" {
			f.origin = originAll
		}
	case originAll, meter.OriginClient, meter.OriginTrial, meter.OriginTest:
	default:
		return f, badRequestError{hint: "Send origin as client, trial, test or all.", param: "origin"}
	}
	var err error
	if f.from, f.to, err = parseQueryRange(q.Get("from"), q.Get("to")); err != nil {
		return f, badRequestHint("Send from and to as YYYY-MM-DD dates (UTC) or RFC 3339 times.")
	}
	for name, at := range map[string]*time.Time{"since": &f.since, "until": &f.until, "day_start": &f.dayStart} {
		if raw := q.Get(name); raw != "" {
			t, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				return f, badRequestHint("Send since, until and day_start as RFC 3339 times.")
			}
			*at = t
		}
	}
	if !f.from.IsZero() {
		f.dayStart = f.from
	}
	if raw := q.Get("ip"); raw != "" {
		ip, ok := access.NormalizeAddr(strings.TrimSpace(raw))
		if !ok {
			return f, badRequestError{hint: "Send ip as one complete IP address.", param: "ip"}
		}
		f.ip = ip.String()
	}
	f.limit, _ = strconv.Atoi(q.Get("limit"))
	if f.limit <= 0 || f.limit > maxLimit {
		f.limit = maxLimit
	}
	if f.offset, _ = strconv.Atoi(q.Get("offset")); f.offset < 0 {
		f.offset = 0
	}
	return f, nil
}

// parseQueryRange reads the half-open interval [from, to). A date is a whole UTC
// day; a day in another zone is sent as RFC 3339 times. An absent bound stays zero.
func parseQueryRange(rawFrom, rawTo string) (from, to time.Time, err error) {
	if rawFrom != "" {
		if from, _, err = parseQueryTime(rawFrom); err != nil {
			return from, to, err
		}
	}
	if rawTo != "" {
		to, err = parseQueryEnd(rawTo)
	}
	return from, to, err
}

// originAll adds administrators' tests, which a selection leaves out by default.
const originAll = "all"

// fromOrigin applies the origin. Records without one are only in a selection
// that does not ask for one.
func (f auditFilter) fromOrigin(r meter.Row) bool {
	switch f.origin {
	case originAll:
		return true
	case "":
		return r.Origin != meter.OriginTest
	}
	return r.Origin == f.origin
}

// auditType identifies what ran, independently of the origin. Provider tests
// are model requests, even the older ones without a recorded model name.
func auditType(capability string) string {
	switch {
	case strings.HasPrefix(capability, "model:"), meter.IsProbe(capability):
		return "model"
	case capability == "tool:image-generation":
		return "images"
	case capability == "tool:web-search":
		return "search"
	case strings.HasPrefix(capability, "mcp:"):
		return "mcp"
	case strings.HasPrefix(capability, "skill:"):
		return "skill"
	default:
		return "other"
	}
}

// auditToolName resolves display names for both records and their cost groups.
func (g *Gateway) auditToolName(requestType, capability string) string {
	if requestType == "mcp" || requestType == "skill" {
		if m := g.plugin(strings.TrimPrefix(capability, requestType+":")); m != nil && m.Kind == requestType {
			return m.Name
		}
	}
	return ""
}

// auditModel is the model name the request list shows: the name the caller
// asked for, else the one in the capability. An old test may have neither: its
// capability has only the internal ID of a route.
func auditModel(r meter.Row) string {
	if r.RequestedModel != "" || meter.IsProbe(r.Capability) {
		return r.RequestedModel
	}
	return strings.TrimPrefix(strings.TrimPrefix(r.Capability, "model:"), "managed/")
}

// hasCapability looks for part of the capability. The test of a model also
// counts as a request for that model.
func hasCapability(r meter.Row, part string) bool {
	return strings.Contains(r.Capability, part) ||
		meter.IsProbe(r.Capability) && strings.Contains("model:"+r.RequestedModel, part)
}

// auditAccount identifies the provider account of an attempt, also for records
// from before accounts had an ID.
func auditAccount(a meter.Attempt) string {
	return firstNonEmptyStr(a.ConnectionID, a.DeploymentID, a.Plugin)
}

// statusFailure selects what the overview counts as failed. The outcome "error"
// has the requests that the client canceled, and not the unconfirmed ones.
// statusProviderFailure selects the failures that a provider's health counts,
// also those of requests that another provider answered. See outcomeOf for more.
const (
	statusFailure         = "failure"
	statusUnsent          = "unsent"
	statusProviderFailure = "provider_failure"
)

// auditOutcome groups the recorded statuses into the results of the filter.
func auditOutcome(status string) string {
	switch status {
	case "ok", "succeeded", "success":
		return "ok"
	case "error", "failed", "aborted":
		return "error"
	case "pending", "inflight":
		return "pending"
	case "denied":
		return "denied"
	default:
		return "unknown"
	}
}

// inScope applies the part of the filter that also limits the filter choices.
func (f auditFilter) inScope(r meter.Row) bool {
	return (f.requestID == "" || r.RequestID == f.requestID) &&
		(f.capability == "" || hasCapability(r, f.capability)) &&
		(f.from.IsZero() || !r.Time.Before(f.from)) &&
		(f.to.IsZero() || r.Time.Before(f.to))
}

// readsCalls reports whether the filter judges all calls of a request, not only
// the one that attemptAccount leaves.
func (f auditFilter) readsCalls() bool {
	switch f.status {
	case statusProviderFailure, statusAnswered, statusUnanswered, statusCanceled, statusRejected:
		return true
	}
	return false
}

// hasStatus accepts a group of results or one recorded status.
func (f auditFilter) hasStatus(r meter.Row) bool {
	switch f.status {
	case statusFailure:
		return requestFailed(r)
	case statusUnsent:
		return flowOutcome(r) == "unsent"
	case statusProviderFailure:
		return f.failedAtProvider(r)
	case statusAnswered, statusUnanswered, statusCanceled, statusRejected:
		outcome, _ := outcomeOf(r, f.attemptAccount)
		return outcome == f.status
	default:
		return f.status == "" || r.Status == f.status || auditOutcome(r.Status) == f.status
	}
}

// called reports whether a call is one to the selected account and provider model.
func (f auditFilter) called(m providerModel) bool {
	return (f.account == "" || m.account == f.account) && (f.providerModel == "" || m.model == f.providerModel)
}

// failedAtProvider reads a request as the verdict on the providers does.
func (f auditFilter) failedAtProvider(r meter.Row) (failed bool) {
	group := func(a meter.Attempt) providerModel { return providerModel{account: auditAccount(a)} }
	if f.providerModel != "" {
		group = callModel
	}
	canceled := lastCallCanceled(r.Capability, r.Status, r.Error, r.Attempts)
	eachGroupResult(r, canceled, group, func(m providerModel, _ meter.Attempt, result callResult) {
		failed = failed || result == callFailed && f.called(m) && (f.attemptAccount == "" || m.account == f.attemptAccount)
	})
	return failed
}

// hasCost applies the cost to a request with the verdict of costVerdict.
func hasCost(filter string, r meter.Row, verdict string) bool {
	switch filter {
	case costUnknown:
		return isCostUnknown(verdict)
	case costUncounted:
		return missingFromLimits(r, verdict)
	}
	return filter == "" || filter == verdict
}

// matches applies every filter except the address, the search, the cost and the
// origin. whole has every call of the request, r only those that attemptAccount leaves.
func (f auditFilter) matches(r, whole meter.Row, requestType string) bool {
	judged := r
	if f.readsCalls() {
		judged = whole
	}
	if f.cause != "" {
		if _, cause := outcomeOf(whole, f.attemptAccount); cause != f.cause {
			return false
		}
	}
	if f.resolvedModel != "" && !matchesResolvedModel(r, f.resolvedModel) ||
		f.sample != "" && !hasMeasurement(r, f.sample) ||
		f.user != "" && r.User != f.user ||
		!f.hasStatus(judged) ||
		f.requestType != "" && requestType != f.requestType ||
		f.model != "" && (requestType != "model" || auditModel(r) != f.model) ||
		f.client != "" && r.Client != f.client {
		return false
	}
	return true
}

// finds applies the search. names has members and service accounts by ID.
func (f auditFilter) finds(r meter.Row, names map[string]string) bool {
	return f.search == "" ||
		strings.Contains(strings.ToLower(strings.Join([]string{auditModel(r), r.RequestID, names[r.User], r.User}, " ")), f.search)
}

func (f auditFilter) inWindow(at time.Time) bool {
	return (f.since.IsZero() || !at.Before(f.since)) && (f.until.IsZero() || at.Before(f.until))
}

type auditBucket struct {
	Time    time.Time `json:"time"`
	End     time.Time `json:"end"`
	Calls   int       `json:"calls"`
	Failed  int       `json:"failed"`
	Stopped int       `json:"stopped"` // canceled, refused or never sent
	Unknown int       `json:"unknown"` // still running

	EstimatedRequests int `json:"estimated_requests,omitempty"`
}

// auditSummary describes every matching request, not only the listed page.
type auditSummary struct {
	Calls   int           `json:"calls"`
	Failed  int           `json:"failed"`
	Stopped int           `json:"stopped"`
	Unknown int           `json:"unknown"`
	Buckets []auditBucket `json:"buckets"`

	EstimatedRequests int `json:"estimated_requests,omitempty"`
}

type auditChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// auditChoices are the models, provider accounts and clients recorded in the period
// with the selected origin, whatever the other filters are.
type auditChoices struct {
	// Types is absent in a period with only model requests. It covers all
	// origins, so selecting an origin cannot take the type filter away.
	Types    []string      `json:"types,omitempty"`
	Models   []string      `json:"models"`
	Accounts []auditChoice `json:"accounts"`
	Clients  []string      `json:"clients"`
	// ServiceAccount names the account that the user filter asks for.
	ServiceAccount *filteredAccount `json:"service_account,omitempty"`
}

type filteredAccount struct {
	ID string `json:"id"`
	callerAccount
}

type auditPage struct {
	funding []fundingTotal
	rows    []meter.Row // one page, newest first
	matched int         // rows on all pages
	summary auditSummary
	choices auditChoices
	// hiddenTests match everything else, but the selection leaves tests out.
	// unknownOrigin match everything else, but have no origin to select by.
	// Both count like matched.
	hiddenTests, unknownOrigin int
	// incomplete: the names of service accounts could not be read for the search, and
	// it left out a request of one.
	incomplete bool
	// costReasons covers every unknown cost that the other filters match, also
	// those outside the one reason that the selection asks for.
	costReasons []costReason
}

// audit reads one page of the matching requests and describes all of them.
func (g *Gateway) audit(ctx context.Context, f auditFilter) (auditPage, error) {
	names, unread := map[string]string{}, false
	if f.search != "" {
		services := g.serviceAccountNames(ctx)
		unread = services == nil
		maps.Copy(names, services)
		for _, p := range g.Access.People() {
			names[p.User] = p.Name
		}
	}
	accountNames := g.connectionNames()
	var fromIP map[string]bool
	if f.ip != "" {
		var err error
		if fromIP, err = g.Ledger.RequestsFrom(ctx, f.ip, f.from, f.to); err != nil {
			return auditPage{}, err
		}
	}
	models, accounts, clients := map[string]bool{}, map[string]string{}, map[string]bool{}
	tools := map[string]bool{}
	var all []auditMatch
	funding := fundingTotals{}
	incomplete, hiddenTests, unknownOrigin, reasons := false, 0, 0, costReasons{}
	// Every funding breakdown reports actual quantities and pending rows,
	// including a direct lookup by request ID.
	err := g.Ledger.EachOutline(ctx, meter.UsageFilter{RequestID: f.requestID, From: f.from, To: f.to, Evidence: true}, func(ref meter.RowRef, r meter.Row) {
		if !f.inScope(r) {
			return
		}
		listed := f.fromOrigin(r)
		requestType := auditType(r.Capability)
		if requestType != "model" {
			tools[requestType] = true
		} else if name := auditModel(r); listed && name != "" {
			models[name] = true
		}
		if listed && r.Client != "" {
			clients[r.Client] = true
		}
		for _, a := range r.Attempts {
			// The account of the filter keeps its name when only other requests have it.
			if id := auditAccount(a); id != "" && (listed || id == f.account) && (accounts[id] == "" || accounts[id] == id) {
				accounts[id] = firstNonEmptyStr(accountNames[id], attemptAccountName(a, accountNames), id)
			}
		}
		// The existing account and retry filters describe the full request.
		if f.multiple && len(r.Attempts) < 2 || (f.account != "" || f.providerModel != "") &&
			!slices.ContainsFunc(r.Attempts, func(a meter.Attempt) bool { return f.called(callModel(a)) }) {
			return
		}
		whole := r
		r, ok := forModelAccount(r, f.attemptAccount)
		if !ok || !f.matches(r, whole, requestType) || f.ip != "" && !fromIP[r.RequestID] {
			return
		}
		if f.finds(r, names) {
			if !matchesFunding(whole, f.funding, f.subscription) {
				return
			}
			measures := subscriptionMeasures(whole, f.subscription)
			if f.cost != "" {
				if f.subscription != "" {
					r = measures
					r.Attempts = nil
					for _, a := range whole.Attempts {
						if sentSubscription(a) == f.subscription {
							r.Attempts = append(r.Attempts, a)
						}
					}
				}
				verdict := costVerdict(r)
				asked := hasCost(f.cost, r, verdict)
				// The reasons are about the origin that is listed, so that they add up to the list.
				// One selected reason does not hide the others.
				if listed && f.explainCosts && isCostUnknown(verdict) && (asked || isCostUnknown(f.cost)) {
					reasons.add(verdict, requestType, r, accountNames)
				}
				if !asked {
					return
				}
			}
			if !listed {
				switch {
				case !f.inWindow(r.Time):
				case f.origin == "":
					hiddenTests++
				case r.Origin == "" && f.origin != meter.OriginTest: // a test is always known
					unknownOrigin++
				}
				return
			}
			if f.inWindow(whole.Time) {
				funding.add(measures, false)
			}
			// Count estimates on the same selection as the cost filter. A
			// refusal by one account cannot inherit a backup's estimate.
			selected := r
			if f.subscription != "" {
				selected = measures
			}
			estimated := selected.CostEstimated && costVerdict(selected) == costEstimated
			all = append(all, auditMatch{ref, r.Time, auditResult(whole, f.attemptAccount), estimated})
		} else if unread && usagePrincipalKind(r.PrincipalKind, r.User) == access.PrincipalKindService {
			incomplete = true
		}
	})
	if err != nil {
		return auditPage{}, err
	}
	page := auditPage{funding: funding.list(), incomplete: incomplete, hiddenTests: hiddenTests, unknownOrigin: unknownOrigin, costReasons: g.listCostReasons(ctx, reasons), summary: summarizeAudit(all, f.dayStart), choices: auditChoices{Models: []string{}, Accounts: []auditChoice{}, Clients: []string{}}}
	if len(tools) != 0 {
		page.choices.Types = []string{"model", "images", "search", "mcp"}
		for _, extra := range []string{"skill", "other"} {
			if tools[extra] {
				page.choices.Types = append(page.choices.Types, extra)
			}
		}
	}
	for name := range models {
		page.choices.Models = append(page.choices.Models, name)
	}
	slices.Sort(page.choices.Models)
	for name := range clients {
		page.choices.Clients = append(page.choices.Clients, name)
	}
	slices.Sort(page.choices.Clients)
	for id, name := range accounts {
		page.choices.Accounts = append(page.choices.Accounts, auditChoice{ID: id, Name: name})
	}
	slices.SortFunc(page.choices.Accounts, func(a, b auditChoice) int {
		return strings.Compare(a.Name+"\x00"+a.ID, b.Name+"\x00"+b.ID)
	})
	if !f.since.IsZero() || !f.until.IsZero() {
		all = slices.DeleteFunc(all, func(m auditMatch) bool { return !f.inWindow(m.at) })
	}
	page.matched = len(all)
	slices.Reverse(all)
	start := min(f.offset, len(all))
	var refs []meter.RowRef
	for _, m := range all[start:min(start+f.limit, len(all))] {
		refs = append(refs, m.ref)
	}
	page.rows, err = g.Ledger.Rows(ctx, refs)
	if f.subscription != "" {
		for i, row := range page.rows {
			page.rows[i] = subscriptionMeasures(row, f.subscription)
		}
	}
	return page, err
}

// auditMatch is a matching request. Its complete record is read only for the page.
type auditMatch struct {
	ref       meter.RowRef
	at        time.Time
	outcome   string
	estimated bool
}

// auditResult counts a request to a model as the page of that model does. Another
// one records no calls. Its status decides, and as on the overview it failed when
// nobody knows how it ended.
func auditResult(r meter.Row, account string) string {
	if recordedModel(r.Capability) != "" {
		outcome, _ := outcomeOf(r, account)
		return outcome
	}
	if r.Status == "aborted" {
		return statusCanceled
	}
	switch outcome := auditOutcome(r.Status); outcome {
	case "error", "unknown":
		return statusUnanswered
	default:
		return outcome
	}
}

// summarizeAudit counts the results and splits them into at most about 30
// intervals of whole minutes, hours or days of 24 hours. They are counted from
// anchor, where a day starts for the reader. Without one they follow UTC.
func summarizeAudit(rows []auditMatch, anchor time.Time) auditSummary {
	s := auditSummary{Calls: len(rows), Buckets: []auditBucket{}}
	if len(rows) == 0 {
		return s
	}
	first, last := rows[0].at, rows[0].at
	for _, r := range rows {
		if r.at.Before(first) {
			first = r.at
		}
		if r.at.After(last) {
			last = r.at
		}
	}
	// Milliseconds: a time.Duration holds only 292 years.
	from, to := first.UnixMilli(), last.UnixMilli()
	span, unit := to-from, (24 * time.Hour).Milliseconds()
	switch {
	case span <= (30 * time.Minute).Milliseconds():
		unit = time.Minute.Milliseconds()
	case span < unit:
		unit = time.Hour.Milliseconds()
	}
	const most = 30
	size := unit * max(1, (span+most*unit-1)/(most*unit))
	base := int64(0)
	if !anchor.IsZero() {
		base = anchor.UnixMilli()
	}
	start := from - (((from-base)%size)+size)%size // rounds down before the base too
	for at := start; at <= to; at += size {
		s.Buckets = append(s.Buckets, auditBucket{Time: time.UnixMilli(at).UTC(), End: time.UnixMilli(at + size).UTC()})
	}
	for _, r := range rows {
		b := &s.Buckets[(r.at.UnixMilli()-start)/size]
		b.Calls++
		if r.estimated {
			b.EstimatedRequests++
			s.EstimatedRequests++
		}
		switch r.outcome {
		case statusUnanswered:
			b.Failed++
			s.Failed++
		case statusCanceled, statusRejected, statusUnsent, "denied":
			b.Stopped++
			s.Stopped++
		case statusPending:
			b.Unknown++
			s.Unknown++
		}
	}
	return s
}
