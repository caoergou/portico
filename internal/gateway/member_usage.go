package gateway

import (
	"context"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

type memberUsageFilter struct {
	user      string // always from authenticated principal, never from query params
	requestID string // one request by its complete ID
	key       string
	model     string
	client    string
	status    string // "", "ok", "error", "denied", "pending", "unknown", "failed"
	cost      string // "", costEstimated or costUncounted
	search    string
	sortBy    string // "time", "cost", "duration"
	dir       string // "desc", "asc"
	from      time.Time
	to        time.Time
	dayStart  []time.Time // when each of the reader's days in the period starts
	hourly    bool
	limit     int
	offset    int
}

type memberUsageSummary struct {
	Calls             int                `json:"calls"`
	Unsuccessful      int                `json:"unsuccessful"`
	Cost              map[string]float64 `json:"cost"`
	PendingCostRows   int                `json:"pending_cost_rows"`
	EstimatedRequests int                `json:"estimated_requests,omitempty"`
	UnknownSearchFees int                `json:"unknown_search_fees,omitempty"`
	UnpricedRows      int                `json:"unpriced_rows"`
	Tokens            *int64             `json:"tokens,omitempty"`
	// UnrankedRows counts the requests that take no part in the order by cost
	// and in the most expensive request, because their cost compares with no other.
	UnrankedRows int `json:"unranked_rows"`
}

type memberUsageBucket struct {
	Day               string             `json:"day"`
	Time              time.Time          `json:"time"`
	Calls             int                `json:"calls"`
	Errors            int                `json:"errors"`
	Cost              map[string]float64 `json:"cost"`
	PendingCostRows   int                `json:"pending_cost_rows"`
	EstimatedRequests int                `json:"estimated_requests,omitempty"`
	UnknownSearchFees int                `json:"unknown_search_fees,omitempty"`
	UnpricedRows      int                `json:"unpriced_rows"`
	Tokens            *int64             `json:"tokens,omitempty"`
	ByCapability      map[string]float64 `json:"by_capability,omitempty"`
}

type memberUsageKeyChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type memberUsageChoices struct {
	Models  []string               `json:"models"`
	Clients []string               `json:"clients"`
	Keys    []memberUsageKeyChoice `json:"keys"`
}

type memberUsagePage struct {
	rows          []meter.Row
	matched       int
	summary       memberUsageSummary
	buckets       []memberUsageBucket
	choices       memberUsageChoices
	slotNames     []string
	mostExpensive *meter.Row
}

func hasMemberUsageQuery(r *http.Request) bool {
	q := r.URL.Query()
	for _, k := range []string{"request_id", "from", "to", "model", "client", "status", "failed", "cost", "q", "sort", "dir", "offset", "limit", "day_start", "hourly"} {
		if q.Has(k) {
			return true
		}
	}
	return false
}

func parseMemberUsageFilter(r *http.Request, user string) (memberUsageFilter, error) {
	q := r.URL.Query()
	f := memberUsageFilter{
		user:   user,
		key:    strings.TrimSpace(q.Get("key")),
		model:  strings.TrimSpace(q.Get("model")),
		client: strings.TrimSpace(q.Get("client")),
		search: strings.ToLower(strings.TrimSpace(q.Get("q"))),
		sortBy: strings.TrimSpace(q.Get("sort")),
		dir:    strings.TrimSpace(q.Get("dir")),
		hourly: q.Get("hourly") == "1",
	}
	if ids, ok := q["request_id"]; ok {
		if len(ids) != 1 || strings.TrimSpace(ids[0]) == "" {
			return f, badRequestError{hint: "Send one complete request ID.", param: "request_id"}
		}
		f.requestID = ids[0]
	}
	status := strings.ToLower(strings.TrimSpace(q.Get("status")))
	failed := q.Get("failed")
	if status == "" && (failed == "1" || failed == "true") {
		status = "failed"
	}
	switch status {
	case "", "ok", "error", "denied", "pending", "unknown", "failed":
		f.status = status
	case "unsuccessful":
		f.status = "failed"
	default:
		return f, badRequestError{hint: "Send status as ok, error, denied, pending, unknown or failed.", param: "status"}
	}
	if f.cost = q.Get("cost"); f.cost != "" && f.cost != costUncounted && f.cost != costEstimated {
		return f, badRequestError{hint: "Send cost as estimated or uncounted.", param: "cost"}
	}
	switch f.sortBy {
	case "", "time":
		f.sortBy = "time"
	case "cost", "duration":
	default:
		return f, badRequestError{hint: "Send sort as time, cost or duration.", param: "sort"}
	}
	switch f.dir {
	case "", "desc":
		f.dir = "desc"
	case "asc":
	default:
		return f, badRequestError{hint: "Send dir as asc or desc.", param: "dir"}
	}
	var err error
	f.from, f.to, err = parseQueryRange(q.Get("from"), q.Get("to"))
	if err == nil && q.Get("from") != "" && q.Get("to") != "" {
		if _, ok := newExactRange(f.from, f.to); !ok {
			err = errBadRequest
		}
	}
	if err != nil {
		return f, badRequestHint("Send from and to as YYYY-MM-DD dates (UTC) or RFC 3339 times, with from before to and at most five years apart.")
	}
	if raw := q["day_start"]; len(raw) > 0 {
		if f.dayStart, err = parseDayStarts(raw, f.from, f.to); err != nil {
			return f, err
		}
	}
	rawLimit := q.Get("limit")
	if rawLimit == "" {
		rawLimit = q.Get("n")
	}
	f.limit, _ = strconv.Atoi(rawLimit)
	if f.limit <= 0 || f.limit > 500 {
		f.limit = 50
	}
	if f.offset, _ = strconv.Atoi(q.Get("offset")); f.offset < 0 {
		f.offset = 0
	}
	return f, nil
}

func (f memberUsageFilter) matchesStatus(r meter.Row) bool {
	switch f.status {
	case "":
		return true
	case "failed":
		return r.Status != "ok"
	default:
		return auditOutcome(r.Status) == f.status
	}
}

// memberPublicModel is the name of the model that the page shows. It is empty
// when only a name with a hidden provider is known.
func memberPublicModel(r meter.Row, showProviders bool, publicIDs map[string]bool) string {
	capStr := r.MemberCapability()
	name := r.RequestedModel
	if name == "" && strings.HasPrefix(capStr, "model:") {
		name = strings.TrimPrefix(capStr, "model:")
	}
	if r.SlotRevision > 0 || publicIDs[name] {
		return name
	}
	label := strings.TrimPrefix(name, "managed/")
	if showProviders || !strings.Contains(label, "/") || publicIDs[label] {
		return label
	}
	suffix := label[strings.IndexByte(label, '/')+1:]
	if publicIDs[suffix] {
		return suffix
	}
	return ""
}

func (g *Gateway) memberCatalogContext(ctx context.Context) (showProviders bool, publicIDs map[string]bool) {
	showProviders = g.showProviders()
	publicIDs = map[string]bool{}
	if p := principalFrom(ctx); p != nil {
		for _, c := range g.memberCapabilitiesFor(ctx, p, showProviders) {
			if c.Kind == "model" && c.Model != "" {
				publicIDs[c.Model] = true
			}
		}
	}
	return showProviders, publicIDs
}

func memberRowTokens(r meter.Row) (tokens int64, ok bool) {
	for _, d := range r.Dims {
		switch {
		case d.Dim == "input_tokens" || d.Dim == "cache_read_tokens" || d.Dim == "output_tokens" ||
			(strings.HasPrefix(d.Dim, "cache_write_") && strings.HasSuffix(d.Dim, "tokens")):
			tokens += int64(math.Round(d.Quantity))
			ok = true
		}
	}
	return tokens, ok
}

// memberComparableCost is what a request cost, to rank it, and the currency of
// that amount: USD where an exchange rate allows it, else its own. A request that
// cost nothing has zero and no currency. ok is false when the cost is not settled,
// has no price, or is in two currencies. seen collects the currencies.
func memberComparableCost(cost meter.CostSummary, unpriced bool, rates map[string]float64, seen map[string]bool) (amount float64, currency string, ok bool) {
	if unpriced || cost.PendingCostRows > 0 {
		return 0, "", false
	}
	ok = true
	for code, value := range cost.Cost {
		if value == 0 {
			continue
		}
		if rate := rates[code]; code != "USD" && rate > 0 {
			code, value = "USD", value*rate
		}
		seen[code] = true
		ok = ok && (currency == "" || currency == code)
		amount, currency = amount+value, code
	}
	return amount, currency, ok
}

func memberUsageRowFromMeter(row meter.Row) memberUsageRow {
	var rowCost map[string]float64
	charge := memberCharge(row)
	if !row.CostPending {
		if cs := row.CostSummary(); len(cs.Cost) > 0 {
			rowCost = cs.Cost
		}
	}
	pending := row.CostPending
	if charge == chargeNotBilled {
		rowCost, pending = nil, false
	}
	// Only the effective unit price belongs in member usage. Keep the
	// supplier's rate breakdown on the administrator's receipt.
	dims := slices.Clone(row.Dims)
	for i, d := range dims {
		dims[i] = meter.Dim{Dim: d.Dim, Quantity: d.Quantity, UnitPrice: d.UnitPrice, Currency: d.Currency, Cost: d.Cost, PriceStatus: d.PriceStatus}
	}
	return memberUsageRow{
		Time: row.Time, RequestID: row.RequestID, User: row.User, Key: row.Key, KeyID: row.KeyID, Client: row.Client, Capability: row.MemberCapability(),
		RequestedModel: row.RequestedModel, IsSlot: row.SlotRevision > 0, Status: row.Status, LatencyMS: row.LatencyMS, Dims: dims, Cost: rowCost, CostPending: pending, CostEstimated: row.CostEstimated && charge == "",
		Charge: charge,
		Reason: memberReasonForRow(row), memberUsageFacts: usageFacts(row, charge),
	}
}

type memberUsageMatch struct {
	ref       meter.RowRef
	at        time.Time
	requestID string
	latencyMS int64
	costVal   float64
	currency  string // of costVal
	hasCost   bool   // whether costVal compares with the others
}

func (g *Gateway) queryMemberUsage(ctx context.Context, f memberUsageFilter) (memberUsagePage, error) {
	showProviders, publicIDs := g.memberCatalogContext(ctx)
	settings, err := g.currentQuotaSettings(ctx)
	if err != nil {
		return memberUsagePage{}, err
	}
	rates, currencies := settings.ExchangeRates, map[string]bool{}
	models := map[string]bool{}
	clients := map[string]bool{}
	keys := map[string]string{}
	slotNames := map[string]bool{}
	var matches []memberUsageMatch
	var best *memberUsageMatch
	summary := memberUsageSummary{Cost: map[string]float64{}}
	var totalTokens int64
	hasTokens := false

	starts, layout := f.chart()
	buckets := make([]memberUsageBucket, len(starts))
	for i, at := range starts {
		buckets[i] = memberUsageBucket{Day: at.Format(layout), Time: at.UTC(), Cost: map[string]float64{}, ByCapability: map[string]float64{}}
	}
	// The last entry that starts at or before the request.
	bucketOf := func(at time.Time) int {
		return sort.Search(len(starts), func(i int) bool { return starts[i].After(at) }) - 1
	}

	// Strictly scope SQL and callback to authenticated user and exclude probes.
	filter := meter.UsageFilter{
		UserID:    f.user,
		From:      f.from,
		To:        f.to,
		Personal:  true,
		Evidence:  true,
		RequestID: f.requestID,
	}
	// EachOutline without a store visits every row. Check the ID before
	// collecting choices, costs or the most expensive request as well.
	err = g.Ledger.EachOutline(ctx, filter, func(ref meter.RowRef, r meter.Row) {
		if r.User != f.user || meter.IsProbe(r.Capability) || f.requestID != "" && r.RequestID != f.requestID {
			return
		}
		if !f.from.IsZero() && r.Time.Before(f.from) {
			return
		}
		if !f.to.IsZero() && !r.Time.Before(f.to) {
			return
		}
		modelName := memberPublicModel(r, showProviders, publicIDs)
		if modelName != "" {
			models[modelName] = true
		}
		if r.Client != "" {
			clients[r.Client] = true
		}
		if r.KeyID != "" {
			if existing := keys[r.KeyID]; existing == "" || existing == r.KeyID {
				keys[r.KeyID] = firstNonEmptyStr(r.Key, r.KeyID)
			}
		}
		if r.SlotRevision > 0 && r.RequestedModel != "" {
			slotNames[r.RequestedModel] = true
		}

		// Secondary filters.
		if f.key != "" && r.KeyID != f.key {
			return
		}
		// Only by the name that the page shows: another one can name a hidden provider.
		if f.model != "" && modelName != f.model {
			return
		}
		if f.client != "" && r.Client != f.client {
			return
		}
		if !f.matchesStatus(r) || f.cost != "" && !hasCost(f.cost, r, costVerdict(r)) {
			return
		}
		if f.search != "" {
			// The page writes claude-code as "Claude Code".
			haystack := strings.ToLower(strings.Join([]string{r.RequestID, modelName, r.Client, strings.ReplaceAll(r.Client, "-", " "), r.Key}, " "))
			if !strings.Contains(haystack, f.search) {
				return
			}
		}

		cost, unpriced := memberCost(r)
		costVal, currency, hasCost := memberComparableCost(cost, unpriced, rates, currencies)
		tok, hasTok := memberRowTokens(r)

		summary.Calls++
		if r.Status != "ok" {
			summary.Unsuccessful++
		}
		for cur, v := range cost.Cost {
			summary.Cost[cur] += v
		}
		summary.PendingCostRows += cost.PendingCostRows
		summary.EstimatedRequests += cost.EstimatedRequests
		missingSearch := memberCharge(r) == chargeSearchFee
		if missingSearch {
			summary.UnknownSearchFees++
		}
		if unpriced {
			summary.UnpricedRows++
		}
		if hasTok {
			totalTokens += tok
			hasTokens = true
		}

		if bi := bucketOf(r.Time); bi >= 0 {
			b := &buckets[bi]
			b.Calls++
			if r.Status != "ok" {
				b.Errors++
			}
			for cur, v := range cost.Cost {
				b.Cost[cur] += v
			}
			b.PendingCostRows += cost.PendingCostRows
			b.EstimatedRequests += cost.EstimatedRequests
			if missingSearch {
				b.UnknownSearchFees++
			}
			if unpriced {
				b.UnpricedRows++
			}
			if hasTok {
				if b.Tokens == nil {
					v := tok
					b.Tokens = &v
				} else {
					*b.Tokens += tok
				}
			}
			if usd := cost.Cost["USD"]; usd > 0 {
				b.ByCapability[r.MemberCapability()] += usd
			} else if len(cost.Cost) > 0 {
				for cur, v := range cost.Cost {
					if v > 0 && rates[cur] > 0 {
						b.ByCapability[r.MemberCapability()] += v * rates[cur]
					}
				}
			}
		}

		matches = append(matches, memberUsageMatch{
			ref:       ref,
			at:        r.Time,
			requestID: r.RequestID,
			latencyMS: r.LatencyMS,
			costVal:   costVal,
			currency:  currency,
			hasCost:   hasCost,
		})
	})
	if err != nil {
		return memberUsagePage{}, err
	}
	// Costs compare in USD. When all of them are in one other currency, they
	// compare in that one, which needs no exchange rate.
	rankedIn := "USD"
	if len(currencies) == 1 {
		for code := range currencies {
			rankedIn = code
		}
	}
	for i := range matches {
		m := &matches[i]
		m.hasCost = m.hasCost && (m.currency == "" || m.currency == rankedIn)
		if !m.hasCost {
			m.costVal = 0 // these stay in the order of time
			summary.UnrankedRows++
		} else if m.costVal > 0 && (best == nil || m.costVal > best.costVal || (m.costVal == best.costVal && m.at.After(best.at))) {
			top := *m
			best = &top
		}
	}
	if hasTokens {
		summary.Tokens = &totalTokens
	}

	// Sort across ALL matching rows before slicing page.
	asc := f.dir == "asc"
	slices.SortFunc(matches, func(a, b memberUsageMatch) int {
		switch f.sortBy {
		case "cost":
			if a.hasCost != b.hasCost {
				// A cost that does not compare comes last in both directions.
				if a.hasCost {
					return -1
				}
				return 1
			}
			if a.costVal != b.costVal {
				if a.costVal < b.costVal {
					if asc {
						return -1
					}
					return 1
				}
				if asc {
					return 1
				}
				return -1
			}
		case "duration":
			if a.latencyMS != b.latencyMS {
				if a.latencyMS < b.latencyMS {
					if asc {
						return -1
					}
					return 1
				}
				if asc {
					return 1
				}
				return -1
			}
		default: // "time"
			if !a.at.Equal(b.at) {
				if a.at.Before(b.at) {
					if asc {
						return -1
					}
					return 1
				}
				if asc {
					return 1
				}
				return -1
			}
		}
		// Deterministic tie-breaker: newest first, then request_id.
		if !a.at.Equal(b.at) {
			if a.at.After(b.at) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.requestID, a.requestID)
	})

	start := min(f.offset, len(matches))
	end := min(start+f.limit, len(matches))
	pageRefs := make([]meter.RowRef, 0, end-start+1)
	for _, m := range matches[start:end] {
		pageRefs = append(pageRefs, m.ref)
	}
	bestIdx := -1
	if best != nil {
		// Check if best is already in the current page slice.
		for i, m := range matches[start:end] {
			if m.requestID == best.requestID {
				bestIdx = i
				break
			}
		}
		if bestIdx < 0 {
			bestIdx = len(pageRefs)
			pageRefs = append(pageRefs, best.ref)
		}
	}

	fullRows, err := g.Ledger.Rows(ctx, pageRefs)
	if err != nil {
		return memberUsagePage{}, err
	}
	var mostExpensive *meter.Row
	if bestIdx >= 0 && bestIdx < len(fullRows) {
		r := fullRows[bestIdx]
		mostExpensive = &r
	}
	rows := fullRows
	if len(rows) > end-start {
		rows = rows[:end-start]
	}

	choices := memberUsageChoices{
		Models:  make([]string, 0, len(models)),
		Clients: make([]string, 0, len(clients)),
		Keys:    make([]memberUsageKeyChoice, 0, len(keys)),
	}
	for m := range models {
		choices.Models = append(choices.Models, m)
	}
	sort.Strings(choices.Models)
	for c := range clients {
		choices.Clients = append(choices.Clients, c)
	}
	sort.Strings(choices.Clients)
	for id, name := range keys {
		choices.Keys = append(choices.Keys, memberUsageKeyChoice{ID: id, Name: name})
	}
	sort.Slice(choices.Keys, func(i, j int) bool {
		if choices.Keys[i].Name != choices.Keys[j].Name {
			return choices.Keys[i].Name < choices.Keys[j].Name
		}
		return choices.Keys[i].ID < choices.Keys[j].ID
	})

	var slots []string
	if len(slotNames) > 0 {
		slots = make([]string, 0, len(slotNames))
		for s := range slotNames {
			slots = append(slots, s)
		}
		sort.Strings(slots)
	}

	return memberUsagePage{
		rows:          rows,
		matched:       len(matches),
		summary:       summary,
		buckets:       buckets,
		choices:       choices,
		slotNames:     slots,
		mostExpensive: mostExpensive,
	}, nil
}
