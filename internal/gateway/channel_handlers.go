package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/pricing"
	"github.com/caoergou/portico/internal/provider"
	"github.com/caoergou/portico/internal/seal"
)

func credentialEncryptionReady() bool {
	_, err := seal.NewKeyringFromEnv()
	return err == nil
}

type channelView struct {
	Channel
	HasSecret       bool       `json:"has_secret"`
	MaskedHint      string     `json:"masked_hint,omitempty"`
	KeyVersion      string     `json:"key_version,omitempty"`
	SecretUpdatedAt *time.Time `json:"secret_updated_at,omitempty"`
}

type connectionView struct {
	Connection
	HasSecret       bool       `json:"has_secret"`
	MaskedHint      string     `json:"masked_hint,omitempty"`
	KeyVersion      string     `json:"key_version,omitempty"`
	SecretUpdatedAt *time.Time `json:"secret_updated_at,omitempty"`
	// Subscription is present for subscription accounts and restricted endpoints.
	Subscription *subscriptionView `json:"subscription,omitempty"`
}

// subscriptionView is the consent of an account and what an approver must read.
type subscriptionView struct {
	Attention  string `json:"attention,omitempty"`
	ID         string `json:"subscription_id"`
	Restricted string `json:"restricted,omitempty"`
	access.SubscriptionConsent
	Notice              string `json:"notice"`
	CurrentNoticeSHA256 string `json:"current_notice_sha256"`
	TermsHint           string `json:"terms_hint"`
}

func (g *Gateway) viewForSubscription(c Connection) *subscriptionView {
	plan := c.subscriptionPlan()
	mode := c.billingPolicy().Mode
	restricted, terms := endpointPolicy(plan.BaseURL, mode)
	for _, d := range c.Deployments {
		if !d.Enabled || d.archivedAt != nil || d.BasePath == "" {
			continue
		}
		if route, err := c.channel(d); err == nil {
			id, link := endpointPolicy(route.BaseURL, mode)
			if id != "" || terms == "" && restricted == "" {
				restricted, terms = id, link
			}
		}
	}
	if !c.onSubscription() && restricted == "" {
		return nil
	}
	consent, err := g.subscriptionConsent(c.ID, plan)
	if err != nil {
		slog.Warn("subscription consent cannot be read", "connection_id", c.ID, "err", err)
		consent = access.SubscriptionConsent{State: "unknown"}
	}
	// The revision and spending protections survive key replacement. The
	// contract, signer and scope belong only to the previously approved key.
	if err == nil && !consent.Plan.SameAs(plan) {
		consent = access.SubscriptionConsent{Revision: consent.Revision, State: access.SubscriptionNone, ProtectedNames: consent.ProtectedNames}
	}
	if !consent.Active() {
		consent.TermsURL = terms
	}
	consent.Plan = plan
	historyID := subscriptionID(c.ID, plan)
	if src := consent.Attribution; src != nil && src.Subscription != "" {
		historyID = src.Subscription
	}
	view := &subscriptionView{ID: historyID, SubscriptionConsent: consent, Notice: subscriptionNotice, CurrentNoticeSHA256: subscriptionNoticeSHA256(),
		TermsHint: "Check the subscription terms of your provider."}
	view.Restricted = restricted
	if consent.Active() {
		view.Attention = g.agreementProblem(c.ID, consent, "")
	}
	return view
}

func viewForChannel(c Channel) channelView {
	hasSecret := c.sealedSecret != ""
	c.Weight = effectiveWeight(c.weight)
	v := channelView{
		Channel:   c,
		HasSecret: hasSecret,
	}
	if hasSecret {
		v.MaskedHint = c.secretMaskedHint
		v.KeyVersion = c.secretKeyVersion
		v.SecretUpdatedAt = cloneTimePtr(c.secretUpdatedAt)
	}
	return v
}

func (g *Gateway) viewForConnection(c Connection) connectionView {
	hasSecret := c.sealedSecret != ""
	c.Weight = effectiveWeight(c.weight)
	if c.RateCard == nil {
		c.RateCard = parseRateCard(c.rateCardID)
	}
	if len(c.Deployments) > 0 {
		deps := make([]Deployment, 0, len(c.Deployments))
		for _, d := range c.Deployments {
			if d.archivedAt != nil {
				continue
			}
			d.Weight = effectiveWeight(d.weight)
			if d.RateCard == nil {
				d.RateCard = parseRateCard(d.rateCardID)
			}
			deps = append(deps, d)
		}
		c.Deployments = deps
	}
	// A stored directory can predate this gateway version, so decide again.
	if c.SyncState = c.SyncState.clone(); c.SyncState != nil {
		for i := range c.SyncState.Upstream {
			entry := &c.SyncState.Upstream[i]
			entry.GatewaySupported = g.supportsModel(entry.providerModelCard)
		}
	}
	v := connectionView{
		Connection:   c,
		HasSecret:    hasSecret,
		Subscription: g.viewForSubscription(c),
	}
	if hasSecret {
		v.MaskedHint = c.secretMaskedHint
		v.KeyVersion = c.secretKeyVersion
		v.SecretUpdatedAt = cloneTimePtr(c.secretUpdatedAt)
	}
	return v
}

func (g *Gateway) channelAdmin(next http.HandlerFunc) http.HandlerFunc {
	check := g.admin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if g.Cfg.Profile == "selfhost" && hasKeyHeader(r) {
			ensureRequestID(w)
			writeJSON(w, http.StatusForbidden, map[string]any{"error": map[string]string{"type": "permission_error", "message": "Sign in as an administrator to manage channels."}})
			return
		}
		check(w, r)
	}
}

// adminModelPrice 为管理侧展示的每百万 token 价格与来源。
type adminModelPrice struct {
	Currency   string   `json:"currency"`
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	// Source is rate_card, official, provider, catalog, base_model or plan. ReadAt
	// belongs to official, provider and catalog. A chosen entry of a price list
	// has List and BaseModel, the model on that list; base_model has the latter
	// only. CostFactorBPS is the account's factor that the amounts contain.
	Source        string             `json:"source"`
	List          *catalog.PriceList `json:"list,omitempty"`
	ReadAt        *time.Time         `json:"read_at,omitempty"`
	BaseModel     string             `json:"base_model,omitempty"`
	CostFactorBPS *int64             `json:"cost_factor_bps,omitempty"`
	// OfficialPricing holds the terms of an account that charges official prices:
	// the amounts are the maker's price in the currency from times the factor, at
	// this rate when from is another currency.
	OfficialPricing *officialCharge `json:"official_pricing,omitempty"`
	offPeak         *catalog.OffPeakSchedule
}

// officialCharge adds the maker's price itself, so that a person can check the amounts.
type officialCharge struct {
	pricing.OfficialCharge
	ListPrice listAmounts `json:"list_price"`
}

type listAmounts struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

// adminRouteStats 为单条路由近 30 日请求、速度与解析后价格摘要。
// Requests 为 nil 表示账本不可用（未知），非 nil 的 0 表示账本可用且无请求。
type adminRouteStats struct {
	Requests    *int     `json:"requests"`
	SuccessRate *float64 `json:"success_rate"`
	Succeeded   *int     `json:"succeeded,omitempty"` // the calls that the rate is about
	Failed      *int     `json:"failed,omitempty"`
	statsSpeed
	Price *adminModelPrice `json:"price"`
}

// adminModelSummary 为管理侧按对外模型名汇总的状态、能力、价格、可用组与 30 日速度摘要。
type adminModelSummary struct {
	SampleCount30d      *int                     `json:"sample_count_30d,omitempty"`
	MedianCost30d       *float64                 `json:"median_cost_microdollars_30d,omitempty"`
	AvailabilityCount7d *int                     `json:"availability_count_7d,omitempty"`
	Availability7d      *float64                 `json:"availability_7d,omitempty"`
	PublicModel         string                   `json:"public_model"`
	DisplayName         string                   `json:"display_name,omitempty"`
	CanonicalModelID    string                   `json:"canonical_model_id,omitempty"`
	Family              string                   `json:"family,omitempty"`
	CatalogStatus       string                   `json:"catalog_status,omitempty"`
	Retired             bool                     `json:"retired,omitempty"`
	Status              string                   `json:"status"`
	SupplierStatus      string                   `json:"supplier_status"`
	SupplierNote        string                   `json:"supplier_note,omitempty"`
	FirstSupplier       *supplierRef             `json:"first_supplier,omitempty"` // whom SupplierStatus, Price and OffPeak describe
	CooldownUntil       *time.Time               `json:"cooldown_until,omitempty"`
	Providers           []string                 `json:"providers"`
	UpstreamModels      []string                 `json:"upstream_models"`
	MixedUpstreams      bool                     `json:"mixed_upstreams"`
	DifferentModels     bool                     `json:"different_models"`
	RouteCount          int                      `json:"route_count"`
	EnabledRouteCount   int                      `json:"enabled_route_count"`
	ReadyRouteCount     int                      `json:"ready_route_count"`
	Context             int                      `json:"context,omitempty"`
	MaxOutput           int                      `json:"max_output,omitempty"`
	CapabilitiesKnown   bool                     `json:"capabilities_known"`
	ToolCall            *bool                    `json:"tool_call,omitempty"`
	Reasoning           *bool                    `json:"reasoning,omitempty"`
	StructuredOutput    *bool                    `json:"structured_output,omitempty"`
	Modalities          *catalog.Modalities      `json:"modalities,omitempty"`
	ModelType           string                   `json:"model_type,omitempty"`
	Description         string                   `json:"description,omitempty"`
	DescriptionZH       string                   `json:"description_zh,omitempty"`
	ReleaseDate         string                   `json:"release_date,omitempty"`
	DeprecationDate     string                   `json:"deprecation_date,omitempty"`
	SunsetDate          string                   `json:"sunset_date,omitempty"`
	SuccessorModel      string                   `json:"successor_model,omitempty"`
	ComparedTo          string                   `json:"compared_to,omitempty"`
	WhatsNew            []string                 `json:"whats_new,omitempty"`
	WhatsNewZH          []string                 `json:"whats_new_zh,omitempty"`
	IsLatestSnapshot    bool                     `json:"is_latest_snapshot,omitempty"`
	WireConstraints     *catalog.WireConstraints `json:"wire_constraints,omitempty"`
	OffPeak             *catalog.OffPeakSchedule `json:"off_peak,omitempty"`
	Price               *adminModelPrice         `json:"price"`
	Unpriced            bool                     `json:"unpriced"`
	// UnpricedEffect is set while the model is on and a provider that is on has
	// no price: refused, skipped or unknown_cost.
	UnpricedEffect     string             `json:"unpriced_effect,omitempty"`
	MissingRate        string             `json:"missing_rate,omitempty"`  // first in MissingRates, for older clients
	MissingRates       []string           `json:"missing_rates,omitempty"` // distinct currencies in routing order
	Groups             []string           `json:"groups"`
	MemberGroups       []string           `json:"member_groups"`
	InheritedGroups    []string           `json:"inherited_groups,omitempty"`
	RemovalGroups      []string           `json:"removal_groups"`
	AllMembers         bool               `json:"all_members"`
	Requests30d        *int               `json:"requests_30d"`
	SuccessRate30d     *float64           `json:"success_rate_30d"`
	Failovers30d       *int               `json:"failovers_30d"`
	Cost30d            map[string]float64 `json:"cost_30d"`
	PendingCostRows30d *int               `json:"pending_cost_rows_30d"`
	statsSpeed
	modelTiming
}

// adminModelsOverview30d 为模型页顶部 30 日统计摘要。
type adminModelsOverview30d struct {
	Available       bool               `json:"available"`
	Requests        *int               `json:"requests"`
	SuccessRate     *float64           `json:"success_rate"`
	Failovers       *int               `json:"failovers"`
	Cost            map[string]float64 `json:"cost"`
	PendingCostRows *int               `json:"pending_cost_rows"`
}

// adminGroupBrief 为模型视图组筛选器使用的轻量组信息。
type adminGroupBrief struct {
	Name        string `json:"name"`
	Admin       bool   `json:"admin"`
	MemberCount int    `json:"member_count"`
}

// channelStatusEntry 描述单条路由在管理侧的实时状态与目标元数据。
type channelStatusEntry struct {
	ConnectionID    string     `json:"connection_id"`
	ProviderID      string     `json:"provider_id,omitempty"`
	State           string     `json:"state"`
	Failing         bool       `json:"failing,omitempty"` // see failingRoutes
	Reason          string     `json:"reason,omitempty"`
	CooldownUntil   *time.Time `json:"cooldown_until,omitempty"`
	SupportsBalance bool       `json:"supports_balance"`
	HasSecret       bool       `json:"has_secret"`
	MaskedHint      string     `json:"masked_hint,omitempty"`
	KeyVersion      string     `json:"key_version,omitempty"`
	SecretUpdatedAt *time.Time `json:"secret_updated_at,omitempty"`
	channelDestination
}

type adminModelClient struct {
	modelClients
	NativeProtocols    []string `json:"native_protocols"`
	ConvertedProtocols []string `json:"converted_protocols"`
}

// A format is native when at least one usable provider accepts it directly.
// Classify the advertised formats only after collecting every provider.
func (g *Gateway) adminModelClients(rows []Channel) map[string]adminModelClient {
	out := make(map[string]adminModelClient)
	for name, client := range g.channelModelClients(rows) {
		view := adminModelClient{modelClients: client}
		for _, format := range client.Protocols {
			if slices.ContainsFunc(client.ready, func(c *Channel) bool { return c.Protocol == format }) {
				view.NativeProtocols = append(view.NativeProtocols, format)
			} else {
				view.ConvertedProtocols = append(view.ConvertedProtocols, format)
			}
		}
		out[name] = view
	}
	return out
}

func (g *Gateway) handleListChannels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// Read before the routes: a write between the two then makes the revision too old for
	// the prices, never the prices too old for the revision.
	conns := g.listConnections()
	rows := g.channels.snapshot()
	if rows == nil {
		rows = []Channel{}
	}
	// Only configured names from built-in providers are included. Secret values
	// and arbitrary environment names are never returned by the channel editor.
	credentials := make(map[string]bool, len(channelPresets))
	for _, preset := range channelPresets {
		credentials[preset.CredentialEnv] = os.Getenv(preset.CredentialEnv) != ""
	}
	health := g.RouterHealth()
	now := g.router().nowTime()
	routes := channelRoutes(rows)
	reach := newRouteReach(routes, health, g.slotList())
	statuses := make(map[string]channelStatusEntry, len(rows))
	views := make([]channelView, 0, len(rows))
	for i, c := range rows {
		entry := currentRouteStatus(reach, routes[i], now)
		if problem := c.configurationProblem(); !c.Enabled && problem != "" {
			entry.State = problem // a disabled route still names its configuration problem
		}
		dest := g.describeChannelDestination(c)
		if dest.CatalogModel == nil && dest.CatalogID == "" && c.providerID != "" && g.Catalog != nil {
			if _, reserved := provider.Lookup(c.providerID); !reserved {
				if model, ok := g.Catalog.Lookup(c.providerID, c.effectiveCatalogModel()); ok {
					model.Input, model.Output, model.Cache, model.CacheWrite = nil, nil, nil, nil
					dest.CatalogModel = &model
				}
			}
		}
		entry.channelDestination, entry.ConnectionID, entry.ProviderID = dest, c.ConnectionID, c.providerID
		entry.SupportsBalance = entry.State != "credential_origin_mismatch" && provider.SupportsBalance(c.BaseURL)
		entry.HasSecret = c.sealedSecret != ""
		if c.sealedSecret != "" {
			entry.MaskedHint, entry.KeyVersion, entry.SecretUpdatedAt = c.secretMaskedHint, c.secretKeyVersion, cloneTimePtr(c.secretUpdatedAt)
		}
		statuses[c.ID] = entry
		views = append(views, viewForChannel(c))
	}
	for _, id := range failingRoutes(rows, func(id string) string { return statuses[id].State }) {
		entry := statuses[id]
		entry.Failing = true
		statuses[id] = entry
	}
	includeModelMetrics := r.URL.Query().Get("model_metrics") == "1"
	modelSummaries, routeStats, overview30d, groupBriefs, log, calls := g.adminModelSummariesShared(
		r.Context(), rows, conns, statuses, now, includeModelMetrics,
	)
	if log != nil || r.Context().Err() == nil {
		g.supplierLogs.keep(log, now.UTC())
	}
	// 正常路径下 24h recentCalls 已在同一次 30 日扫描中产出；仅当 30 日扫描失败时（如 24h 之前存在损坏记录）
	// 退回近 24 小时扫描并复用有效期内缓存的 supplierLog，保持与其他接口一致的 health_verdict。
	if calls == nil && g.Ledger != nil {
		calls = g.recentCalls(r.Context(), rows, now.UTC())
	}
	suppliers := supplierViews(rows, statuses, health, calls)
	revisions := make(map[string]uint64, len(conns))
	for _, c := range conns {
		revisions[c.ID] = c.Revision
	}
	for i := range suppliers {
		suppliers[i].ConnectionRevision = revisions[suppliers[i].ConnectionID]
	}
	ratesErr := g.addPrices(r.Context(), suppliers, rows, routeStats, statuses, modelSummaries)
	byModel := map[string][]supplierView{}
	for _, v := range suppliers {
		byModel[v.Model] = append(byModel[v.Model], v)
	}
	for name, summary := range modelSummaries {
		first := firstSupplier(byModel[name])
		summary.FirstSupplier = &supplierRef{first.ConnectionID, first.UpstreamModel}
		summary.SupplierStatus, summary.SupplierNote = modelSupplierStatus(byModel[name])
		if summary.Price = first.price(statuses, routeStats); summary.Price != nil {
			summary.OffPeak = summary.Price.offPeak // the discount belongs to the price, not to the model
		}
		summary.Unpriced = summary.Price == nil
		// Null means the model keeps a provider. An empty list means that
		// removing the last provider affects no group grants.
		if len(byModel[name]) == 1 {
			summary.RemovalGroups = removalGroups(summary.MemberGroups, summary.InheritedGroups)
		}
		modelSummaries[name] = summary
	}
	resp := map[string]any{
		"presets": channelPresets, "preset_credentials": credentials, "credential_encryption": credentialEncryptionReady(), "model_clients": g.adminModelClients(rows), "channel_status": statuses,
		"channels": views, "suppliers": suppliers, "protocols": channelProtocols, "proxy_profiles": g.proxyProfiles(), "proxy_labels": g.proxyLabels(),
		"model_summaries": modelSummaries, "route_stats": routeStats, "stats_30d": overview30d, "groups": groupBriefs,
		"health_verdict": g.judgeProviders(conns, rows, statuses, suppliers, calls, now.UTC(), len(g.flowAlerts(conns, now, nil))),
	}
	if alert := g.GuardrailAlert(r.Context()); alert != nil {
		resp["guardrail_alert"] = alert // the inbox, the overview and the sidebar read it here
	}
	if ratesErr != nil {
		slog.Warn("could not check which prices need an exchange rate", "error", ratesErr)
		resp["missing_rate_unknown"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// currentRouteStatus is what routing does with a route now.
func currentRouteStatus(reach *routeReach, x reachRoute, now time.Time) channelStatusEntry {
	state, reason := reach.state(x)
	entry := channelStatusEntry{ConnectionID: x.Account, State: state, Reason: reason}
	if state == "cooldown" {
		entry.Reason = ""
		if h := reach.health[x.ID]; h.CooldownUntil.After(now) {
			until := h.CooldownUntil.UTC()
			entry.CooldownUntil = &until
		}
	}
	return entry
}

func rateRatio(ok, total int) *float64 {
	if total <= 0 {
		return nil
	}
	v := float64(ok) / float64(total)
	return &v
}

func intPtr(v int) *int { return &v }

// adminModelSummaries 复用 Access 与账本数据源，为管理侧生成模型级可用组、速度与 30 日摘要。
// 同一次账本扫描也收集供应商状态依据；账本不可读时返回 nil。
func (g *Gateway) adminModelSummaries(
	ctx context.Context, rows []Channel, statuses map[string]channelStatusEntry, now time.Time,
) (map[string]adminModelSummary, map[string]adminRouteStats, adminModelsOverview30d, []adminGroupBrief, *supplierLog) {
	summaries, routeStats, overview, briefs, log, _ := g.adminModelSummariesShared(ctx, rows, g.listConnections(), statuses, now, false)
	return summaries, routeStats, overview, briefs, log
}

// adminModelSummariesShared 通过单次 30 日倒序账本扫描同时产出 30 日路由/模型摘要、
// 近 24 小时 recentCalls 以及可选的 model_metrics=1 指标，避免重叠时间窗口重复扫描。
func (g *Gateway) adminModelSummariesShared(
	ctx context.Context, rows []Channel, conns []Connection, statuses map[string]channelStatusEntry, now time.Time, includeModelMetrics bool,
) (map[string]adminModelSummary, map[string]adminRouteStats, adminModelsOverview30d, []adminGroupBrief, *supplierLog, *recentCalls) {
	people := g.Access.People()
	allGroups := g.Access.GroupListOf(people)
	groupIsAdmin := make(map[string]bool, len(allGroups))
	exactCapToGroups := make(map[string][]string)
	briefs := make([]adminGroupBrief, 0, len(allGroups))
	for _, grp := range allGroups {
		groupIsAdmin[grp.Name] = grp.Admin
		// GroupList 已一次性读取所有门户授予记录，此处反查精确能力映射，避免按模型循环查询存储。
		for _, pat := range grp.Allow {
			if strings.HasPrefix(pat, "model:managed/") && !strings.ContainsAny(pat, "*?") {
				exactCapToGroups[pat] = append(exactCapToGroups[pat], grp.Name)
			}
		}
		briefs = append(briefs, adminGroupBrief{Name: grp.Name, Admin: grp.Admin, MemberCount: len(grp.Members)})
	}

	grouped, known := make(map[string][]Channel), make(map[string]bool, len(rows))
	for _, c := range conns {
		for _, d := range c.Deployments {
			if d.archivedAt != nil { // usage from before the removal still counts
				known[d.ID] = true
			}
		}
	}
	for _, c := range rows {
		known[c.ID] = true
		grouped[c.PublicModel] = append(grouped[c.PublicModel], c)
	}

	// 聚合近 30 日账本尝试数据；写入局部累加器，仅在流式读取完整无错后提交，避免中途出错泄漏部分脏值。
	type trafficAcc struct {
		requests, succeeded, failed, failovers int
		cost                                   meter.CostSummary
		speeds                                 modelSpeedSamples
	}
	type metricSample struct {
		costs     []int64
		total, ok int
	}
	var rAccs, mAccs map[string]*trafficAcc
	var modelMetrics map[string]*metricSample
	statsAvailable := false
	var log *supplierLog
	var calls *recentCalls
	overview := adminModelsOverview30d{Cost: map[string]float64{}}
	if g.Ledger != nil {
		to := now.UTC()
		statsFrom := statsStart(to)
		recentFrom := to.Add(-healthPeriod)
		metricsFrom := to.Add(-30 * 24 * time.Hour)
		metricsSince7d := to.Add(-7 * 24 * time.Hour)
		scanFrom := statsFrom
		if includeModelMetrics && metricsFrom.Before(scanFrom) {
			scanFrom = metricsFrom
		}

		tmpRAccs := make(map[string]*trafficAcc, len(rows))
		tmpMAccs := make(map[string]*trafficAcc, len(grouped))
		tmpOverall := trafficAcc{cost: meter.CostSummary{Cost: map[string]float64{}}}
		tmpLog := newSupplierLog(rows)
		tmpCalls := newRecentCalls(rows, to)
		var tmpMetrics map[string]*metricSample
		if includeModelMetrics && len(grouped) > 0 {
			tmpMetrics = make(map[string]*metricSample, len(grouped))
			for name := range grouped {
				tmpMetrics[name] = &metricSample{}
			}
		}

		scanErr := g.Ledger.VisitRequestEvents(ctx, scanFrom, to, func(row meter.Row) {
			// 1. 24h recentCalls（与 VisitRequestEvents(now-24h, now) 口径一致）
			if !row.Time.Before(recentFrom) && row.Time.Before(to) {
				tmpCalls.add(row)
			}

			// 2. 可选 model_metrics=1（30*24h 成本中位数 + 7d 可用率，含边界时刻）
			if tmpMetrics != nil && !row.Time.Before(metricsFrom) && !row.Time.After(to) {
				if name, managed := strings.CutPrefix(row.Capability, "model:managed/"); managed && len(row.Attempts) > 0 {
					if s := tmpMetrics[name]; s != nil {
						switch row.Status {
						case "ok", "succeeded", "failed", "error":
							last := row.Attempts[len(row.Attempts)-1]
							if !row.Time.Before(metricsSince7d) && (last.Status == "ok" || last.Status == "error") {
								s.total++
								if eventStatus(row.Status) == "ok" {
									s.ok++
								}
							}
							if modelCostSample(row) {
								s.costs = append(s.costs, *row.Microdollars)
							}
						}
					}
				}
			}

			// 3. 30 日模型/路由汇总与供应商状态日志（半开区间 [statsFrom, to)）
			if row.Time.Before(statsFrom) || !row.Time.Before(to) {
				return
			}
			costPending := row.CostPending || row.Status == "pending"
			if len(row.Attempts) == 0 && !strings.HasPrefix(row.Capability, "model:") {
				return
			}
			sr := meter.StatsRow{
				Time:          row.Time,
				RequestID:     row.RequestID,
				Capability:    row.Capability,
				ChannelID:     row.ChannelID,
				DeploymentID:  row.DeploymentID,
				Plugin:        row.Plugin,
				UpstreamModel: row.UpstreamModel,
				Status:        row.Status,
				Microdollars:  row.Microdollars,
				Currency:      row.Currency,
				PriceSource:   row.PriceSource,
				CostPending:   costPending,
				ErrorCode:     row.Error,
				Attempts:      row.Attempts,
			}
			tmpLog.add(sr)
			// 管理员测试行仅写入 tmpLog，不计入 30 日流量汇总。
			if len(sr.Attempts) > 0 && sr.Attempts[0].Test {
				return
			}
			// The requests of a model are those recorded under its name, as on its page.
			name := recordedModel(sr.Capability)
			ma := tmpMAccs[name]
			if ma == nil {
				ma = &trafficAcc{cost: meter.CostSummary{Cost: map[string]float64{}}}
				tmpMAccs[name] = ma
			}
			ma.requests++
			switch outcome, _ := outcomeOf(meter.Row{Status: sr.Status, Error: sr.ErrorCode, Attempts: sr.Attempts}, ""); outcome {
			case statusAnswered:
				ma.succeeded++
			case statusUnanswered:
				ma.failed++
			}
			if len(sr.Attempts) == 0 {
				if sr.Status != "ok" && sr.Status != "succeeded" && !(sr.Status == "unknown" && sr.CostPending) {
					return
				}
				chID := sr.DeploymentID
				if chID == "" && strings.HasPrefix(sr.Plugin, "channel-") {
					chID = strings.TrimPrefix(sr.Plugin, "channel-")
				}
				rc := sr.RowCostSummary()
				ma.speeds.unknownMode = true
				ma.cost.Add(rc)
				if !known[chID] {
					return
				}
				ra := tmpRAccs[chID]
				if ra == nil {
					ra = &trafficAcc{}
					tmpRAccs[chID] = ra
				}
				ra.requests++
				tmpOverall.requests++
				if sr.Status == "ok" || sr.Status == "succeeded" {
					ra.succeeded++
					tmpOverall.succeeded++
				} else {
					ra.failed++
					tmpOverall.failed++
				}
				tmpOverall.cost.Add(rc)
				return
			}

			var requestTouched, requestOK, requestFailed, attemptCostSeen bool
			settledRow := hasStatsRowSettledCost(sr)
			canceled := canceledRequest(sr.Status, sr.ErrorCode, sr.Attempts)
			for i, a := range sr.Attempts {
				chID := a.DeploymentID
				if chID == "" && strings.HasPrefix(a.Plugin, "channel-") {
					chID = strings.TrimPrefix(a.Plugin, "channel-")
				}
				c := attemptCost(a, settledRow)
				if hasCostValue(c) || c.PendingCostRows > 0 {
					attemptCostSeen = true
				}
				ma.cost.Add(c)
				ma.speeds.observe(a, sr.Status)
				switched := statsFailoverTo(sr.Attempts, i, statsUpstreamID(a)) != ""
				if switched {
					ma.failovers++
				}
				if !known[chID] {
					continue
				}
				ra := tmpRAccs[chID]
				if ra == nil {
					ra = &trafficAcc{}
					tmpRAccs[chID] = ra
				}
				// 单条路由维度按发往该路由的尝试次数统计。
				ra.requests++
				switch resultOf(a, canceled && i == len(sr.Attempts)-1) {
				case callAnswered:
					ra.succeeded++
					requestOK = true
				case callFailed:
					ra.failed++
					requestFailed = true
				}
				// 全局维度按请求去重：同一笔请求故障转移多次只计 1 笔请求。
				requestTouched = true
				tmpOverall.cost.Add(c)
				if ttft, tps, ok := a.SpeedSample(); ok {
					ra.speeds.add(ttft, tps)
				}
				if switched {
					tmpOverall.failovers++
				}
			}
			if !attemptCostSeen && settledRow {
				rc := sr.RowCostSummary()
				ma.cost.Add(rc)
				if requestTouched {
					tmpOverall.cost.Add(rc)
				}
			}
			if requestTouched {
				tmpOverall.requests++
				if requestOK {
					tmpOverall.succeeded++
				} else if requestFailed {
					tmpOverall.failed++
				}
			}
		})

		if scanErr == nil && ctx.Err() == nil {
			statsAvailable = true
			log = tmpLog
			tmpCalls.log = tmpLog
			calls = tmpCalls
			rAccs, mAccs = tmpRAccs, tmpMAccs
			modelMetrics = tmpMetrics
			overview = adminModelsOverview30d{
				Available:       true,
				Requests:        intPtr(tmpOverall.requests),
				SuccessRate:     rateRatio(tmpOverall.succeeded, tmpOverall.succeeded+tmpOverall.failed),
				Failovers:       intPtr(tmpOverall.failovers),
				Cost:            tmpOverall.cost.Cost,
				PendingCostRows: intPtr(tmpOverall.cost.PendingCostRows),
			}
		}
	}

	routeStats := make(map[string]adminRouteStats, len(rows))
	for _, c := range rows {
		rs := adminRouteStats{Price: g.resolveAdminModelPrice(c, statuses[c.ID].CatalogID)}
		if statsAvailable {
			if ra := rAccs[c.ID]; ra != nil {
				rs.Requests = intPtr(ra.requests)
				rs.SuccessRate = rateRatio(ra.succeeded, ra.succeeded+ra.failed)
				rs.Succeeded, rs.Failed = intPtr(ra.succeeded), intPtr(ra.failed)
				rs.statsSpeed = ra.speeds.summary()
			} else {
				rs.Requests = intPtr(0)
			}
		}
		routeStats[c.ID] = rs
	}

	summaries := make(map[string]adminModelSummary, len(grouped))
	for publicModel, routes := range grouped {
		providers, upstreams, canonicals := []string{}, []string{}, []string{}
		allDisabled, anyReady, anyCredErr, enabledCount, readyCount := len(routes) > 0, false, false, 0, 0
		var earliestCooldown *time.Time
		for i := range routes {
			c := routes[i]
			st := statuses[c.ID]
			if !slices.Contains(upstreams, c.UpstreamModel) {
				upstreams = append(upstreams, c.UpstreamModel)
			}
			if canon := catalog.CanonicalModelKey(c.effectiveCatalogModel()); canon != "" && !slices.Contains(canonicals, canon) {
				canonicals = append(canonicals, canon)
			}
			if c.Enabled {
				enabledCount++
				// 仅在路由具有真实 providerID 且未与静态插件限定名冲突时，才对外暴露 <provider>/<model> 寻址项。
				if pid := c.providerID; pid != "" && g.validateQualifiedName(pid, publicModel) == nil && !slices.Contains(providers, pid) {
					providers = append(providers, pid)
				}
				switch st.State {
				case "unopenable_credential", "credential_paused", "missing_credential", "missing_seal_key", "credential_origin_mismatch":
					anyCredErr = true
				}
			}
			if c.Enabled && st.State != "disabled" {
				allDisabled = false
			}
			if st.State == "ready" {
				anyReady = true
				readyCount++
			}
			if st.State == "cooldown" && st.CooldownUntil != nil && (earliestCooldown == nil || st.CooldownUntil.Before(*earliestCooldown)) {
				earliestCooldown = cloneTimePtr(st.CooldownUntil)
			}
		}
		if enabledCount == 0 && len(routes) > 0 {
			allDisabled = true
		}

		modelState, modelCooldown := "unknown", (*time.Time)(nil)
		switch {
		case allDisabled:
			modelState = "disabled"
		case anyReady:
			modelState = "ready"
		case earliestCooldown != nil:
			modelState, modelCooldown = "cooldown", earliestCooldown
		case anyCredErr:
			modelState = "credential_error"
		}

		// 计算该模型已授权的组织组与非管理员组（纯内存合并配置继承与门户授予，无循环内存储查询）。
		capID := "model:managed/" + publicModel
		inherited := g.Access.InheritedGroups(capID)
		granted := make([]string, 0, len(inherited)+len(exactCapToGroups[capID]))
		for _, name := range append(append([]string(nil), inherited...), exactCapToGroups[capID]...) {
			if _, ok := groupIsAdmin[name]; ok {
				granted = append(granted, name)
			}
		}
		slices.Sort(granted)
		granted = slices.Compact(granted)
		memberGroups := memberModelGroups(granted, groupIsAdmin)

		summary := adminModelSummary{
			PublicModel: publicModel, Status: modelState, CooldownUntil: modelCooldown,
			Providers: providers, UpstreamModels: upstreams, MixedUpstreams: len(upstreams) > 1, DifferentModels: len(canonicals) > 1,
			RouteCount: len(routes), EnabledRouteCount: enabledCount, ReadyRouteCount: readyCount,
			Groups: granted, MemberGroups: memberGroups, InheritedGroups: inherited, AllMembers: everyMemberIn(people, granted),
			Cost30d: map[string]float64{},
		}
		if cm := g.resolveDisplayCatalogModel(routes, publicModel); cm != nil {
			summary.DisplayName, summary.CanonicalModelID, summary.Family = cm.Name, cm.CanonicalID, cm.Family
			summary.CatalogStatus, summary.Retired = cm.Status, cm.Retired || cm.Status == "deprecated"
			summary.Context, summary.MaxOutput = cm.Context, cm.MaxOutput
			summary.ToolCall, summary.Reasoning, summary.StructuredOutput, summary.Modalities = cm.ToolCall, cm.Reasoning, cm.StructuredOutput, cm.Modalities
			summary.CapabilitiesKnown = cm.ToolCall != nil || cm.Reasoning != nil || cm.StructuredOutput != nil || (cm.Modalities != nil && len(cm.Modalities.Input) > 0)
			summary.ModelType, summary.Description, summary.DescriptionZH = cm.ModelType, cm.Description, cm.DescriptionZH
			summary.ReleaseDate, summary.DeprecationDate, summary.SunsetDate, summary.SuccessorModel = cm.ReleaseDate, cm.DeprecationDate, cm.SunsetDate, cm.SuccessorModel
			summary.ComparedTo, summary.WhatsNew, summary.WhatsNewZH, summary.IsLatestSnapshot = cm.ComparedTo, slices.Clone(cm.WhatsNew), slices.Clone(cm.WhatsNewZH), cm.IsLatestSnapshot
			summary.WireConstraints = cm.WireConstraints
		}
		if statsAvailable {
			if ma := mAccs[publicModel]; ma != nil {
				summary.Requests30d = intPtr(ma.requests)
				summary.SuccessRate30d = rateRatio(ma.succeeded, ma.succeeded+ma.failed)
				summary.Failovers30d = intPtr(ma.failovers)
				summary.Cost30d = ma.cost.Cost
				summary.PendingCostRows30d = intPtr(ma.cost.PendingCostRows)
				summary.statsSpeed = ma.speeds.summary()
				summary.modelTiming = ma.speeds.timing()
			} else {
				summary.Requests30d = intPtr(0)
				summary.Failovers30d = intPtr(0)
				summary.PendingCostRows30d = intPtr(0)
			}
		}
		if s := modelMetrics[publicModel]; s != nil {
			summary.SampleCount30d = intPtr(len(s.costs))
			summary.MedianCost30d = modelMedian(s.costs)
			summary.AvailabilityCount7d = intPtr(s.total)
			if s.total >= minimumModelSamples {
				summary.Availability7d = rateRatio(s.ok, s.total)
			}
		}
		summaries[publicModel] = summary
	}
	return summaries, routeStats, overview, briefs, log, calls
}

// everyMemberIn reports whether each active member belongs to one of groups.
// Administrators can use every model, so they do not count. It is false when
// there is no member yet or someone's groups are unknown.
func everyMemberIn(people []access.Person, groups []string) bool {
	members := 0
	for _, p := range people {
		if p.Disabled != nil || p.IsAdmin() {
			continue
		}
		if p.GroupsUnknown || !slices.ContainsFunc(p.Groups, func(name string) bool { return slices.Contains(groups, name) }) {
			return false
		}
		members++
	}
	return members > 0
}

func (g *Gateway) handleSaveChannel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the channel as application/json."}})
		return
	}
	var body struct {
		Channel
		APIKey          *string    `json:"api_key"`
		RotateKey       bool       `json:"rotate_key"`
		Reseal          bool       `json:"reseal"`
		HasSecret       bool       `json:"has_secret"`
		MaskedHint      string     `json:"masked_hint"`
		KeyVersion      string     `json:"key_version"`
		SecretUpdatedAt *time.Time `json:"secret_updated_at"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Invalid channel JSON or unknown field."}})
		return
	}
	create := r.Method == http.MethodPost
	pathID := r.PathValue("id")
	c := body.Channel
	upd := secretUpdate{apiKey: body.APIKey, rotateKey: body.RotateKey, reseal: body.Reseal}

	if !create && (body.RotateKey || body.Reseal) && c.Name == "" && c.BaseURL == "" && c.Protocol == "" && c.PublicModel == "" && c.UpstreamModel == "" {
		if c.ID != "" && c.ID != pathID {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Body and URL channel ids must match."}})
			return
		}
		saved, err := g.rotateOrResealChannel(pathID, c.Revision, upd, g.auditActor(w, r))
		var resp any
		if err == nil {
			resp = viewForChannel(saved)
		}
		writeChannelSaveResult(w, false, resp, err)
		return
	}

	if !create && c.ID != pathID {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Body and URL channel ids must match."}})
		return
	}
	saved, err := g.saveChannelWithSecretAndAudit(c, create, upd, g.auditActor(w, r))
	var resp any
	if err == nil {
		resp = viewForChannel(saved)
	}
	writeChannelSaveResult(w, create, resp, err)
}

func (g *Gateway) handleListConnections(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	connections := g.listConnections()
	views := make([]connectionView, 0, len(connections))
	for _, c := range connections {
		views = append(views, g.viewForConnection(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connections": views, "proxy_profiles": g.proxyProfiles(), "proxy_labels": g.proxyLabels(), "protocols": channelProtocols,
	})
}

// sent tells a JSON field that a request holds from one it leaves out. null
// counts as sent and gives the zero value.
type sent[T any] struct {
	present bool
	value   T
}

func (s *sent[T]) UnmarshalJSON(raw []byte) error {
	s.present = true
	return json.Unmarshal(raw, &s.value)
}

func (g *Gateway) handleSaveConnection(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the connection as application/json."}})
		return
	}
	var body struct {
		Connection
		Icon            json.RawMessage   `json:"icon"`
		APIKey          *string           `json:"api_key"`
		RotateKey       bool              `json:"rotate_key"`
		Reseal          bool              `json:"reseal"`
		HasSecret       bool              `json:"has_secret"`
		MaskedHint      string            `json:"masked_hint"`
		KeyVersion      string            `json:"key_version"`
		SecretUpdatedAt *time.Time        `json:"secret_updated_at"`
		AutoSync        *bool             `json:"auto_sync"`
		Models          []json.RawMessage `json:"models"`

		BillingMode       sent[string] `json:"billing_mode"`
		CostFactorBPS     sent[*int64] `json:"cost_factor_bps"`
		PreferredCurrency sent[string] `json:"preferred_currency"`

		OfficialPricing sent[*pricing.OfficialTerms] `json:"official_pricing"`

		SubscriptionPreset  *presetSelection `json:"subscription_preset"`
		PrepareSubscription bool             `json:"prepare_subscription"`
		Subscription        json.RawMessage  `json:"subscription"` // read only, ignored
		SubscriptionConsent *struct {
			subscriptionDecision
			RequiredRevision *int64 `json:"revision"`
		} `json:"subscription_consent"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<20), &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Invalid connection JSON or unknown field."}})
		return
	}
	connection := body.Connection
	connection.BillingMode, connection.CostFactorBPS, connection.PreferredCurrency = body.BillingMode.value, body.CostFactorBPS.value, body.PreferredCurrency.value
	connection.OfficialPricing = body.OfficialPricing.value
	connection.omitted = omittedBilling{mode: !body.BillingMode.present, factor: !body.CostFactorBPS.present, currency: !body.PreferredCurrency.present, official: !body.OfficialPricing.present}
	if body.AutoSync != nil {
		connection.AutoSync = *body.AutoSync
		connection.autoSyncSet = true
	}
	if body.Icon != nil {
		if err := json.Unmarshal(body.Icon, &connection.Icon); err != nil || connection.Icon == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "icon must be a string. Use an empty string to restore the automatic icon."}})
			return
		}
	}
	create := r.Method == http.MethodPost
	pathID := r.PathValue("id")
	upd := secretUpdate{apiKey: body.APIKey, rotateKey: body.RotateKey, reseal: body.Reseal}

	if len(body.Models) > 0 {
		if !create {
			writeErr(w, badRequestHint("Publish models through the connection publish endpoint instead of editing the account."))
			return
		}
		if len(connection.Deployments) > 0 {
			writeErr(w, badRequestHint("Send either models or deployments when creating an account, not both."))
			return
		}
		selections, err := parsePublishSelections(body.Models)
		if err != nil {
			writeErr(w, err)
			return
		}
		connection.pendingModels = selections
	}

	if body.SubscriptionConsent != nil {
		if body.SubscriptionConsent.RequiredRevision == nil || create || connection.ID != pathID || connection.Name != "" || connection.BaseURL != "" || len(connection.Deployments) > 0 || body.APIKey != nil || body.BillingMode.present ||
			body.RotateKey || body.Reseal || body.AutoSync != nil || body.Icon != nil || body.CostFactorBPS.present || body.PreferredCurrency.present || body.OfficialPricing.present ||
			connection.ProviderID != nil || connection.CredentialEnv != "" || connection.Proxy != "" || connection.DefaultGroups != nil || body.Subscription != nil {
			writeErr(w, badRequestHint("Send subscription_consent alone, with the connection id and revision, to PUT /admin/api/connections/{id}."))
			return
		}
		decision := body.SubscriptionConsent.subscriptionDecision
		decision.Revision = *body.SubscriptionConsent.RequiredRevision
		saved, err := g.decideSubscription(r.Context(), pathID, connection.Revision, decision, g.auditActor(w, r))
		var resp any
		if err == nil {
			resp = g.viewForConnection(saved)
		}
		writeChannelSaveResult(w, false, resp, err)
		return
	}

	if !create && (body.RotateKey || body.Reseal) && connection.Name == "" && connection.BaseURL == "" && len(connection.Deployments) == 0 && body.Icon == nil {
		if connection.ID != "" && connection.ID != pathID {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Body and URL connection ids must match."}})
			return
		}
		saved, err := g.rotateOrResealConnection(pathID, connection.Revision, upd, g.auditActor(w, r))
		var resp any
		if err == nil {
			resp = g.viewForConnection(saved)
		}
		writeChannelSaveResult(w, false, resp, err)
		return
	}

	if !create && connection.ID != pathID {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Body and URL connection ids must match."}})
		return
	}
	if body.SubscriptionPreset != nil {
		if !create || !body.PrepareSubscription {
			writeErr(w, errBadRequest)
			return
		}
		connection.preset = body.SubscriptionPreset
	}
	if body.PrepareSubscription {
		if !connection.onSubscription() {
			writeErr(w, errBadRequest)
			return
		}
		connection.prepareSubscription = true
	}
	saved, err := g.saveConnectionWithSecretAndAudit(connection, create, upd, g.auditActor(w, r))
	var resp any
	if err == nil {
		resp = g.viewForConnection(saved)
	}
	writeChannelSaveResult(w, create, resp, err)
}

func writeChannelSaveResult(w http.ResponseWriter, create bool, saved any, err error) {
	errObj := func(typ, msg string) map[string]string {
		e := map[string]string{"type": typ, "message": msg}
		if id := w.Header().Get("X-Portico-Request-Id"); id != "" {
			e["request_id"] = id
		}
		return e
	}
	switch {
	case errors.Is(err, channelConflict):
		writeJSON(w, http.StatusConflict, map[string]any{"error": errObj("conflict", err.Error())})
	case errors.Is(err, channelNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{"error": errObj("not_found", err.Error())})
	case errors.Is(err, errBadRequest), errors.Is(err, access.ErrNotEntitled), errors.Is(err, access.ErrStoreUnreadable):
		writeErr(w, err)
	case err != nil:
		slog.Error("save managed routing configuration", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": errObj("internal_error", "Could not save channel configuration.")})
	default:
		status := http.StatusOK
		if create {
			status = http.StatusCreated
		}
		writeJSON(w, status, saved)
	}
}

// Member access excludes implicit administrator access on both the model and the Inbox.
func memberModelGroups(granted []string, admin map[string]bool) []string {
	names := []string{}
	for _, name := range granted {
		if !admin[name] {
			names = append(names, name)
		}
	}
	return names
}
