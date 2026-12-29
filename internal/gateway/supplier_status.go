package gateway

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/model"
	"github.com/caoergou/portico/internal/provider"
)

// A supplier is one provider account and one provider model behind a public
// model. Its API formats are stored as separate routes. This file decides what
// the console says about a supplier; the console only displays it (INV-14).

const (
	supplierWorking  = "working"  // the latest test or real request succeeded
	supplierWarning  = "warning"  // it works, but healthWarnFailureRate of the last 24 hours failed
	supplierDegraded = "degraded" // it works, but healthCritFailureRate of the last 24 hours failed
	supplierFailing  = "failing"  // the latest test failed, or the last real requests all failed on the provider's side
	supplierUntested = "untested" // no test or request in the statistics window
	supplierDisabled = "disabled"
	supplierUnknown  = "unknown" // the request records could not be read
)

// supplierFailureRun is how many real requests in a row must fail before a
// supplier that has worked counts as failing.
const supplierFailureRun = 3

// supplierResult is what one call to a supplier showed. Message is set for
// tests only; they send a fixed prompt (INV-08).
type supplierResult struct {
	RouteID     string    `json:"route_id"`
	Protocol    string    `json:"protocol"`
	OK          bool      `json:"ok"`
	Test        bool      `json:"test"`
	At          time.Time `json:"at"`
	ElapsedMS   int64     `json:"elapsed_ms"`
	RequestID   string    `json:"request_id,omitempty"`
	HTTPStatus  int       `json:"http_status,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	ErrorCode   string    `json:"error_code,omitempty"`
	ReplyFormat string    `json:"reply_format,omitempty"`
	Message     string    `json:"message,omitempty"`
}

type supplierFormat struct {
	RouteID  string          `json:"route_id"`
	Protocol string          `json:"protocol"`
	Enabled  bool            `json:"enabled"`
	Status   string          `json:"status"`
	Failure  *supplierResult `json:"failure,omitempty"`
}

type supplierView struct {
	place        int    // in routing order
	Model        string `json:"model"`
	ConnectionID string `json:"connection_id"`
	// ConnectionRevision is the one of the account from which the prices here were
	// worked out, or an older one.
	ConnectionRevision uint64           `json:"connection_revision,omitempty"`
	UpstreamModel      string           `json:"upstream_model"`
	Status             string           `json:"status"`
	Problem            string           `json:"problem,omitempty"` // a setting that stops every call
	Skipped            bool             `json:"skipped,omitempty"` // routing passes over it now
	SkippedUntil       *time.Time       `json:"skipped_until,omitempty"`
	TestRequests       int              `json:"test_requests"` // provider requests one test sends
	Formats            []supplierFormat `json:"formats"`
	Recent             *callFigures     `json:"recent,omitempty"` // the last 24 hours of this model at this account

	// Unpriced: a format in use has no price. PriceOffer is a price that an
	// administrator can accept for it. PriceWithoutOwn applies after the own or
	// the official price is removed; without it the provider has no price then.
	Unpriced        bool             `json:"unpriced,omitempty"`
	PriceOffer      *priceOffer      `json:"price_offer,omitempty"`
	OwnPrice        bool             `json:"own_price,omitempty"`
	PriceWithoutOwn *adminModelPrice `json:"price_without_own,omitempty"`
	// OfficialPrice is the maker's price that applies because an administrator
	// chose it. OfficialOffers are those that can be chosen.
	OfficialPrice  *officialPrice  `json:"official_price,omitempty"`
	OfficialOffers []officialPrice `json:"official_offers,omitempty"`
	// PublishedIn explains a missing price at an account that charges official
	// prices: the maker publishes in these currencies only, and the account cannot use them.
	PublishedIn []string `json:"published_in,omitempty"`
	// UnpricedEffect is what follows for requests while the provider has no
	// price, or would have none without its own; see adminModelSummary.
	UnpricedEffect string `json:"unpriced_effect,omitempty"`

	// MissingRate is the currency of a price in use that has no exchange rate.
	// Spending limits cannot count such a price and refuse it.
	MissingRate string `json:"missing_rate,omitempty"`
}

// attemptReason names why a call failed, from the facts recorded about it.
func attemptReason(a meter.Attempt) string {
	switch {
	case a.Status == "ok":
		return ""
	case a.TimedOut:
		return "timeout"
	case a.FailureStage != "":
		return a.FailureStage
	}
	if cause := causeForFailureClass(a.FailureClass); cause != "" && !(cause == causeModelNotFound && a.HTTPStatus == http.StatusNotFound && !namesMissingModel(a)) {
		return cause
	}
	switch {
	case a.HTTPStatus >= 400:
		return "http_error"
	case a.HTTPStatus >= 200:
		return "unusable_reply"
	}
	return causeUnknown
}

// namesMissingModel reports whether the provider said that the model is missing.
// A bare 404 can also mean that the address or the API format is wrong.
func namesMissingModel(a meter.Attempt) bool {
	return provider.ClassifyFailure("", provider.FailureSignal{
		Status: http.StatusBadRequest, Code: a.ErrorCode, Type: a.ErrorType, Param: a.ErrorParam,
		Phrase: provider.ExtractFailurePhrase(a.ProviderMessage),
	}) == provider.FailureModelNotFound
}

// providerSideFailure reports a failure that says something about the
// supplier: unreachable, key, balance, rate, missing model, server error or an
// answer that cannot be used. Failures caused by the request itself never do.
func providerSideFailure(a meter.Attempt) bool {
	switch provider.FailureClass(a.FailureClass) {
	case provider.FailureContextTooLong, provider.FailureContentRefused:
		return false
	case provider.FailureNone:
	default:
		return true
	}
	if a.FailureStage != "" {
		return a.FailureStage != model.StageNotSent
	}
	switch a.HTTPStatus {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusNotFound,
		http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return a.HTTPStatus < 400 || a.HTTPStatus >= 500
}

func attemptResult(a meter.Attempt, requestID string, at time.Time) supplierResult {
	return supplierResult{
		RouteID: a.DeploymentID, Protocol: a.Protocol, OK: a.Status == "ok", Test: a.Test, At: at.UTC(), ElapsedMS: a.LatencyMS,
		RequestID: requestID, HTTPStatus: a.HTTPStatus, Reason: attemptReason(a), ErrorCode: a.ErrorCode,
		ReplyFormat: a.ReplyFormat, Message: a.ProviderMessage,
	}
}

// supplierLog collects, newest first, the results that decide each route's
// status. It stops at the first success or test, or after a run of failures.
type supplierLog struct {
	configured map[string][]supplierResult
	upstream   map[string]string // route ID to its current provider model
	results    map[string][]supplierResult
}

func newSupplierLog(rows []Channel) *supplierLog {
	l := &supplierLog{configured: map[string][]supplierResult{}, upstream: make(map[string]string, len(rows)), results: map[string][]supplierResult{}}
	for _, c := range rows {
		l.upstream[c.ID] = c.UpstreamModel
	}
	return l
}

func (l *supplierLog) decided(id string) bool {
	return decidedResults(l.results[id])
}

func decidedResults(seen []supplierResult) bool {
	if len(seen) == 0 {
		return false
	}
	last := seen[len(seen)-1]
	return last.OK || last.Test || len(seen) >= supplierFailureRun
}

func (l *supplierLog) add(row meter.StatsRow) {
	canceled := canceledRequest(row.Status, row.ErrorCode, row.Attempts)
	for i := len(row.Attempts) - 1; i >= 0; i-- {
		a, ended := row.Attempts[i], canceled && i == len(row.Attempts)-1
		if a.Plugin != "" && a.ConnectionID == "" && a.DeploymentID == "" && !a.Test && resultOf(a, ended) != callSilent && !decidedResults(l.configured[a.Plugin]) {
			l.configured[a.Plugin] = append(l.configured[a.Plugin], attemptResult(a, row.RequestID, row.Time))
		}
		// A result for another provider model belongs to another supplier.
		if upstream, ok := l.upstream[a.DeploymentID]; !ok || upstream != a.UpstreamModel || l.decided(a.DeploymentID) {
			continue
		}
		// A test sends a fixed prompt, so a refusal of it says something too.
		if resultOf(a, ended) == callSilent && (ended || !a.Test) {
			continue
		}
		l.results[a.DeploymentID] = append(l.results[a.DeploymentID], attemptResult(a, row.RequestID, row.Time))
	}
}

// status is the verdict for one route. A route whose every known result is a
// provider failure is failing, however few there are.
func (l *supplierLog) status(id string) (string, *supplierResult) {
	if l == nil {
		return supplierUnknown, nil
	}
	return resultStatus(l.results[id])
}

func resultStatus(seen []supplierResult) (string, *supplierResult) {
	switch {
	case len(seen) == 0:
		return supplierUntested, nil
	case seen[len(seen)-1].OK:
		return supplierWorking, nil
	}
	return supplierFailing, &seen[0]
}

// supplierViews groups routes in routing order: a supplier stands where its first
// format in use does, or where it would stand while all of them are off. Without
// calls no supplier is known to work.
func supplierViews(rows []Channel, statuses map[string]channelStatusEntry, health map[string]DeploymentHealth, calls *recentCalls) []supplierView {
	var log *supplierLog
	var recent map[providerModel]*callFigures
	if calls != nil {
		log, recent = calls.log, calls.models
	}
	views := []supplierView{}
	index := map[[3]string]int{}
	members := map[int][]Channel{}
	for place, c := range rows {
		key := [3]string{c.PublicModel, c.ConnectionID, c.UpstreamModel}
		i, ok := index[key]
		if !ok {
			i = len(views)
			index[key] = i
			views = append(views, supplierView{Model: c.PublicModel, ConnectionID: c.ConnectionID, UpstreamModel: c.UpstreamModel, place: place,
				Recent: recent[providerModel{c.ConnectionID, c.UpstreamModel}]})
		}
		if c.Enabled && !slices.ContainsFunc(members[i], func(c Channel) bool { return c.Enabled }) {
			views[i].place = place
		}
		status, failure := log.status(c.ID)
		views[i].Formats = append(views[i].Formats, supplierFormat{c.ID, c.Protocol, c.Enabled, status, failure})
		members[i] = append(members[i], c)
	}
	for i := range views {
		views[i].decide(members[i], statuses, health)
		views[i].TestRequests = len(testedRoutes(members[i]))
	}
	slices.SortStableFunc(views, func(a, b supplierView) int { return a.place - b.place })
	return views
}

func (v *supplierView) decide(rows []Channel, statuses map[string]channelStatusEntry, health map[string]DeploymentHealth) {
	enabled, ready, problems := 0, 0, 0
	seen := map[string]bool{}
	for i, c := range rows {
		if !c.Enabled {
			continue
		}
		enabled++
		seen[v.Formats[i].Status] = true
		switch state := statuses[c.ID].State; state {
		case "ready":
			ready++
		case "cooldown", "failed":
			if until := pausedUntil(c, health); !until.IsZero() && (v.SkippedUntil == nil || until.Before(*v.SkippedUntil)) {
				v.SkippedUntil = &until
			}
		default:
			problems++
			v.Problem = state
		}
	}
	if problems < enabled {
		v.Problem = ""
	}
	v.Skipped = enabled > 0 && ready == 0 && v.Problem == ""
	if !v.Skipped {
		v.SkippedUntil = nil
	}
	switch {
	case enabled == 0:
		v.Status = supplierDisabled
	case v.Problem != "":
		v.Status = supplierFailing
	default:
		for _, s := range []string{supplierUnknown, supplierWorking, supplierFailing, supplierUntested} {
			if seen[s] {
				v.Status = s
				break
			}
		}
	}
	if v.Status == supplierWorking && v.Recent != nil {
		v.Status = cmp.Or(failureLevel(v.Recent.Requests, v.Recent.Failures), supplierWorking)
	}
}

// pausedUntil is when routing tries the route again. A rejected key pauses the
// whole account, so the time can be recorded on another route of it.
func pausedUntil(c Channel, health map[string]DeploymentHealth) time.Time {
	until := time.Time{}
	if h := health[c.ID]; h.State == HealthCooldown || h.State == HealthCredentialPaused {
		until = h.CooldownUntil
	}
	for _, h := range health {
		if h.ConnectionID == c.ConnectionID && h.State == HealthCredentialPaused && h.CooldownUntil.After(until) {
			until = h.CooldownUntil
		}
	}
	return until.UTC()
}

// accountResult sums up the results of the models of one account. Failing and
// Models count the ones that are on.
type accountResult struct {
	Status  string
	Failing int
	Models  int
}

// accountResults lets one failing model decide, because an account that reads
// healthy is not looked at.
func accountResults(views []supplierView) map[string]accountResult {
	order := []string{supplierDisabled, supplierUntested, supplierWorking, supplierWarning, supplierDegraded, supplierFailing, supplierUnknown}
	out := map[string]accountResult{}
	for _, v := range views {
		r := out[v.ConnectionID]
		if slices.Index(order, v.Status) > slices.Index(order, r.Status) {
			r.Status = v.Status
		}
		if v.Status != supplierDisabled {
			r.Models++
		}
		if v.Status == supplierFailing {
			r.Failing++
		}
		out[v.ConnectionID] = r
	}
	return out
}

type supplierRef struct {
	ConnectionID  string `json:"connection_id"`
	UpstreamModel string `json:"upstream_model"`
}

// firstSupplier is the supplier that describes a model in one line: the first
// one in routing order that is on and that no setting stops, such as a missing
// key. It stays the same while requests pass over it for a time, and the status
// then says so. views holds the suppliers of one model.
func firstSupplier(views []supplierView) supplierView {
	for _, use := range []func(supplierView) bool{
		func(v supplierView) bool { return v.Status != supplierDisabled && v.Problem == "" },
		func(v supplierView) bool { return v.Status != supplierDisabled },
	} {
		if i := slices.IndexFunc(views, use); i >= 0 {
			return views[i]
		}
	}
	return views[0]
}

// price is what the supplier charges: the price of its first format in use.
func (v supplierView) price(statuses map[string]channelStatusEntry, stats map[string]adminRouteStats) *adminModelPrice {
	pick := v.Formats[0]
	for _, usable := range []func(supplierFormat) bool{
		func(f supplierFormat) bool { return f.Enabled && statuses[f.RouteID].State == "ready" },
		func(f supplierFormat) bool { return f.Enabled },
	} {
		if i := slices.IndexFunc(v.Formats, usable); i >= 0 {
			pick = v.Formats[i]
			break
		}
	}
	return stats[pick.RouteID].Price
}

// modelSupplierStatus summarizes a model by its first supplier. The note says
// what a backup changes about it.
func modelSupplierStatus(views []supplierView) (status, note string) {
	first := firstSupplier(views)
	has := func(status string) bool {
		return slices.ContainsFunc(views, func(v supplierView) bool { return v.Status == status })
	}
	switch {
	case first.Status == supplierFailing && has(supplierWorking):
		note = "backup_working"
	case first.Status == supplierWorking && has(supplierFailing):
		note = "backup_failing"
	}
	return first.Status, note
}

// testedRoutes are the routes one test of a supplier calls: the enabled ones,
// or the ones that enabling a disabled supplier would turn on.
func testedRoutes(rows []Channel) []Channel {
	pick := func(keep func(Channel) bool) []Channel {
		return slices.DeleteFunc(slices.Clone(rows), func(c Channel) bool { return !keep(c) })
	}
	if on := pick(func(c Channel) bool { return c.Enabled }); len(on) > 0 {
		return on
	}
	if off := pick(func(c Channel) bool { return c.offWithSupplier }); len(off) > 0 {
		return off
	}
	return rows
}
