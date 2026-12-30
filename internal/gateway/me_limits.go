package gateway

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

type meLimitKey struct {
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Prefix string `json:"prefix"`
}

type meSoftBudget struct {
	Status                string   `json:"status"` // unconfigured | ok | ok_pending | warning | exceeded
	Mode                  string   `json:"mode"`   // soft
	Currency              string   `json:"currency"`
	Limit                 *float64 `json:"limit,omitempty"`
	Spent                 *float64 `json:"spent,omitempty"`
	LimitMicrodollars     *int64   `json:"limit_microdollars,omitempty"`
	SpentMicrodollars     *int64   `json:"spent_microdollars,omitempty"`
	RemainingMicrodollars *int64   `json:"remaining_microdollars,omitempty"`
	PendingCostRows       int      `json:"pending_cost_rows"`
	SpentIsLowerBound     bool     `json:"spent_is_lower_bound,omitempty"`
}

type meLimitsResponse struct {
	User              string         `json:"user"`
	Key               meLimitKey     `json:"key"`
	AllowedModels     []string       `json:"allowed_models"`
	PeriodMonth       string         `json:"period_month"`
	SpentMicrodollars int64          `json:"spent_microdollars"`
	PendingCostRows   int            `json:"pending_cost_rows"`
	SoftBudget        meSoftBudget   `json:"soft_budget"`
	Budgets           []meSoftBudget `json:"budgets"`
	Limits            []meSpendLimit `json:"limits"`
}

type meSpendLimit struct {
	portalSpendLimit
	Source string `json:"source"`
}

// 门户展示当前生效的额度层级，含分组共享预算池展示名称。
type portalSpendLimit struct {
	Layer     string       `json:"layer"`
	Period    quota.Period `json:"period"`
	Currency  string       `json:"currency"`
	Limit     int64        `json:"limit"`
	Spent     *int64       `json:"spent"`
	Held      *int64       `json:"held"`
	Remaining *int64       `json:"remaining"`
	Unpriced  int          `json:"unpriced_requests"` // finished requests with unknown cost
	// StartsAt begins the period that ends at ResetsAt. The limit of a key has none.
	StartsAt   time.Time `json:"starts_at,omitzero"`
	ResetsAt   time.Time `json:"resets_at"`
	Label      string    `json:"label,omitempty"`
	group      string    // the ID behind Label, for the console
	members    []string  // whose requests count
	LowerBound bool      `json:"used_is_lower_bound"` // some unknown costs no longer hold money
	// NotCounted is what the person spent in the period beside Spent, by
	// currency: requests that count toward no limit.
	NotCounted map[string]float64 `json:"not_counted,omitempty"`

	defaultGroup bool // localize the fallback only in the portal
}

func (g *Gateway) handlePortalLimits(w http.ResponseWriter, r *http.Request) {
	now := g.router().nowTime()
	p := principalFrom(r.Context())
	limits, err := g.readSpendLimits(r.Context(), p, now)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows := make([]portalSpendLimit, len(limits))
	for i, limit := range limits {
		rows[i] = limit.portalSpendLimit
	}
	// 追加成员所属分组已启用的共享预算池余量，避免分组触发限额时门户误显「未设置限额」。
	poolRows, err := g.readPortalSharedPoolLimits(r.Context(), p, now)
	if err != nil {
		// A known pause refuses every call even without the shared total.
		// Show only that decision, never a partial balance as available.
		for _, row := range rows {
			if row.Limit == 0 {
				if err := g.countMissingCosts(r.Context(), &row); err != nil {
					writeErr(w, err)
					return
				}
				writePortalLimits(w, []portalSpendLimit{row}, true)
				return
			}
		}
		writeErr(w, err)
		return
	}
	rows = append(rows, poolRows...)
	counted := make([]*portalSpendLimit, len(rows))
	for i := range rows {
		counted[i] = &rows[i]
	}
	if err := g.countMissingCosts(r.Context(), counted...); err != nil {
		writeErr(w, err)
		return
	}
	if _, err := g.addNotCounted(r.Context(), p.User, g.spendMonthAt(r.Context(), now), counted...); err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	keyRow, err := g.readPortalKeySubBudgetLimit(r.Context(), p, now)
	if err != nil {
		writeErr(w, err)
		return
	}
	if keyRow != nil {
		rows = append(rows, *keyRow)
	}
	writePortalLimits(w, rows, false)
}

// Only the portal localizes an unnamed default group. The API and console
// share the underlying limit rows and keep their existing fields.
func writePortalLimits(w http.ResponseWriter, rows []portalSpendLimit, sharedUnknown bool) {
	type portalLimit struct {
		*portalSpendLimit
		DefaultGroup bool `json:"default_group,omitempty"`
	}
	limits := make([]portalLimit, len(rows))
	for i := range rows {
		limits[i] = portalLimit{&rows[i], rows[i].defaultGroup}
	}
	writeJSON(w, http.StatusOK, struct {
		Limits        []portalLimit `json:"limits"`
		SharedUnknown bool          `json:"shared_limits_unknown,omitempty"`
	}{limits, sharedUnknown})
}

func (g *Gateway) readSpendLimits(ctx context.Context, p *access.Principal, now time.Time) ([]meSpendLimit, error) {
	policy, err := g.effectiveQuota(ctx, p)
	if err != nil {
		return nil, errLedgerUnavailable
	}
	return g.readPolicySpend(ctx, p.User, policy, now)
}

// readPolicySpend adds what one person used to every limit of a policy. The
// caller adds the requests without a known cost, see countMissingCosts.
func (g *Gateway) readPolicySpend(ctx context.Context, user string, policy quotaPolicy, now time.Time) ([]meSpendLimit, error) {
	store, err := g.spendStore()
	if err != nil {
		return nil, err
	}
	spend, err := quota.ReadSpend(ctx, store, user, now, policy.calendar, policy.limits, policy.rates)
	if err != nil {
		return nil, errLedgerUnavailable
	}
	return limitsWithSpend(user, policy, spend, now, func(group string) limitLabel { return g.groupLimitLabel(ctx, group) }), nil
}

// spendStore is where the use of limits is read. It is nil without a store: no limit has an amount then.
func (g *Gateway) spendStore() (quota.Store, error) {
	if g.Ledger == nil || (g.Cfg != nil && g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil) {
		return nil, errLedgerUnavailable
	}
	if qr := g.quotaRepo(); qr != nil && g.Ledger.HasStore() {
		return qr, nil
	}
	return nil, nil
}

// limitsWithSpend joins the limits of a policy with what one person used of each.
func limitsWithSpend(user string, policy quotaPolicy, spend []quota.Spend, now time.Time, groupName func(string) limitLabel) []meSpendLimit {
	limits := make([]meSpendLimit, len(policy.limits))
	for i, limit := range policy.limits {
		start, end := policy.calendar.Window(now, limit.Period)
		var label limitLabel
		var group string
		if limit.Layer == quota.LayerGroup {
			label, group = groupName(limit.Source), limit.Source
		}
		limits[i] = meSpendLimit{
			Source: limit.Source,
			portalSpendLimit: portalSpendLimit{
				Layer: limit.Layer, Period: limit.Period, Currency: limit.Currency,
				Limit: limit.Amount, Spent: spend[i].Spent, Held: spend[i].Held,
				Remaining: spend[i].Remaining, ResetsAt: end, Label: label.text, group: group, defaultGroup: label.defaultGroup,
				StartsAt: start, members: []string{user},
			},
		}
	}
	return limits
}

func limitRows(limits []meSpendLimit) []*portalSpendLimit {
	rows := make([]*portalSpendLimit, len(limits))
	for i := range limits {
		rows[i] = &limits[i].portalSpendLimit
	}
	return rows
}

// groupDisplayName is the name an administrator gave the group, or its ID.
func (g *Gateway) groupDisplayName(ctx context.Context, id string) string {
	return g.groupLimitLabel(ctx, id).text
}

type limitLabel struct {
	text         string
	defaultGroup bool
}

func groupLabel(id, name string) limitLabel {
	return limitLabel{text: firstNonEmptyStr(name, id), defaultGroup: id == "selfhost" && strings.TrimSpace(name) == ""}
}

func (g *Gateway) groupLimitLabel(ctx context.Context, id string) limitLabel {
	group, err := g.Access.GetGroupSharedPool(ctx, id)
	if err == nil {
		return groupLabel(id, group.Name)
	}
	// A group can have limits without a saved pool. A failed read cannot
	// establish that the group has no name.
	unnamed := err == access.ErrNotFound
	if err == access.ErrNoStore && g.Cfg != nil && !g.Ledger.HasStore() {
		_, unnamed = g.Cfg.Groups[id]
	}
	return limitLabel{text: id, defaultGroup: id == "selfhost" && unnamed}
}

// handleMeLimits serves GET /v1/me/limits for Data-plane API key callers only.
// It returns allowlisted caller spend, key prefix, allowed models, and soft budget status (INV-03, INV-11).
func (g *Gateway) handleMeLimits(w http.ResponseWriter, r *http.Request) {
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

	// Prefer middleware-authenticated principal from g.dataPlaneAuth when wired in W3B;
	// self-authenticate Data-plane API keys only when called without wrapper (standalone tests).
	rawKey := access.BearerKey(r)
	p := principalFrom(r.Context())
	if p == nil {
		if rawKey == "" {
			writeErr(w, access.ErrUnauthenticated)
			return
		}
		var err error
		p, err = g.Access.Authenticate(rawKey)
		if err != nil {
			writeErr(w, err)
			return
		}
	}
	now := g.router().nowTime()
	limits, err := g.readSpendLimits(r.Context(), p, now)
	if err == nil {
		err = g.countMissingCosts(r.Context(), limitRows(limits)...)
	}
	if err != nil {
		writeErr(w, err)
		return
	}

	keyInfo := g.resolveCallerKeyMeta(p, rawKey)
	allowed := g.allowedModelsForPrincipal(r.Context(), p)
	month := g.spendMonthAt(r.Context(), now)
	spend, err := g.addNotCounted(r.Context(), p.User, month, limitRows(limits)...)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	summary := spend[p.User].Summary()
	budgetsMap := g.Access.Budgets(p)

	usdLimit, hasUSDBudget := budgetsMap["USD"]
	usdSpent := summary.Cost["USD"]
	usdSpentMicro := usdToMicrodollarsInt(usdSpent)
	softUSD := buildSoftBudget("USD", usdLimit, hasUSDBudget, usdSpent, summary.PendingCostRows)

	currencies := make(map[string]struct{}, len(budgetsMap)+len(summary.Cost))
	for cur := range budgetsMap {
		currencies[cur] = struct{}{}
	}
	for cur := range summary.Cost {
		currencies[cur] = struct{}{}
	}
	sortedCurrencies := make([]string, 0, len(currencies))
	for cur := range currencies {
		sortedCurrencies = append(sortedCurrencies, cur)
	}
	sort.Strings(sortedCurrencies)

	budgets := make([]meSoftBudget, 0, len(sortedCurrencies))
	for _, cur := range sortedCurrencies {
		lim, hasLim := budgetsMap[cur]
		budgets = append(budgets, buildSoftBudget(cur, lim, hasLim, summary.Cost[cur], summary.PendingCostRows))
	}

	writeJSON(w, http.StatusOK, meLimitsResponse{
		User:              p.User,
		Key:               keyInfo,
		AllowedModels:     allowed,
		PeriodMonth:       month.Name,
		SpentMicrodollars: usdSpentMicro,
		PendingCostRows:   summary.PendingCostRows,
		SoftBudget:        softUSD,
		Budgets:           budgets,
		Limits:            limits,
	})
}

// resolveCallerKeyMeta 直接基于已鉴权主体构建本人凭证元信息，不再按名称或前缀猜测匹配。
func (g *Gateway) resolveCallerKeyMeta(p *access.Principal, rawKey string) meLimitKey {
	if p == nil {
		return meLimitKey{}
	}
	out := meLimitKey{
		ID:     p.KeyID,
		Name:   p.KeyName,
		Prefix: p.KeyPrefix,
	}
	if out.Prefix == "" && rawKey != "" {
		out.Prefix = maskKeyPrefix(rawKey)
	}
	return out
}

func maskKeyPrefix(raw string) string {
	n := len(raw)
	switch {
	case n <= 4:
		return "…"
	case n <= 10:
		return raw[:2] + "…"
	case access.HasPersonalKeyPrefix(raw) && n > 12:
		return raw[:12] + "…"
	default:
		return raw[:min(8, n/2)] + "…"
	}
}

func (g *Gateway) allowedModelsForPrincipal(ctx context.Context, p *access.Principal) []string {
	seen := map[string]struct{}{}
	out := []string{}
	for _, c := range g.memberCapabilities(ctx, p) {
		if c.Kind == "model" && c.Entitled && c.Available {
			if _, ok := seen[c.Name]; !ok {
				seen[c.Name] = struct{}{}
				out = append(out, c.Name)
			}
		}
	}
	sort.Strings(out)
	return out
}

func usdToMicrodollarsInt(usd float64) int64 {
	if math.IsNaN(usd) || math.IsInf(usd, 0) || usd <= 0 {
		return 0
	}
	scaled := usd * 1_000_000
	if scaled >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(math.Round(scaled))
}

func buildSoftBudget(currency string, limit float64, hasLimit bool, spent float64, pendingRows int) meSoftBudget {
	b := meSoftBudget{
		Status:            "unconfigured",
		Mode:              "soft",
		Currency:          currency,
		PendingCostRows:   pendingRows,
		SpentIsLowerBound: pendingRows > 0,
	}
	if hasLimit {
		switch {
		case spent >= limit:
			b.Status = "exceeded"
		case limit > 0 && spent >= 0.8*limit:
			b.Status = "warning"
		case pendingRows > 0:
			b.Status = "ok_pending"
		default:
			b.Status = "ok"
		}
		if currency != "USD" {
			limVal, spentVal := limit, spent
			b.Limit = &limVal
			b.Spent = &spentVal
			return b
		}
		limMic := usdToMicrodollarsInt(limit)
		spentMic := usdToMicrodollarsInt(spent)
		remMic := limMic - spentMic
		if remMic < 0 {
			remMic = 0
		}
		b.LimitMicrodollars = &limMic
		b.SpentMicrodollars = &spentMic
		b.RemainingMicrodollars = &remMic
		return b
	}
	if currency == "USD" {
		spentMic := usdToMicrodollarsInt(spent)
		b.SpentMicrodollars = &spentMic
	} else {
		spentVal := spent
		b.Spent = &spentVal
	}
	return b
}
