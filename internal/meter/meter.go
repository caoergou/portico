// Package meter records one row per use and keeps running totals.
package meter

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/quota/cost"
)

// UnpricedSearchFee marks a fee excluded from the settled token amount.
const UnpricedSearchFee = "unpriced_search_fee"

// Counted reports whether the provider counted this dimension. The mark for a
// missing fee has no quantity.
func (d Dim) Counted() bool { return d.Dim != UnpricedSearchFee }

func (r Row) HasUnpricedSearch() bool {
	return slices.ContainsFunc(r.Dims, func(d Dim) bool { return d.Dim == UnpricedSearchFee && d.PriceStatus == "unknown" })
}

// CacheWriteBreakdown records the quantities and the two selected rates
// behind a single cache_write_tokens dimension. Rates are in millionths
// of RateCurrency per million tokens, before any settlement conversion.
type CacheWriteBreakdown struct {
	RateCurrency     string `json:"rate_currency,omitempty"`
	FiveMinuteTokens int64  `json:"five_minute_tokens"`
	OneHourTokens    int64  `json:"one_hour_tokens"`
	FiveMinuteRate   *int64 `json:"five_minute_rate,omitempty"`
	OneHourRate      *int64 `json:"one_hour_rate,omitempty"`
}

// Dim is one metered quantity in a row.
type Dim struct {
	CacheWrite  *CacheWriteBreakdown `json:"cache_write,omitempty"`
	Dim         string               `json:"dim"`
	Quantity    float64              `json:"quantity"`
	UnitPrice   float64              `json:"unit_price"`
	Currency    string               `json:"currency,omitempty"`
	Cost        float64              `json:"cost"`
	PriceStatus string               `json:"price_status,omitempty"`
}

// Quantity-only dimensions have no price to add. A recorded price needs a
// currency even when the rate is zero. Otherwise a partial sum can look final.
func (d Dim) hasPrice() bool {
	return d.Currency != "" || d.Cost != 0 || d.UnitPrice != 0 || d.PriceStatus == "known"
}

// costCurrency identifies a price that can contribute to a nonnegative
// amount. A negative or non-finite dim cannot be offset by another dim.
func (d Dim) costCurrency() string {
	if d.Cost >= 0 && d.Cost <= math.MaxFloat64 {
		return cost.Currency(d.Currency)
	}
	return ""
}

// Unknown prices have no numeric unit price or cost on the wire. An explicit
// zero price is still serialized as zero.
func (d Dim) MarshalJSON() ([]byte, error) {
	if d.PriceStatus == "unknown" {
		return json.Marshal(struct {
			Dim         string               `json:"dim"`
			Quantity    float64              `json:"quantity"`
			PriceStatus string               `json:"price_status"`
			CacheWrite  *CacheWriteBreakdown `json:"cache_write,omitempty"`
		}{d.Dim, d.Quantity, d.PriceStatus, d.CacheWrite})
	}
	type plain Dim
	return json.Marshal(plain(d))
}

// SlotNeeds describes only the features used by a fixed-name request.
// Do not record tool names, arguments, provider selections or session data.
type SlotNeeds struct {
	Hosted     bool `json:"hosted,omitempty"`
	Tools      bool `json:"tools"`
	Bound      bool `json:"bound"`
	Restricted bool `json:"restricted"`
}

// Attempt records an actual outbound model call. Rejected candidates never appear here.
type Attempt struct {
	Funding           *FundingSource `json:"funding,omitempty"`
	ConnectionID      string         `json:"connection_id,omitempty"`
	DeploymentID      string         `json:"deployment_id,omitempty"`
	SupplierName      string         `json:"supplier_name,omitempty"`
	SupplierID        string         `json:"supplier_id,omitempty"` // Registered supplier at dispatch time, if known.
	ID                string         `json:"attempt_id"`
	Plugin            string         `json:"plugin"`
	UpstreamModel     string         `json:"upstream_model"`
	Protocol          string         `json:"protocol"`
	Revision          uint64         `json:"revision,omitempty"`
	EgressName        string         `json:"egress_name,omitempty"`
	EgressFailure     string         `json:"egress_failure,omitempty"`
	Egress            string         `json:"egress,omitempty"`
	ProviderRequestID string         `json:"provider_request_id,omitempty"`
	FirstByteMS       *int64         `json:"first_byte_ms,omitempty"`
	QuotaExempt       bool           `json:"quota_exempt"`
	Stream            *bool          `json:"stream,omitempty"`
	Status            string         `json:"status"`
	FailureClass      string         `json:"failure_class,omitempty"`
	HTTPStatus        int            `json:"http_status,omitempty"` // upstream HTTP status, absent on transport failure
	LatencyMS         int64          `json:"latency_ms"`
	Dims              []Dim          `json:"dims,omitempty"`
	Warnings          []string       `json:"warnings,omitempty"`

	// Facts about the call, for administrators. They hold no request or reply
	// text except ProviderMessage.
	AccountName    string `json:"account_name,omitempty"`    // the provider account's name at that time
	ClientProtocol string `json:"client_protocol,omitempty"` // what the client spoke; empty for a test
	Converted      bool   `json:"converted,omitempty"`       // the gateway translated between the two protocols
	EndedBy        string `json:"ended_by,omitempty"`        // who broke off a call without a complete reply (Ended*)
	NotSwitched    string `json:"not_switched,omitempty"`    // why another provider was not tried (NotSwitched*)
	// Milliseconds after the call started; absent for a step that was not reached.
	ConnectedMS *int64 `json:"connected_ms,omitempty"`
	SentMS      *int64 `json:"sent_ms,omitempty"`
	RepliedMS   *int64 `json:"replied_ms,omitempty"`

	RequestLine  string `json:"request_line,omitempty"`  // method and address, without query
	Endpoint     string `json:"endpoint,omitempty"`      // host and path of a failed call, without query
	FailureStage string `json:"failure_stage,omitempty"` // where a call without a complete reply stopped (model.Stage*)
	TimedOut     bool   `json:"timed_out,omitempty"`
	ErrorType    string `json:"error_type,omitempty"`
	ErrorCode    string `json:"error_code,omitempty"`
	ErrorParam   string `json:"error_param,omitempty"`
	ReplyFormat  string `json:"reply_format,omitempty"` // json | stream | empty | other
	ReplyBytes   int64  `json:"reply_bytes,omitempty"`
	// Test marks an administrator's route test. It stays out of traffic statistics.
	Test bool `json:"test,omitempty"`
	// ProviderMessage is the provider's explanation of a failed test, redacted
	// and bounded. Tests send a fixed prompt; a member's request never sets it.
	ProviderMessage string `json:"provider_message,omitempty"`
	// Exchange is the text of a failed call. It is stored apart from the row and
	// is never part of its JSON: lists, statistics, exports and member views
	// read rows (see AttemptExchanges).
	Exchange *AttemptExchange `json:"-"`

	SlotNeeds *SlotNeeds `json:"slot_needs,omitempty"` // nil for other traffic and older records

	// Dispatch-time evidence independent of the priced dimensions. A zero
	// cache read can be reported even when no read price is configured.
	ContextThresholdTokens int64 `json:"context_threshold_tokens,omitempty"`
	CacheReadZero          bool  `json:"cache_read_zero,omitempty"`
}

// Who broke off a call that has no complete reply.
const (
	EndedByClient   = "client"
	EndedByProvider = "provider"
	EndedByGateway  = "gateway_timeout"
	EndedUnknown    = "unknown"
)

// Why a failed request stayed with its provider although another one could
// take the model.
const (
	NotSwitchedClientGone  = "client_gone"
	NotSwitchedOutputSent  = "output_sent"  // the client already received part of the answer
	NotSwitchedUsage       = "usage"        // the provider reported usage
	NotSwitchedMayRun      = "may_run"      // the provider may have accepted the request
	NotSwitchedSameAnswer  = "same_answer"  // the refusal concerns the request itself
	NotSwitchedFixedChoice = "fixed_choice" // the request may go to one provider only
)

// SkippedChannel is a standby ruled out before any supplier request.
type SkippedChannel struct {
	ConnectionID string `json:"connection_id,omitempty"`
	DeploymentID string `json:"deployment_id,omitempty"`
	Revision     uint64 `json:"revision,omitempty"`
	AccountName  string `json:"account_name,omitempty"`
	Protocol     string `json:"protocol,omitempty"` // upstream protocol of the skipped deployment
	// A conversion refusal records only the two public formats, once per
	// rejected protocol. No account was selected or attempted.
	ClientProtocol string `json:"client_protocol,omitempty"`
	SuggestModel   bool   `json:"suggest_model,omitempty"` // only unconstrained requests can switch models
	Plugin         string `json:"plugin"`
	Reason         string `json:"reason"`
}

// ProbeCapability prefixes rows written by an administrator's provider test.
// Tests are an organization cost: they stay out of personal usage and limits.
const ProbeCapability = "channel:probe/"

// IsProbe reports whether a capability names a provider test.
func IsProbe(capability string) bool { return strings.HasPrefix(capability, ProbeCapability) }

// Row is one use of a capability.
type Row struct {
	reconciled     bool             // in-memory projection of a verified part of a whole receipt
	Time           time.Time        `json:"time"`
	RequestID      string           `json:"request_id"`
	User           string           `json:"user"`
	Key            string           `json:"key,omitempty"`
	KeyID          string           `json:"key_id,omitempty"`
	Client         string           `json:"client,omitempty"`
	ClientIP       string           `json:"-"` // see Source; read with AddSources
	ClientVersion  string           `json:"-"`
	Origin         string           `json:"origin,omitempty"` // Origin*; empty when it was not recorded
	Tested         string           `json:"tested,omitempty"` // what a test was about: TestedRoute or a feature
	Capability     string           `json:"capability"`
	Plugin         string           `json:"plugin"`
	ChannelID      string           `json:"channel_id,omitempty"`
	DeploymentID   string           `json:"deployment_id,omitempty"`
	RequestedModel string           `json:"requested_model,omitempty"`
	SlotRevision   int64            `json:"slot_revision,omitempty"`
	SessionKeyHash string           `json:"session_key_hash,omitempty"`
	SessionSource  string           `json:"session_source,omitempty"`
	UpstreamModel  string           `json:"upstream_model,omitempty"`
	Protocol       string           `json:"protocol,omitempty"`
	Status         string           `json:"status"` // ok | error | denied | unknown | pending | succeeded | failed | aborted
	CostPending    bool             `json:"cost_pending,omitempty"`
	CostEstimated  bool             `json:"cost_estimated,omitempty"`
	QuotaExempt    bool             `json:"quota_exempt,omitempty"`
	Error          string           `json:"error,omitempty"`
	Refusal        *cost.Refusal    `json:"-"` // shared limits require a role-specific projection
	LatencyMS      int64            `json:"latency_ms"`
	Upload         *Upload          `json:"upload,omitempty"` // before LatencyMS starts
	Microdollars   *int64           `json:"microdollars,omitempty"`
	Currency       string           `json:"currency,omitempty"`
	PriceSource    string           `json:"price_source,omitempty"`
	PrincipalKind  *string          `json:"principal_kind,omitempty"`
	BillingGroupID *string          `json:"billing_group_id,omitempty"`
	RunID          *string          `json:"run_id,omitempty"`
	Dims           []Dim            `json:"dims,omitempty"`
	Attempts       []Attempt        `json:"attempts,omitempty"`
	Skipped        []SkippedChannel `json:"skipped_channels,omitempty"`

	AttemptsUnknown bool `json:"-"` // unreadable evidence when loading a full row

	PricingVersion     string `json:"pricing_version,omitempty"`
	BilledServiceTier  string `json:"billed_service_tier,omitempty"`
	ContextTierApplied int    `json:"context_tier_applied,omitempty"`
	NativeCurrency     string `json:"native_currency,omitempty"`
	NativeCostMicros   int64  `json:"native_cost_micros,omitempty"`
	FXRateBps          int64  `json:"fx_rate_bps,omitempty"`
	SettledCostMicros  int64  `json:"settled_cost_micros,omitempty"`
	OrgShareBps        int    `json:"org_share_bps,omitempty"`
}

// Ledger records usage rows in an attached SQLite/PostgreSQL store, or keeps recent rows in memory when no store is attached.
type Ledger struct {
	mu         sync.RWMutex
	store      LedgerStore
	writeErr   error
	rows       []Row
	max        int
	spend      map[string]Spend // UTC month and user; includes evicted rows
	memEvents  map[string]LedgerEvent
	memOrder   []string
	exchanges  []storedExchange
	memUploads map[string]*Upload // by request ID, for memEvents
	memSources map[string]memorySource
}

// New creates an in-memory ledger. Call AttachStore or NewWithStore to persist rows in SQLite or PostgreSQL.
func New() *Ledger {
	return &Ledger{
		max:       5000,
		spend:     map[string]Spend{},
		memEvents: map[string]LedgerEvent{},
	}
}

// 按最后一次实际出站尝试补齐缺省的行级归属字段；若已有非空行级连接或部署标识与最后一次尝试冲突，
// 则原样返回，避免跨连接撕裂归属或混拼其他归属字段。
func fillAttributionFromAttempts(plugin, channelID, deploymentID, upstreamModel, protocol string, attempts []Attempt) (string, string, string, string, string) {
	if len(attempts) == 0 {
		return plugin, channelID, deploymentID, upstreamModel, protocol
	}
	last := attempts[len(attempts)-1]
	if (deploymentID != "" && deploymentID != last.DeploymentID) || (channelID != "" && channelID != last.ConnectionID) {
		return plugin, channelID, deploymentID, upstreamModel, protocol
	}
	if plugin == "" {
		plugin = last.Plugin
	}
	if channelID == "" {
		channelID = last.ConnectionID
	}
	if deploymentID == "" {
		deploymentID = last.DeploymentID
	}
	if upstreamModel == "" {
		upstreamModel = last.UpstreamModel
	}
	if protocol == "" {
		protocol = last.Protocol
	}
	return plugin, channelID, deploymentID, upstreamModel, protocol
}

func (r *Row) prepareCost() {
	// 若行级归属字段缺省且存在实际出站尝试，通过共享规则对齐最后一次出站尝试的渠道与部署归属。
	r.Plugin, r.ChannelID, r.DeploymentID, r.UpstreamModel, r.Protocol = fillAttributionFromAttempts(
		r.Plugin, r.ChannelID, r.DeploymentID, r.UpstreamModel, r.Protocol, r.Attempts,
	)
	if r.Microdollars != nil && cost.SettlementCurrency(r.Currency) == "" {
		r.Microdollars, r.Currency, r.PriceSource, r.CostPending = nil, "", "unknown", true
	}
	check := func(dims []Dim) {
		for i := range dims {
			if r.Microdollars == nil && dims[i].hasPrice() && dims[i].costCurrency() == "" {
				r.CostPending = true
			}
			if dims[i].PriceStatus == "unknown" && dims[i].Dim != UnpricedSearchFee {
				r.CostPending = true
			}
		}
	}
	check(r.Dims)
	explicitSettled := r.Microdollars != nil && KnownPriceSource(r.PriceSource)
	if r.Status == "pending" || r.Status == "unknown" || r.PriceSource == "unknown" || (strings.HasPrefix(r.Capability, "model:") && (r.Status == "ok" || r.Status == "succeeded") && !hasSettledModelDims(r.Dims, explicitSettled)) {
		r.CostPending = true
	}
	for _, a := range r.Attempts {
		check(a.Dims)
		if a.Status == "unknown" || (a.HTTPStatus >= 200 && a.HTTPStatus < 300 && strings.HasPrefix(r.Capability, "model:") && !hasSettledModelDims(a.Dims, explicitSettled)) {
			r.CostPending = true
		}
	}
	if r.CostEstimated {
		micros, _, ok := r.SettledAmount()
		r.CostEstimated = ok && canMarkEstimate(micros, r.Status, r.PriceSource, r.Dims, r.Attempts)
	}
}

// A measured output can round to zero. A local refusal or a series of
// unsuccessful responses without usage has no output to estimate.
func canMarkEstimate(micros int64, status, source string, dims []Dim, attempts []Attempt) bool {
	if status == "denied" || source == "no_egress" || (Row{Dims: dims}).HasUnpricedSearch() {
		return false
	}
	if micros != 0 || len(dims) > 0 || len(attempts) == 0 {
		return true
	}
	return slices.ContainsFunc(attempts, func(a Attempt) bool {
		return len(a.Dims) > 0 || a.HTTPStatus >= 200 && a.HTTPStatus < 300 && a.FirstByteMS != nil
	})
}

// KnownPriceSource reports whether a stored price source names a real price.
func KnownPriceSource(source string) bool {
	switch source {
	case "rate_card", "provider", "catalog", "base_model":
		return true
	}
	return strings.HasPrefix(source, "official:") || strings.HasPrefix(source, "catalog:")
}

func hasSettledModelDims(dims []Dim, allowExplicitInputOnly bool) bool {
	var input, output, knownModality, hasUnknown bool
	for _, d := range dims {
		if d.PriceStatus == "unknown" && d.Dim != UnpricedSearchFee {
			hasUnknown = true
		}
		switch d.Dim {
		case "input_tokens":
			input = true
		case "output_tokens":
			output = true
		case "characters", "audio_seconds", "images", "search_units":
			if d.PriceStatus == "known" {
				knownModality = true
			}
		}
	}
	if input && output {
		return true
	}
	if !hasUnknown && knownModality {
		return true
	}
	if !hasUnknown && allowExplicitInputOnly && input {
		return true
	}
	return false
}

func (l *Ledger) keep(r Row) {
	key := r.Time.UTC().Format("2006-01") + "|" + r.User
	total, ok := l.spend[key]
	if !ok {
		total = newSpend()
	}
	total.add(r)
	l.spend[key] = total
	l.rows = append(l.rows, r)
	if n := len(l.rows) - l.max; n > 0 {
		evicted := l.rows[:n]
		l.rows = l.rows[n:]
		l.dropExchanges(evicted)
		for _, old := range evicted {
			delete(l.memSources, old.RequestID)
		}
	}
}

// Record appends a row.
func (l *Ledger) Record(r Row) error {
	return l.record(r)
}

// RecordDurable commits a row before publishing dependent evidence records.
func (l *Ledger) RecordDurable(r Row) error {
	return l.record(r)
}

func (l *Ledger) record(r Row) error {
	r.prepareCost()
	r.Refusal = refusalFor(r.Status, r.Refusal)
	r.Origin = originOf(r.Capability, r.Origin)
	l.mu.RLock()
	writeErr := l.writeErr
	st := l.store
	l.mu.RUnlock()
	if writeErr != nil {
		return writeErr
	}
	if st != nil {
		if err := l.insertRowToStore(context.Background(), st, r); err != nil {
			l.mu.Lock()
			if l.writeErr == nil {
				l.writeErr = err
			}
			l.mu.Unlock()
			return err
		}
		return nil
	}

	l.mu.Lock()
	if l.writeErr != nil {
		err := l.writeErr
		l.mu.Unlock()
		return err
	}
	if l.store != nil {
		st = l.store
		l.mu.Unlock()
		if err := l.insertRowToStore(context.Background(), st, r); err != nil {
			l.mu.Lock()
			if l.writeErr == nil {
				l.writeErr = err
			}
			l.mu.Unlock()
			return err
		}
		return nil
	}
	l.keepSource(r.RequestID, Source{IP: r.ClientIP, Version: r.ClientVersion, Origin: r.Origin}, r.Time)
	r.ClientIP, r.ClientVersion = "", ""
	l.keep(r)
	l.keepExchanges(r.RequestID, r.Attempts)
	l.mu.Unlock()
	return nil
}

// WriteError reports the first failed append. Restart after repairing storage.
func (l *Ledger) WriteError() error {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.writeErr
}

// Close is retained for lifecycle symmetry; attached database stores are closed by their owner.
func (l *Ledger) Close() error {
	return nil
}

// Each calls fn for every row kept in memory or attached SQLite store, oldest first.
// fn must not call back into the ledger or its store. Rows of a store are read one at
// a time, so reading can fail after some of them: the caller must discard its results
// on error.
func (l *Ledger) Each(fn func(Row)) error {
	if st := l.attachedStore(); st != nil {
		return eachRowFromStore(context.Background(), st, UsageFilter{}, fn)
	}
	l.mu.RLock()
	rows := make([]Row, len(l.rows))
	copy(rows, l.rows)
	l.mu.RUnlock()
	for _, r := range rows {
		r.Refusal = copyRefusal(r.Refusal)
		fn(r)
	}
	return nil
}

// EachSince visits rows created at or after from, oldest first. With a store
// attached the time filter runs in SQL, so frequent dashboards avoid a full scan.
// The rules of Each apply to fn and to an error.
func (l *Ledger) EachSince(ctx context.Context, from time.Time, fn func(Row)) error {
	if st := l.attachedStore(); st != nil {
		return eachRowFromStore(ctx, st, UsageFilter{From: from}, fn)
	}
	l.mu.RLock()
	rows := make([]Row, 0, len(l.rows))
	for _, r := range l.rows {
		if !r.Time.Before(from) {
			rows = append(rows, r)
		}
	}
	l.mu.RUnlock()
	for _, r := range rows {
		r.Refusal = copyRefusal(r.Refusal)
		fn(r)
	}
	return nil
}

// EachPersonal visits one member's own rows created in [from, to), oldest
// first, leaving out provider tests. With a store the filter runs in SQL. The rules
// of Each apply to fn and to an error.
func (l *Ledger) EachPersonal(ctx context.Context, user string, from, to time.Time, fn func(Row)) error {
	return l.EachPersonalKey(ctx, user, "", from, to, fn)
}

// EachPersonalKey is EachPersonal for the rows of one personal key; an empty
// key visits all of the member's rows.
func (l *Ledger) EachPersonalKey(ctx context.Context, user, key string, from, to time.Time, fn func(Row)) error {
	filter := UsageFilter{UserID: user, KeyID: key, From: from, To: to, Personal: true}
	if st := l.attachedStore(); st != nil {
		return eachRowFromStore(ctx, st, filter, fn)
	}
	l.mu.RLock()
	rows := make([]Row, 0, len(l.rows))
	for _, r := range l.rows {
		if r.User == user && (key == "" || r.KeyID == key) && !IsProbe(r.Capability) && !r.Time.Before(from) && r.Time.Before(to) {
			rows = append(rows, r)
		}
	}
	l.mu.RUnlock()
	for _, r := range rows {
		r.Refusal = copyRefusal(r.Refusal)
		fn(r)
	}
	return nil
}

// CostSummary preserves known subtotals when some requests still lack prices or usage.
type CostSummary struct {
	Cost              map[string]float64 `json:"cost"`
	PendingCostRows   int                `json:"pending_cost_rows"`
	EstimatedRequests int                `json:"estimated_requests,omitempty"`
}

func (s *CostSummary) Add(amount CostSummary) {
	if s.Cost == nil {
		s.Cost = map[string]float64{}
	}
	for currency, cost := range amount.Cost {
		s.Cost[currency] += cost
	}
	s.PendingCostRows += amount.PendingCostRows
	s.EstimatedRequests += amount.EstimatedRequests
}

// A legacy row can have a final status and a cleared pending flag even
// though its currency does not identify a usable amount. Leave the stored
// evidence intact while reporting the same verdict on reduced reads.
func recordedCost(currency string, amount *int64, source, status string, pending, estimated bool) (string, bool, bool) {
	code := cost.SettlementCurrency(currency)
	pending = pending || status == "pending" || code == ""
	if pending || amount == nil || *amount < 0 || source == "unknown" {
		return currency, pending, false
	}
	return code, false, estimated && status != "unknown" && strings.TrimSpace(source) != "unknown"
}

// CostSettled reports whether the whole cost of a request is known. It is the one
// rule for that: every answer and export asks it.
func (r Row) CostSettled() bool {
	if r.CostPending || r.Status == "pending" || r.Status == "unknown" || strings.TrimSpace(r.PriceSource) == "unknown" {
		return false
	}
	if r.Microdollars != nil {
		_, _, ok := r.ownAmount()
		return ok
	}
	// Only a row in memory lacks the amount that the store works out.
	return len(r.Dims) > 0 && !slices.ContainsFunc(r.Dims, func(d Dim) bool { return d.PriceStatus == "unknown" || d.costCurrency() == "" })
}

// SettledAmount is the whole cost of a request as one amount in millionths, when
// it is settled.
func (r Row) SettledAmount() (micros int64, currency string, ok bool) {
	if !r.CostSettled() {
		return 0, "", false
	}
	if r.Microdollars == nil {
		r.Microdollars, r.Currency, _ = extractRowDimsCost(r)
	}
	return r.ownAmount()
}

// ownAmount is the recorded amount. A missing currency is USD, as the writers
// store it. A negative amount and a currency that is none say nothing.
func (r Row) ownAmount() (micros int64, currency string, ok bool) {
	currency = cost.SettlementCurrency(r.Currency)
	if r.Microdollars == nil || *r.Microdollars < 0 || currency == "" {
		return 0, "", false
	}
	return *r.Microdollars, currency, true
}

// CostSummary is what one request is known to have cost. A running request has no
// cost yet, whatever is recorded with it, and counts as one without a settled cost.
func (r Row) CostSummary() CostSummary {
	s := CostSummary{Cost: map[string]float64{}}
	if !r.CostSettled() || r.HasUnpricedSearch() {
		s.PendingCostRows = 1
	} else if r.CostEstimated {
		s.EstimatedRequests = 1
	}
	if r.Status == "pending" {
		return s
	}
	if !r.CostPending && r.PriceSource != "unknown" && (r.PriceSource != "dims" || r.reconciled) {
		if micros, currency, ok := r.ownAmount(); ok {
			s.Cost[currency] = float64(micros) / 1_000_000
			return s
		}
	}
	for _, d := range r.Dims {
		if code := d.costCurrency(); d.PriceStatus != "unknown" && code != "" {
			s.Cost[code] = min(s.Cost[code]+d.Cost, math.MaxInt64/1e6)
		}
	}
	return s
}

// Recent returns the newest rows, optionally for one user. A member's rows
// leave out provider tests.
func (l *Ledger) Recent(user string, n int) ([]Row, error) {
	return l.RecentForKey(user, "", n)
}

// RecentForKey is Recent for the rows of one personal key; an empty key reads
// all of the member's rows. With a store the filter runs in SQL.
func (l *Ledger) RecentForKey(user, key string, n int) ([]Row, error) {
	if st := l.attachedStore(); st != nil {
		return l.recentFromStore(context.Background(), st, user, key, n)
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	var out []Row
	for i := len(l.rows) - 1; i >= 0 && len(out) < n; i-- {
		if user == "" || l.rows[i].User == user && (key == "" || l.rows[i].KeyID == key) && !IsProbe(l.rows[i].Capability) {
			r := l.rows[i]
			r.Refusal = copyRefusal(r.Refusal)
			out = append(out, r)
		}
	}
	return out, nil
}

// Total is spend and quantity for one group of rows.
type Total struct {
	User       string             `json:"user,omitempty"`
	Capability string             `json:"capability,omitempty"`
	Calls      int                `json:"calls"`
	Quantities map[string]float64 `json:"quantities"`
	CostSummary
}

// Totals groups rows by user and/or capability. Pass "" to sum over all users.
func (l *Ledger) Totals(user string, byUser, byCapability bool) ([]Total, error) {
	return l.totals(user, byUser, byCapability, nil)
}

// MemberCapability uses the entry point recorded at dispatch. A slot can move
// to a model the caller cannot see, including on a refused request.
func (r Row) MemberCapability() string {
	if r.SlotRevision > 0 {
		return "model:" + r.RequestedModel
	}
	return r.Capability
}

// MemberTotals groups before summing so direct calls and slot calls to the
// same model remain distinct. Operator totals keep the actual capability.
func (l *Ledger) MemberTotals(user string) ([]Total, error) {
	return l.totals(user, false, true, Row.MemberCapability)
}

func (l *Ledger) totals(user string, byUser, byCapability bool, project func(Row) string) ([]Total, error) {
	groups := map[string]*Total{}
	err := l.EachCost(context.Background(), UsageFilter{UserID: user, Personal: user != ""}, true, func(r Row) {
		key := ""
		t := Total{}
		if byUser {
			key += r.User
			t.User = r.User
		}
		key += "|"
		if byCapability {
			if project != nil {
				r.Capability = project(r)
			}
			key += r.Capability
			t.Capability = r.Capability
		}
		g := groups[key]
		if g == nil {
			t.Quantities = map[string]float64{}

			g = &t
			groups[key] = g
		}
		g.Calls++
		g.Add(r.CostSummary())
		for _, d := range r.Dims {
			if d.Counted() {
				g.Quantities[d.Dim] += d.Quantity
			}
		}
	})
	if err != nil {
		return nil, err
	}
	out := make([]Total, 0, len(groups))
	for _, g := range groups {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].User != out[j].User {
			return out[i].User < out[j].User
		}
		return out[i].Capability < out[j].Capability
	})
	return out, nil
}
