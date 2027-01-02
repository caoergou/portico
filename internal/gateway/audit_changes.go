package gateway

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func formatRatePair(currency string, first, second *int64) string {
	if first == nil && second == nil {
		return ""
	}
	part := func(v *int64) string {
		if v == nil {
			return "—"
		}
		return strconv.FormatFloat(float64(*v)/1e6, 'f', -1, 64)
	}
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur == "" {
		cur = "USD"
	}
	return cur + " " + part(first) + " / " + part(second)
}

// auditRate renders a stored input/output price for the audit log. Empty means no own price.
func auditRate(id *string) string {
	if rc := parseRateCard(id); rc != nil {
		return formatRatePair(rc.Currency, rc.InputMicrodollarsPer1M, rc.OutputMicrodollarsPer1M)
	}
	return ""
}

func auditCacheRate(id *string) string {
	if rc := parseRateCard(id); rc != nil {
		return formatRatePair(rc.Currency, rc.CacheReadMicrodollarsPer1M, rc.CacheWriteMicrodollarsPer1M)
	}
	return ""
}

func auditThreshold(id *string) string {
	if rc := parseRateCard(id); rc != nil && rc.ContextThresholdTokens != nil && *rc.ContextThresholdTokens > 0 {
		return strconv.FormatInt(*rc.ContextThresholdTokens, 10)
	}
	return ""
}

// auditTiers renders the prices above a context size, which the pair of auditRate leaves out.
func auditTiers(id *string) string {
	rc := parseRateCard(id)
	if rc == nil {
		return ""
	}
	out := make([]string, 0, len(rc.Tiers))
	for _, tier := range rc.Tiers {
		pair := func(first, second *int64) string {
			_, amounts, _ := strings.Cut(formatRatePair(rc.Currency, first, second), " ")
			return cmp.Or(amounts, "— / —")
		}
		out = append(out, "> "+strconv.FormatInt(tier.AboveTokens, 10)+": "+cmp.Or(strings.ToUpper(strings.TrimSpace(rc.Currency)), "USD")+" "+
			pair(tier.InputMicrodollarsPer1M, tier.OutputMicrodollarsPer1M)+" / "+pair(tier.CacheReadMicrodollarsPer1M, tier.CacheWriteMicrodollarsPer1M))
	}
	return strings.Join(out, "; ")
}

func auditSearchRate(id *string) string {
	rc := parseRateCard(id)
	if rc == nil || rc.SearchPerCallMicrodollars == nil {
		return ""
	}
	cur := cmp.Or(strings.ToUpper(strings.TrimSpace(rc.Currency)), "USD")
	return cur + " " + strconv.FormatFloat(float64(*rc.SearchPerCallMicrodollars)/1e6, 'f', -1, 64) + "/call"
}

// auditPrice lists what changed in the stored price of a route or an account.
func auditPrice(out *access.AuditChanges, subject string, before, after *string) {
	out.Add(subject, "rate_card", auditRate(before), auditRate(after))
	out.Add(subject, "cache_rate_card", auditCacheRate(before), auditCacheRate(after))
	out.Add(subject, "rate_card_tiers", auditTiers(before), auditTiers(after))
	out.Add(subject, "context_threshold_tokens", auditThreshold(before), auditThreshold(after))
	out.Add(subject, "search_per_call_microdollars", auditSearchRate(before), auditSearchRate(after))
}

// auditOfficialPrice names the price list that an administrator chose or left. The
// list of another provider can only come from an earlier version.
func auditOfficialPrice(out *access.AuditChanges, subject string, before, after *pricing.OfficialLink) {
	name := func(l *pricing.OfficialLink, official bool) string {
		if l == nil {
			return ""
		}
		list := (*catalog.Catalog)(nil).PriceListFor(l.List, l.Model)
		if list.Official != official {
			return ""
		}
		if site := map[string]string{catalog.SiteChina: " (China)", catalog.SiteGlobal: " (Global)"}[list.Site]; site != "" {
			list.Name += site
		}
		return list.Name + " · " + l.Model
	}
	out.Add(subject, "official_price", name(before, true), name(after, true))
	out.Add(subject, "catalog_price", name(before, false), name(after, false))
}

// auditBilling lists the terms of an account that change every cost. An unset
// mode or factor is recorded as the default that it stands for.
func auditBilling(out *access.AuditChanges, before, after Connection) {
	mode := func(c Connection) string { return cmp.Or(c.BillingMode, string(pricing.BillingPayGo)) }
	factor := func(c Connection) string {
		if c.CostFactorBPS == nil {
			return strconv.FormatInt(pricing.DefaultCostFactorBPS, 10)
		}
		return strconv.FormatInt(*c.CostFactorBPS, 10)
	}
	out.Add("", "billing_mode", mode(before), mode(after))
	out.Add("", "cost_factor_bps", factor(before), factor(after))
	out.Add("", "preferred_currency", before.PreferredCurrency, after.PreferredCurrency)
	terms := func(c Connection) string {
		if c.OfficialPricing == nil {
			return ""
		}
		return auditAmount(c.OfficialPricing.Currency, c.OfficialPricing.RateMicros)
	}
	out.Add("", "official_pricing", terms(before), terms(after))
}

func auditDirectory(out *access.AuditChanges, before, after Connection) {
	out.Add("", "auto_sync", strconv.FormatBool(before.AutoSync), strconv.FormatBool(after.AutoSync))
	out.Add("", "default_groups", strings.Join(before.DefaultGroups, ", "), strings.Join(after.DefaultGroups, ", "))
}

func auditDeployment(out *access.AuditChanges, subject string, before, after Deployment) {
	out.Add(subject, "enabled", strconv.FormatBool(before.Enabled), strconv.FormatBool(after.Enabled))
	out.Add(subject, "name", before.Name, after.Name)
	out.Add(subject, "public_model", before.PublicModel, after.PublicModel)
	out.Add(subject, "upstream_model", before.UpstreamModel, after.UpstreamModel)
	out.Add(subject, "base_model", before.BaseModel, after.BaseModel)
	out.Add(subject, "protocol", before.Protocol, after.Protocol)
	out.Add(subject, "base_path", before.BasePath, after.BasePath)
	out.Add(subject, "priority", strconv.Itoa(int(before.Priority)), strconv.Itoa(int(after.Priority)))
	out.Add(subject, "weight", strconv.Itoa(effectiveWeight(before.weight)), strconv.Itoa(effectiveWeight(after.weight)))
	auditPrice(out, subject, before.rateCardID, after.rateCardID)
	auditOfficialPrice(out, subject, before.OfficialPrice, after.OfficialPrice)
	out.Add(subject, "input_modalities", strings.Join(before.InputModalities, ", "), strings.Join(after.InputModalities, ", "))
}

// auditModelOrder computes 1-based provider-row ranks before and after a model reorder.
func auditModelOrder(model string, before, after []Connection) access.AuditChanges {
	type rowOrder struct {
		connID, connName, routeName string
		beforePri, afterPri         int32
		hasBefore, hasAfter         bool
	}
	index, connUpstreams := map[string]int{}, map[string]int{}
	var rows []rowOrder
	collect := func(conns []Connection, isAfter bool) {
		for _, c := range conns {
			seen := map[string]bool{}
			for _, d := range c.Deployments {
				if d.archivedAt != nil || d.PublicModel != model {
					continue
				}
				if !isAfter && !seen[d.UpstreamModel] {
					seen[d.UpstreamModel] = true
					connUpstreams[c.ID]++
				}
				key := c.ID + "\x00" + d.UpstreamModel
				i, ok := index[key]
				if !ok {
					i = len(rows)
					index[key] = i
					rows = append(rows, rowOrder{connID: c.ID, connName: c.Name, routeName: d.Name})
				}
				if isAfter && (!rows[i].hasAfter || d.Priority > rows[i].afterPri) {
					rows[i].afterPri, rows[i].hasAfter = d.Priority, true
				} else if !isAfter && (!rows[i].hasBefore || d.Priority > rows[i].beforePri) {
					rows[i].beforePri, rows[i].hasBefore = d.Priority, true
				}
			}
		}
	}
	collect(before, false)
	collect(after, true)
	levels := func(pick func(rowOrder) int32) []int32 {
		var set []int32
		for _, r := range rows {
			if p := pick(r); !slices.Contains(set, p) {
				set = append(set, p)
			}
		}
		slices.SortFunc(set, func(a, b int32) int { return cmp.Compare(b, a) })
		return set
	}
	beforeLevels := levels(func(r rowOrder) int32 { return r.beforePri })
	afterLevels := levels(func(r rowOrder) int32 { return r.afterPri })
	subject := func(r rowOrder) string {
		if r.routeName != "" && r.routeName != model && (connUpstreams[r.connID] > 1 || r.connName == "") {
			if r.connName == "" {
				return r.routeName
			}
			return r.connName + " · " + r.routeName
		}
		if r.connName != "" {
			return r.connName
		}
		return r.routeName
	}
	var out access.AuditChanges
	for _, r := range rows {
		if r.hasBefore && r.hasAfter {
			out.Add(subject(r), "route_rank", strconv.Itoa(1+slices.Index(beforeLevels, r.beforePri)), strconv.Itoa(1+slices.Index(afterLevels, r.afterPri)))
		}
	}
	if len(out.List) == 0 {
		for _, r := range rows {
			if r.hasBefore && r.hasAfter && r.beforePri != r.afterPri {
				out.Add(subject(r), "route_rank", "", strconv.Itoa(1+slices.Index(afterLevels, r.afterPri)))
			}
		}
	}
	return out
}

func auditTransport(out *access.AuditChanges, before, after Connection) {
	out.Add("", "base_url", before.BaseURL, after.BaseURL)
	out.Add("", "credential_env", before.CredentialEnv, after.CredentialEnv)
	out.Add("", "proxy", before.Proxy, after.Proxy)
	out.Add("", "provider", derefStr(before.ProviderID), derefStr(after.ProviderID))
	if before.sealedSecret != after.sealedSecret {
		out.Replace("api_key")
	}
}

// auditConnection lists what one account write changed, including its routes.
func auditConnection(before, after Connection) access.AuditChanges {
	var out access.AuditChanges
	out.Add("", "name", before.Name, after.Name)
	auditTransport(&out, before, after)
	auditDirectory(&out, before, after)
	out.Add("", "weight", strconv.Itoa(effectiveWeight(before.weight)), strconv.Itoa(effectiveWeight(after.weight)))
	auditPrice(&out, "", before.rateCardID, after.rateCardID)
	auditBilling(&out, before, after)
	if derefStr(before.Icon) != derefStr(after.Icon) {
		out.Replace("icon")
	}
	old := make(map[string]Deployment, len(before.Deployments))
	for _, d := range before.Deployments {
		old[d.ID] = d
	}
	for _, d := range after.Deployments {
		if prior, ok := old[d.ID]; ok {
			auditDeployment(&out, d.Name, prior, d)
		} else {
			out.Add("", "route_added", "", d.Name)
		}
	}
	return out
}

// auditChannel lists what one route write changed. The route may have moved to
// another account, with other settings, when its address or credential changed.
func auditChannel(id string, before, after Connection) (access.AuditChanges, string) {
	find := func(c Connection) Deployment {
		for _, d := range c.Deployments {
			if d.ID == id {
				return d
			}
		}
		return Deployment{}
	}
	var out access.AuditChanges
	prior, next := find(before), find(after)
	auditDeployment(&out, "", prior, next)
	auditTransport(&out, before, after)
	auditDirectory(&out, before, after)
	auditBilling(&out, before, after)
	return out, next.Name
}

func auditAmount(currency string, micros int64) string {
	return currency + " " + strconv.FormatFloat(float64(micros)/1e6, 'f', -1, 64)
}

// auditLimits compares spend limits period by period.
// auditUnlimited is a personal choice of no limit. An empty value means not set.
const auditUnlimited = "unlimited"

func auditLimits(before, after []quota.Limit) []access.AuditChange {
	text := func(limits []quota.Limit, period quota.Period) string {
		var out []string
		for _, l := range limits {
			if l.Period == period && l.Unlimited {
				out = append(out, auditUnlimited)
			} else if l.Period == period {
				out = append(out, auditAmount(l.Currency, l.Amount))
			}
		}
		slices.Sort(out)
		return strings.Join(out, ", ")
	}
	var changes access.AuditChanges
	for _, period := range []quota.Period{quota.Daily, quota.Weekly, quota.Monthly} {
		changes.Add("", "limit_"+string(period), text(before, period), text(after, period))
	}
	return changes.List
}

func auditSharedPool(before, after access.GroupSharedPool) access.AuditChanges {
	beforeCur := before.Currency()
	afterCur := after.Currency()
	limit := func(cur string, micros int64) string {
		if micros == 0 {
			return ""
		}
		return auditAmount(cur, micros)
	}
	var out access.AuditChanges
	out.Add("", "shared_pool_enabled", strconv.FormatBool(before.SharedPoolEnabled), strconv.FormatBool(after.SharedPoolEnabled))
	out.Add("", "shared_pool_currency", beforeCur, afterCur)
	out.Add("", "shared_pool_daily_micros", limit(beforeCur, before.SharedPoolDailyMicros), limit(afterCur, after.SharedPoolDailyMicros))
	out.Add("", "shared_pool_weekly_micros", limit(beforeCur, before.SharedPoolWeeklyMicros), limit(afterCur, after.SharedPoolWeeklyMicros))
	out.Add("", "shared_pool_monthly_micros", limit(beforeCur, before.SharedPoolMonthlyMicros), limit(afterCur, after.SharedPoolMonthlyMicros))
	return out
}

// auditMissing names the users in want that are not in have. One without a name
// is listed by ID.
func auditMissing(want, have []string, names map[string]string) string {
	var out []string
	for _, user := range want {
		if !slices.Contains(have, user) {
			out = append(out, firstNonEmptyStr(names[user], user))
		}
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

func auditRates(rates map[string]float64) string {
	out := make([]string, 0, len(rates))
	for _, currency := range slices.Sorted(maps.Keys(rates)) {
		out = append(out, currency+" "+strconv.FormatFloat(rates[currency], 'f', -1, 64))
	}
	return strings.Join(out, ", ")
}

func withAuditChanges(ev access.AuditEvent, name string, changes access.AuditChanges) access.AuditEvent {
	ev.TargetName, ev.Changes, ev.MoreChanges, ev.ChangedFields = name, changes.List, changes.More, changes.Fields()
	return ev
}
