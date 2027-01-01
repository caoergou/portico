package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

var focusCSVColumns = []string{
	"BillingPeriodStart",
	"BillingPeriodEnd",
	"ChargePeriodStart",
	"ChargePeriodEnd",
	"ChargeCategory",
	"ServiceCategory",
	"ServiceName",
	"ProviderName",
	"PublisherName",
	"ResourceId",
	"ResourceName",
	"ConsumedQuantity",
	"ConsumedUnit",
	"PricingQuantity",
	"PricingUnit",
	"ListCost",
	"BilledCost",
	"EffectiveCost",
	"BillingCurrency",
	"x_tollarch_request_id",
	"x_tollarch_user_id",
	"x_tollarch_key_id",
	"x_tollarch_deployment_id",
	"x_tollarch_status",
	"x_tollarch_price_source",
	"x_tollarch_cost_pending",
	"x_tollarch_principal_kind",
	"x_tollarch_billing_group_id",
	"x_tollarch_run_id",
	"x_tollarch_native_cost",
	"x_tollarch_native_currency",
	"x_tollarch_fx_rate",
	"x_tollarch_funding_mode", "x_tollarch_subscription_id", "x_tollarch_subscription_label",
	"x_tollarch_subscription_estimate", "x_tollarch_subscription_estimate_currency",
	"x_tollarch_subscription_ids", "x_tollarch_selected_subscription_id", "x_tollarch_selected_deployment_ids",
	"x_tollarch_charge",
	"x_tollarch_admin_test",
	"x_tollarch_quota_exempt",
	"x_tollarch_cost_estimated",
}

type focusQuery struct {
	funding, subscription, model string
	user                         string
	capability                   string
	status                       string
	billingState                 string
	excludeSubscriptionZeros     bool
	requestID                    string
	billingGroupID               string
	runID                        string
	unallocated                  bool
	excludeTests                 bool
	from                         time.Time
	to                           time.Time
}

// Only the bill and its CSV export classify rows by billing state. The
// general usage summary also calls parseFOCUSQuery and ignores these fields.
func parseBillingQuery(r *http.Request) (focusQuery, error) {
	out, err := parseFOCUSQuery(r)
	if err != nil {
		return focusQuery{}, err
	}
	q := r.URL.Query()
	out.billingState = q.Get("billing_state")
	if len(q["billing_state"]) > 1 {
		return focusQuery{}, badRequestHint("Choose one billing_state.")
	}
	switch out.billingState {
	case "", "settled", costEstimated, "zero", chargeNotBilled, chargeUnpriced, chargeSearchFee, chargePending, "running":
	default:
		return focusQuery{}, badRequestHint("Choose a valid billing_state.")
	}
	if q.Has("subscription_zeros") {
		if out.billingState != "zero" || len(q["subscription_zeros"]) != 1 || q.Get("subscription_zeros") != "exclude" {
			return focusQuery{}, badRequestHint("Use subscription_zeros=exclude only with billing_state=zero.")
		}
		out.excludeSubscriptionZeros = true
	}
	return out, nil
}

func parseFOCUSQuery(r *http.Request) (focusQuery, error) {
	const maxLegacyLimit = 1_000_000
	q := r.URL.Query()
	if q.Has("team_id") {
		return focusQuery{}, badRequestHint("Use billing_group_id instead of team_id.")
	}
	out := focusQuery{
		funding: q.Get("funding"), subscription: q.Get("subscription"), model: q.Get("model"),
		user:           q.Get("user"),
		capability:     q.Get("capability"),
		status:         q.Get("status"),
		requestID:      q.Get("request_id"),
		billingGroupID: q.Get("billing_group_id"),
		runID:          q.Get("run_id"),
	}
	switch q.Get("unallocated") {
	case "", "false":
	case "true":
		out.unallocated = true
	default:
		return focusQuery{}, badRequestHint("Set unallocated to true or false.")
	}
	if out.unallocated && out.billingGroupID != "" {
		return focusQuery{}, badRequestHint("Choose a billing group or Unallocated.")
	}
	switch q.Get("tests") {
	case "", "include":
	case "exclude":
		out.excludeTests = true
	default:
		return focusQuery{}, badRequestHint("Set tests to include or exclude.")
	}

	if monthRaw := strings.TrimSpace(q.Get("month")); monthRaw != "" {
		mTime, err := time.Parse("2006-01", monthRaw)
		if err != nil {
			return focusQuery{}, badRequestHint("Enter month as YYYY-MM.")
		}
		out.from = time.Date(mTime.Year(), mTime.Month(), 1, 0, 0, 0, 0, time.UTC)
		out.to = out.from.AddDate(0, 1, 0)
	}
	if fromRaw := strings.TrimSpace(q.Get("from")); fromRaw != "" {
		t, _, err := parseQueryTime(fromRaw)
		if err != nil {
			return focusQuery{}, badRequestHint("Enter from as YYYY-MM-DD or an RFC 3339 timestamp.")
		}
		out.from = t
	}
	if toRaw := strings.TrimSpace(q.Get("to")); toRaw != "" {
		t, err := parseQueryEnd(toRaw)
		if err != nil {
			return focusQuery{}, badRequestHint("Enter to as YYYY-MM-DD or an RFC 3339 timestamp.")
		}
		out.to = t
	}
	if !out.from.IsZero() && !out.to.IsZero() && !out.from.Before(out.to) {
		return focusQuery{}, badRequestHint("Start the period before it ends.")
	}

	// 兼容旧链接中的 limit 参数，导出始终包含筛选范围内的全部记录。
	if limitRaw := strings.TrimSpace(q.Get("limit")); limitRaw != "" {
		n, err := strconv.Atoi(limitRaw)
		if err != nil || n <= 0 || n > maxLegacyLimit {
			return focusQuery{}, badRequestHint("Enter limit as an integer from 1 to 1000000.")
		}
	}
	return out, nil
}

func parseQueryTime(raw string) (time.Time, bool, error) {
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), true, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC(), false, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	return t.UTC(), false, err
}

// parseQueryEnd reads the excluded end of a period. A date includes that UTC
// day, so the period ends at the next midnight; an RFC 3339 time is exact.
func parseQueryEnd(raw string) (time.Time, error) {
	t, dateOnly, err := parseQueryTime(raw)
	if err == nil && dateOnly {
		t = t.AddDate(0, 0, 1)
	}
	return t, err
}

// handleUsageExportFOCUS exports usage ledger history in FinOps FOCUS v1.3 compatible CSV format.
// Route mounting in gateway.go occurs during integration/Wave 3; this handler enforces admin-only auth (INV-10),
// unknown-cost truthiness (INV-03/INV-14), and CSV formula injection neutralization.
func (g *Gateway) handleUsageExportFOCUS(w http.ResponseWriter, r *http.Request) {
	if w.Header().Get("X-Tollarch-Request-Id") == "" {
		w.Header().Set("X-Tollarch-Request-Id", newID())
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Authorization, X-API-Key, Cookie")

	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"error": map[string]string{"type": "method_not_allowed", "message": "method not allowed"},
		})
		return
	}

	if g.Cfg != nil && g.Cfg.Profile == "selfhost" && hasKeyHeader(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"error": map[string]string{"type": "permission_error", "message": "Sign in as an administrator to export usage."},
		})
		return
	}
	p := principalFrom(r.Context())
	if p == nil {
		if g.Access == nil || g.Cfg == nil {
			writeErr(w, access.ErrUnauthenticated)
			return
		}
		var err error
		p, _, err = g.authenticatePortal(r)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	if !p.Admin {
		writeErr(w, fmt.Errorf("%w: admin only", access.ErrNotEntitled))
		return
	}

	if g.Ledger == nil || (g.Cfg != nil && g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil) {
		writeErr(w, errLedgerUnavailable)
		return
	}

	filter, err := parseBillingQuery(r)
	if err != nil {
		writeErr(w, err)
		return
	}

	now := g.router().nowTime().UTC()
	var cw *csv.Writer
	var writeErr error
	startCSV := func() error {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tollarch-focus-usage-%s.csv"`, now.Format("20060102")))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		cw = csv.NewWriter(w)
		if err := cw.Write(focusCSVColumns); err != nil {
			writeErr = err
			return err
		}
		return nil
	}
	err = g.visitUsageEventsForExport(r, filter, func(ev meter.LedgerEvent, bill billingResult) error {
		if err := r.Context().Err(); err != nil {
			return err
		}
		if cw == nil {
			if err := startCSV(); err != nil {
				return err
			}
		}
		if err := cw.Write(formatFOCUSSelection(ev, bill, filter.subscription, now)); err != nil {
			writeErr = err
			return err
		}
		return nil
	})
	if err != nil {
		canceled := isUsageClientDisconnect(r.Context(), err, writeErr != nil)
		if canceled {
			logUsageClientDisconnect(w, "usage export canceled by client", err)
		} else {
			logUsageReadError(w, "could not read usage export", err)
		}
		if cw == nil && !canceled {
			setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read usage export.")
			return
		}
		// Abort the transport so a partial or empty CSV cannot complete as a successful download.
		panic(http.ErrAbortHandler)
	}
	if cw == nil {
		if err := startCSV(); err != nil {
			if isUsageClientDisconnect(r.Context(), err, true) {
				logUsageClientDisconnect(w, "usage export canceled by client", err)
			} else {
				logUsageReadError(w, "could not write usage export", err)
			}
			panic(http.ErrAbortHandler)
		}
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		if isUsageClientDisconnect(r.Context(), err, true) {
			logUsageClientDisconnect(w, "usage export canceled by client", err)
		} else {
			logUsageReadError(w, "could not write usage export", err)
		}
		panic(http.ErrAbortHandler)
	}
}

type billingTotals struct {
	SubscriptionEstimate     meter.Amounts `json:"subscription_estimate_micros,omitempty"`
	SubscriptionZeroRequests int64         `json:"subscription_zero_requests,omitempty"`
	incomplete               bool
	SettledMicros            map[string]int64 `json:"settled_micros"`
	Requests                 map[string]int64 `json:"requests"`
}

// The billing report reconciles actual micros. A separate estimate covers
// the complete selection or group, regardless of the current page.
func (t *billingTotals) addPlan(value meter.Amounts, zero bool) {
	if zero {
		t.SubscriptionZeroRequests++
	}
	if len(value) == 0 {
		t.SubscriptionEstimate, t.incomplete = nil, true
		return
	}
	if t.incomplete {
		return
	}
	if t.SubscriptionEstimate == nil {
		t.SubscriptionEstimate = meter.Amounts{}
	}
	for code, n := range value {
		if n <= 0 || n > math.MaxInt64-t.SubscriptionEstimate[code] {
			t.SubscriptionEstimate, t.incomplete = nil, true
			return
		}
		t.SubscriptionEstimate[code] += n
	}
}

func (g *Gateway) handleBillingReconciliation(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	if g.Ledger == nil || (g.Cfg != nil && g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil) {
		writeErr(w, errLedgerUnavailable)
		return
	}
	filter, err := parseBillingQuery(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	period := r.URL.Query().Get("range")
	hasStart, hasEnd := !filter.from.IsZero(), !filter.to.IsZero()
	valid := (period == "" && hasStart && hasEnd) ||
		(period == "all" && !hasStart && !hasEnd) ||
		(period == "open" && hasStart != hasEnd)
	if !valid {
		writeErr(w, badRequestHint("Choose a billing period."))
		return
	}
	var offset int
	if value := r.URL.Query().Get("offset"); value != "" {
		offset, err = strconv.Atoi(value)
		if err != nil || offset < 0 {
			writeErr(w, badRequestHint("Enter a non-negative offset."))
			return
		}
	}
	type entry struct {
		Funding              *meter.FundingSource `json:"funding,omitempty"`
		SubscriptionEstimate meter.Amounts        `json:"subscription_estimate_micros,omitempty"`
		RequestID            string               `json:"request_id"`
		BillingGroupID       string               `json:"billing_group_id"`
		RunID                string               `json:"run_id,omitempty"`
		UserID               string               `json:"user_id"`
		Kind                 string               `json:"principal_kind"`
		State                string               `json:"state"`
		Started              time.Time            `json:"started_at"`
		Cost                 *int64               `json:"cost_micros,omitempty"`
		Currency             string               `json:"currency,omitempty"`
		NativeCost           *int64               `json:"native_cost_micros,omitempty"`
		NativeCurrency       string               `json:"native_currency,omitempty"`
		Rate                 int64                `json:"fx_rate_bps,omitempty"`
		AdminTest            bool                 `json:"admin_test"`
		QuotaExempt          bool                 `json:"quota_exempt"`
	}
	newTotals := func() *billingTotals {
		return &billingTotals{SettledMicros: map[string]int64{}, Requests: map[string]int64{}}
	}
	totals, byGroup := newTotals(), map[string]*billingTotals{}
	entries, count := []entry{}, 0
	err = g.visitUsageEventsForExport(r, filter, func(ev meter.LedgerEvent, bill billingResult) error {
		group, run := derefString(ev.BillingGroupID), derefString(ev.RunID)
		amount, currency, state := bill.amount, bill.currency, bill.state
		groupTotals := byGroup[group]
		if groupTotals == nil {
			groupTotals = newTotals()
			byGroup[group] = groupTotals
		}
		var source *meter.FundingSource
		var estimate meter.Amounts
		if strings.HasPrefix(ev.Capability, "model:") {
			row := meter.EventRow(ev)
			if fundingModel(row) {
				src := requestFunding(row)
				if src.Mode != "unsent" {
					source = &src
				}
				if src.Mode == "subscription_quota" || uncertainPlan(src, row) {
					if value := subscriptionEstimate(row, src); value != nil && state == "zero" {
						estimate = meter.Amounts{}
						estimate.AddCost(value)
					}
					zero := state == "zero" && src.Mode == "subscription_quota"
					totals.addPlan(estimate, zero)
					groupTotals.addPlan(estimate, zero)
					src.MeteredEquivalent = nil
				}
			}
		}
		for _, total := range []*billingTotals{totals, groupTotals} {
			total.Requests[state]++
			// A refusal is a known zero of its request, not a settled charge. The
			// token amount beside a missing search fee is one.
			if bill.known && bill.charge != chargeNotBilled {
				if amount > math.MaxInt64-total.SettledMicros[currency] {
					return fmt.Errorf("billing total overflow")
				}
				total.SettledMicros[currency] += amount
			}
		}
		if count >= offset && len(entries) < 100 {
			e := entry{Funding: source, SubscriptionEstimate: estimate, RequestID: ev.RequestID, BillingGroupID: group, RunID: run, UserID: ev.UserID, Kind: usagePrincipalKind(ev.PrincipalKind, ev.UserID),
				Started: ev.CreatedAt, State: state, AdminTest: meter.IsProbe(ev.Capability), QuotaExempt: ev.QuotaExempt}
			if bill.known {
				e.Cost, e.Currency = &amount, currency
				if filter.subscription == "" || source != nil && source.SubscriptionID == filter.subscription {
					native, code, bps := nativeBillingCost(ev, amount, currency)
					e.NativeCost, e.NativeCurrency, e.Rate = &native, code, bps
				}
			}
			entries = append(entries, e)
		}
		count++
		return nil
	})
	if err != nil {
		if isUsageClientDisconnect(r.Context(), err, false) {
			logUsageClientDisconnect(w, "billing reconciliation canceled by client", err)
			// A return without an answer would complete as an empty 200.
			panic(http.ErrAbortHandler)
		}
		logUsageReadError(w, "could not read billing reconciliation", err)
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read billing reconciliation.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"totals": totals, "by_group": byGroup, "requests": entries, "count": count})
}

// isUsageClientDisconnect reports a read or a write that ended because the client
// went away. A shutdown cancels the request too, but its client still waits for
// an answer (see clientLeft). A stored value that cannot be read is a fault of the
// ledger, also when the client leaves at that moment. Any other fault of the
// ledger at that moment cannot be told from the cancellation: it counts as a
// disconnect, and the log has its text at level Info.
func isUsageClientDisconnect(ctx context.Context, err error, responseWrite bool) bool {
	if _, scan := usageErrorReason(err); scan {
		return false
	}
	if !clientLeft(ctx) {
		return false
	}
	return responseWrite || errors.Is(ctx.Err(), context.Canceled)
}

func logUsageClientDisconnect(w http.ResponseWriter, message string, err error) {
	reason, _ := usageErrorReason(err)
	slog.Info(message, "request_id", w.Header().Get("X-Tollarch-Request-Id"), "error", reason)
}

func logUsageReadError(w http.ResponseWriter, message string, err error) {
	reason, _ := usageErrorReason(err)
	slog.Error(message, "request_id", w.Header().Get("X-Tollarch-Request-Id"), "error", reason)
}

// usageErrorReason is the text of err for the log. database/sql can include the
// stored value in a scan conversion error, so that part is cut off.
func usageErrorReason(err error) (reason string, scan bool) {
	reason = err.Error()
	if strings.HasPrefix(reason, "sql: Scan error on column index ") {
		reason, _, _ = strings.Cut(reason, ", name ")
		return reason, true
	}
	return reason, false
}

func (g *Gateway) visitUsageEventsForExport(r *http.Request, f focusQuery, visit func(meter.LedgerEvent, billingResult) error) error {
	selected := func(ev meter.LedgerEvent) error {
		if f.unallocated && derefString(ev.BillingGroupID) != "" || f.excludeTests && meter.IsProbe(ev.Capability) {
			return nil
		}
		projected, ok := f.selectedEvent(ev)
		if !ok {
			return nil
		}
		// A subscription selection can change the amount and its state.
		bill := billingRowState(projected)
		if f.billingState != "" && bill.state != f.billingState {
			return nil
		}
		// The Known zero count on the No charge line excludes subscription coverage.
		if f.excludeSubscriptionZeros {
			row := meter.EventRow(projected)
			if fundingModel(row) && requestFunding(row).Mode == "subscription_quota" {
				return nil
			}
		}
		return visit(projected, bill)
	}

	if g.Access != nil {
		if store := g.Access.TelemetryRepo(); store != nil {
			return store.VisitExportRows(r.Context(), access.UsageFilter{
				FundingEvidence: true,
				UserID:          f.user, RequestID: f.requestID, Capability: f.capability, Status: f.status,
				BillingGroupID: f.billingGroupID, RunID: f.runID, From: f.from, To: f.to,
			}, func(ev access.LedgerEvent) error { return selected(meter.LedgerEvent(ev)) })
		}
	}
	rows, err := g.Ledger.QueryHistory(r.Context(), meter.UsageFilter{
		UserID:         f.user,
		RequestID:      f.requestID,
		Capability:     f.capability,
		Status:         f.status,
		BillingGroupID: f.billingGroupID,
		RunID:          f.runID,
		From:           f.from,
		To:             f.to,
	})
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err := selected(row); err != nil {
			return err
		}
	}
	return nil
}

func formatFOCUSRow(ev meter.LedgerEvent) []string {
	return formatFOCUSSelection(ev, billingRowState(ev), "", time.Time{})
}

func formatFOCUSSelection(ev meter.LedgerEvent, bill billingResult, subscription string, now time.Time) []string {
	created := ev.CreatedAt.UTC()
	if created.IsZero() {
		if !now.IsZero() {
			created = now.UTC()
		} else {
			created = time.Now().UTC()
		}
	}
	billStart := time.Date(created.Year(), created.Month(), 1, 0, 0, 0, 0, time.UTC)
	billEnd := billStart.AddDate(0, 1, 0)
	chargeStart := created.Format(time.RFC3339Nano)
	chargeEnd := chargeStart
	if ev.SettledAt != nil && !ev.SettledAt.IsZero() {
		chargeEnd = ev.SettledAt.UTC().Format(time.RFC3339Nano)
	} else if ev.LatencyMS > 0 {
		chargeEnd = created.Add(time.Duration(ev.LatencyMS) * time.Millisecond).UTC().Format(time.RFC3339Nano)
	}

	serviceName := "Tollarch AI Gateway"
	if strings.HasPrefix(ev.Capability, "model:") {
		serviceName = "AI Model Inference"
	} else if strings.HasPrefix(ev.Capability, "tool:") {
		serviceName = "AI Tool Invocation"
	} else if strings.HasPrefix(ev.Capability, "mcp:") {
		serviceName = "MCP Tool Call"
	}

	providerName := deriveFOCUSProviderName(ev)
	resourceID := ev.DeploymentID
	if resourceID == "" {
		resourceID = ev.Capability
	}
	resourceName := ev.RequestedModel
	if resourceName == "" {
		resourceName = ev.UpstreamModel
	}
	if resourceName == "" {
		resourceName = ev.Capability
	}

	qtyStr, unitStr := deriveFOCUSQuantity(ev)

	priceSource := strings.TrimSpace(ev.PriceSource)
	amount, currency, settled := bill.amount, bill.currency, bill.known
	record := meter.EventRow(ev)
	source := requestFunding(record)
	estimate, estimateCurrency := subscriptionEstimateCSV(record, source)
	if priceSource == "" && !settled {
		priceSource = "unknown"
	}

	var listCost, billedCost, effectiveCost, nativeCost, nativeCurrency, fxRate string
	if settled {
		costStr := formatMicrodollarsUSD(amount)
		listCost = costStr
		billedCost = costStr
		effectiveCost = costStr
		if subscription == "" || source.SubscriptionID == subscription {
			native, code, bps := nativeBillingCost(ev, amount, currency)
			nativeCost, nativeCurrency = formatMicrodollarsUSD(native), code
			fxRate = fmt.Sprintf("%d.%04d", bps/10000, bps%10000)
		}
	}

	return []string{
		billStart.Format(time.RFC3339),
		billEnd.Format(time.RFC3339),
		chargeStart,
		chargeEnd,
		"Usage",
		"AI and Machine Learning",
		sanitizeCSVCell(serviceName),
		sanitizeCSVCell(providerName),
		"Tollarch",
		sanitizeCSVCell(resourceID),
		sanitizeCSVCell(resourceName),
		qtyStr,
		sanitizeCSVCell(unitStr),
		qtyStr,
		sanitizeCSVCell(unitStr),
		listCost,
		billedCost,
		effectiveCost,
		sanitizeCSVCell(currency),
		sanitizeCSVCell(ev.RequestID),
		sanitizeCSVCell(ev.UserID),
		sanitizeCSVCell(sanitizeExportKeyID(ev.KeyID)),
		sanitizeCSVCell(ev.DeploymentID),
		sanitizeCSVCell(ev.Status),
		sanitizeCSVCell(priceSource),
		strconv.FormatBool(!settled),
		sanitizeCSVCell(usagePrincipalKind(ev.PrincipalKind, ev.UserID)),
		sanitizeCSVCell(derefString(ev.BillingGroupID)),
		sanitizeCSVCell(derefString(ev.RunID)),
		nativeCost,
		sanitizeCSVCell(nativeCurrency),
		fxRate,
		sanitizeCSVCell(source.Mode), sanitizeCSVCell(source.SubscriptionID), sanitizeCSVCell(source.Label),
		estimate, estimateCurrency, subscriptionIDs(record), sanitizeCSVCell(subscription), selectedDeployments(record, subscription),
		bill.charge,
		strconv.FormatBool(meter.IsProbe(ev.Capability)),
		strconv.FormatBool(ev.QuotaExempt),
		strconv.FormatBool(bill.state == costEstimated),
	}
}

// The CSV charge reason and the billing state are different for in-flight
// requests and for settled amounts. Resolve both once, before pagination.
type billingResult struct {
	amount        int64
	currency      string
	known         bool
	charge, state string
}

func billingRowState(ev meter.LedgerEvent) billingResult {
	var b billingResult
	b.amount, b.currency, b.known, b.charge = billingExportAmount(ev)
	switch {
	case ev.Status == "pending":
		b.state = "running"
	case b.charge != "":
		b.state = b.charge
	case ev.CostEstimated:
		b.state = costEstimated
	case b.amount == 0:
		b.state = "zero"
	default:
		b.state = "settled"
	}
	return b
}

// billingExportAmount is the known cost of a request, or the reason why it has
// none. Every not_billed request whose record proves that nothing can have been
// charged is a known zero and keeps its reason; a failed MCP tool call that
// reached its server stays unknown.
func billingExportAmount(ev meter.LedgerEvent) (int64, string, bool, string) {
	row, charge := eventCharge(ev)
	if charge == chargeNotBilled && !toolFailed(row) {
		if currency, ok := recordedNothing(ev, row); ok {
			return 0, currency, true, charge
		}
	}
	if charge != "" && charge != chargeSearchFee { // the token amount beside a missing search fee is settled
		return 0, "", false, charge
	}
	amount, currency, known := row.SettledAmount()
	if !known {
		return 0, "", false, chargePending
	}
	return amount, currency, true, charge
}

// recordedNothing reports that a not_billed record holds no amount and no
// billable usage, and gives the currency of its zero. A record with an
// unreadable list, a token count, a non-zero amount, or contradictory evidence
// is damaged and proves nothing (INV-03).
func recordedNothing(ev meter.LedgerEvent, row meter.Row) (currency string, ok bool) {
	attempts, ok := readList[meter.Attempt](ev.AttemptsJSON)
	if !ok {
		return "", false
	}
	dims, ok := readList[meter.Dim](ev.DimsJSON)
	if !ok {
		return "", false
	}
	if _, ok := readList[meter.SkippedChannel](ev.SkippedJSON); !ok {
		return "", false
	}
	if ev.NativeCostMicros != 0 || ev.SettledCostMicros != 0 {
		return "", false
	}
	for _, tokens := range []*int64{ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.CacheWriteTokens} {
		if tokens != nil && *tokens != 0 {
			return "", false
		}
	}
	if strings.HasPrefix(row.Capability, "skill:") {
		if len(attempts) != 0 {
			return "", false
		}
		for _, d := range dims {
			if (d.Dim != "read" && d.Dim != "pull") || d.Cost != 0 || d.UnitPrice != 0 {
				return "", false
			}
		}
	} else {
		if len(dims) != 0 {
			return "", false
		}
		for _, a := range attempts {
			if len(a.Dims) != 0 {
				return "", false
			}
		}
	}
	// Most refusals and unpriced skill reads are stored without an amount, and
	// so as pending. A stored amount has to be a settled zero.
	if row.Microdollars == nil {
		row.Microdollars, row.CostPending, row.PriceSource = new(int64), false, ""
	}
	amount, currency, known := row.SettledAmount()
	return currency, known && amount == 0
}

func readList[T any](raw string) ([]T, bool) {
	if raw == "" {
		return nil, true
	}
	var list []T
	if err := json.Unmarshal([]byte(raw), &list); err != nil || list == nil {
		return nil, false
	}
	return list, true
}

func nativeBillingCost(ev meter.LedgerEvent, amount int64, currency string) (int64, string, int64) {
	if ev.NativeCurrency == "" || (ev.NativeCostMicros <= 0 && (amount > 0 || (ev.NativeCurrency == "USD" && currency != "USD"))) {
		return amount, currency, 10000 // pre-snapshot amounts were billed in their own currency
	}
	bps := ev.FXRateBps
	if bps <= 0 {
		bps = 10000
	}
	return ev.NativeCostMicros, strings.ToUpper(ev.NativeCurrency), bps
}

func deriveFOCUSProviderName(ev meter.LedgerEvent) string {
	if strings.HasPrefix(ev.Capability, "model:managed/") {
		if ev.Plugin != "" {
			return ev.Plugin
		}
		if ev.ChannelID != "" {
			return ev.ChannelID
		}
		return "managed"
	}
	if strings.HasPrefix(ev.Capability, "model:") {
		rest := strings.TrimPrefix(ev.Capability, "model:")
		if prov, _, ok := strings.Cut(rest, "/"); ok && prov != "" {
			return prov
		}
	}
	if ev.Plugin != "" {
		return ev.Plugin
	}
	if ev.ChannelID != "" {
		return ev.ChannelID
	}
	return "tollarch"
}

func deriveFOCUSQuantity(ev meter.LedgerEvent) (string, string) {
	hasTokens := ev.InputTokens != nil || ev.OutputTokens != nil || ev.CacheReadTokens != nil || ev.CacheWriteTokens != nil
	if hasTokens {
		var total int64
		for _, ptr := range []*int64{ev.InputTokens, ev.OutputTokens, ev.CacheReadTokens, ev.CacheWriteTokens} {
			if ptr != nil && *ptr > 0 {
				total += *ptr
			}
		}
		return strconv.FormatInt(total, 10), "Tokens"
	}
	if ev.DimsJSON != "" && ev.DimsJSON != "[]" {
		var dims []meter.Dim
		if json.Unmarshal([]byte(ev.DimsJSON), &dims) == nil && len(dims) > 0 {
			var tokenSum float64
			var hasTokenDim bool
			var otherSum float64
			var otherUnit string
			for _, d := range dims {
				if strings.HasSuffix(d.Dim, "_tokens") {
					hasTokenDim = true
					if d.Quantity > 0 {
						tokenSum += d.Quantity
					}
				} else if d.Counted() {
					if otherUnit == "" {
						otherUnit = d.Dim
					}
					if d.Quantity > 0 {
						otherSum += d.Quantity
					}
				}
			}
			if hasTokenDim {
				return strconv.FormatFloat(tokenSum, 'f', -1, 64), "Tokens"
			}
			if otherUnit != "" {
				return strconv.FormatFloat(otherSum, 'f', -1, 64), otherUnit
			}
		}
	}
	return "", ""
}

func formatMicrodollarsUSD(v int64) string {
	return fmt.Sprintf("%d.%06d", v/1_000_000, v%1_000_000)
}

func sanitizeExportKeyID(keyID string) string {
	if access.HasPersonalKeyPrefix(keyID) || strings.HasPrefix(keyID, "pk-") {
		return maskKeyPrefix(keyID)
	}
	return keyID
}

func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// sanitizeCSVCell neutralizes spreadsheet formula injection (CWE-1236). A cell
// that starts with an apostrophe gets one too, so two stored values never export
// as the same cell and removing one leading apostrophe restores the value.
func sanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	switch s[0] {
	case '\'', '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + s
	}
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed != "" {
		switch trimmed[0] {
		case '=', '+', '-', '@':
			return "'" + s
		}
	}
	return s
}
