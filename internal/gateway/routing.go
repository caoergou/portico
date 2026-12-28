package gateway

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/category"
	"github.com/caoergou/portico/internal/guardrails"
	"github.com/caoergou/portico/internal/manifest"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/model"
	"github.com/caoergou/portico/internal/pricing"
	"github.com/caoergou/portico/internal/provider"
)

// ProviderPrefs aliases provider.RoutingPolicy for the OpenRouter-compatible
// "provider" routing preferences subset.
type ProviderPrefs = provider.RoutingPolicy

// Both slices are immutable after publication. Live checks can only
// narrow the deployments eligible when the request entered.
type slotRoutePlan struct {
	slot     modelSlot
	targets  []string
	channels []Channel
}

type candidate struct {
	preserveAffinity bool

	planRoute       subscriptionRoute
	binding         string // the original credential, distinct from the billing identity
	funding         *meter.FundingSource
	accountName     string
	slotPlan        *slotRoutePlan
	slotRevision    int64 // Captured with the target, independently of deployment revisions.
	m               *manifest.Manifest
	id              string // provider/model, the capability Portico meters
	upstream        string // model name sent upstream
	baseModel       string // optional canonical base model for capabilities, wire hygiene & host rate fallback
	revision        uint64 // nonzero for managed deployments
	connectionID    string // captured with the routing configuration for this attempt
	deploymentID    string
	providerID      string
	egressName      string
	inputModalities []string               // nil for static providers and channels without an input policy
	rateCard        *pricing.RateCard      // deployment-specific override, if configured
	listed          map[string]listedModel // the account's own model list
	billingPolicy   pricing.AccountBillingPolicy
	officialPrice   *pricing.OfficialLink
	priceOpen       bool
	priority        int32 // 捕获自候选生成快照的优先级
	prioritySet     bool  // 是否已绑定候选快照的优先级
}

func in(list []string, s string) bool {
	return slices.Contains(list, s)
}

func (c candidate) effectiveModel() string { return factsModel(c.upstream, c.baseModel) }

func (c candidate) routingProviderID() string {
	if c.revision != 0 {
		return c.providerID
	}
	if c.m != nil {
		return c.m.Provider()
	}
	return ""
}

// Custom supplier IDs can be derived from a private account name. Only
// publish registered suppliers for prepaid capacity, even when supplier
// visibility is on. Routing, health and the admin ledger keep the original ID.
func memberProviderID(id string, mode pricing.BillingMode) string {
	if mode == pricing.BillingSubscriptionQuota || mode == pricing.BillingFreePool {
		if _, registered := provider.Lookup(id); !registered {
			return ""
		}
	}
	return id
}

func (c candidate) memberProviderID() string {
	return memberProviderID(c.routingProviderID(), c.billingPolicy.Mode)
}

// Model metadata on a subscription identifies the upstream account even
// when its registered provider is public.
func (c candidate) exposeUpstreamModel(showProviders bool) bool {
	return showProviders && c.billingPolicy.Mode != pricing.BillingSubscriptionQuota
}

const maxManagedWRRBuckets = 256

type managedTier struct {
	key        string
	selectable []candidate
	allActive  []candidate
}

// 检查候选在当前渠道快照中是否仍有效，避免将已过期或已禁用的旧版本排入可选层。
func candidateMatchesSnapshot(c candidate, byID map[string]Channel) bool {
	ch, ok := byID[c.deploymentID]
	return ok && ch.routable() && c.matchesConfig(ch)
}

func (c candidate) matchesConfig(ch Channel) bool {
	if c.billingPolicy.Mode == pricing.BillingSubscriptionQuota || ch.billingPolicy.Mode == pricing.BillingSubscriptionQuota {
		if c.binding == "" || c.binding != ch.fundingSource().SubscriptionID {
			return false
		}
	}
	return ch.Revision == c.revision && ch.providerID == c.providerID && (c.m == nil || ch.proxyURL == c.m.ProxyURL)
}

func (g *Gateway) planManagedTiers(public string, filtered []candidate, pp ProviderPrefs) ([]managedTier, []candidate) {
	rows := g.channels.snapshot()
	byID := make(map[string]Channel, len(rows))
	for _, ch := range rows {
		byID[ch.ID] = ch
	}

	type tier struct {
		priority int32
		rank     int
	}
	priorityOf := func(c candidate) int32 {
		if c.prioritySet {
			return c.priority
		}
		if ch, ok := byID[c.deploymentID]; ok && c.matchesConfig(ch) {
			return ch.Priority
		}
		return 0
	}
	// The formats of one route share its highest priority, as the model page shows it.
	routes := indexCandidateRoutes(rows, filtered)
	routePriority := make(map[string]int32, len(filtered))
	for _, c := range filtered {
		k := routes.key(c.deploymentID)
		if p, ok := routePriority[k]; !ok || priorityOf(c) > p {
			routePriority[k] = priorityOf(c)
		}
	}
	tierOf := func(c candidate) tier {
		return tier{routePriority[routes.key(c.deploymentID)], pp.OrderRank(c.routingProviderID())}
	}
	slices.SortFunc(filtered, func(a, b candidate) int {
		x, y := tierOf(a), tierOf(b)
		return cmp.Or(cmp.Compare(y.priority, x.priority), cmp.Compare(x.rank, y.rank), strings.Compare(a.deploymentID, b.deploymentID))
	})

	rs := g.router()
	selectable := make(map[tier][]candidate)
	allActiveByTier := make(map[tier][]candidate)
	eligible := make(map[tier]*strings.Builder)
	var tiers []tier
	var active []candidate
	for _, c := range filtered {
		t := tierOf(c)
		if eligible[t] == nil {
			eligible[t] = new(strings.Builder)
			tiers = append(tiers, t)
		}
		// 兼容集合决定桶的归属，桶内继续按健康成员重置权重。
		fmt.Fprintf(eligible[t], "%s=%d,", c.deploymentID, c.revision)
		if candidateMatchesSnapshot(c, byID) {
			active = append(active, c)
			allActiveByTier[t] = append(allActiveByTier[t], c)
			if rs.isSelectable(g, c) {
				selectable[t] = append(selectable[t], c)
			}
		}
	}

	out := make([]managedTier, 0, len(tiers))
	for _, t := range tiers {
		if len(selectable[t]) == 0 {
			continue
		}
		// 仅按模型、优先级与该层兼容部署集合分桶，避免未匹配的 provider.order 重置或驱逐活跃 WRR 桶。
		scope := fmt.Sprintf("%s|p=%d|peers=%s", public, t.priority, eligible[t])
		digest := sha256.Sum256([]byte(scope))
		out = append(out, managedTier{
			key:        string(digest[:]),
			selectable: selectable[t],
			allActive:  allActiveByTier[t],
		})
	}
	if len(out) == 0 && len(active) > 0 {
		// 空层时优先保留快照仍有效的暂避候选，避免过期旧候选掩盖有效候选的暂避原因与 Retry-After。
		return nil, active
	}
	return out, filtered
}

// 仅在真正准备向该层出站时推进其 WRR 轮次，并按当前快照与健康状态复筛，避免全层已暂避或失效时仍推进 WRR。
func (g *Gateway) orderManagedTier(mt managedTier) []candidate {
	rows := g.channels.snapshot()
	byID := make(map[string]Channel, len(rows))
	for _, ch := range rows {
		byID[ch.ID] = ch
	}
	rs := g.router()
	live := make([]candidate, 0, len(mt.selectable))
	for _, c := range mt.selectable {
		if candidateMatchesSnapshot(c, byID) && rs.isSelectable(g, c) {
			live = append(live, c)
		}
	}
	if len(live) == 0 {
		return mt.selectable
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.syncChannelWeightsLocked(rows)
	if len(live) > 1 && rs.wrr[mt.key] == nil && len(rs.wrr) >= maxManagedWRRBuckets {
		for stale := range rs.wrr {
			delete(rs.wrr, stale)
			break
		}
	}
	return preferRequestRoom(rs.orderRoutesWRRLocked(mt.key, live, indexCandidateRoutes(rows, live)))
}

func (g *Gateway) orderManagedCandidates(public string, filtered []candidate, pp ProviderPrefs) []candidate {
	tiers, fallback := g.planManagedTiers(public, filtered, pp)
	if len(tiers) == 0 {
		return fallback
	}
	out := make([]candidate, 0, len(filtered))
	for _, mt := range tiers {
		out = append(out, g.orderManagedTier(mt)...)
	}
	return out
}

// resolveModelRef recognizes a supplier-qualified managed model and otherwise
// preserves the existing bare, managed-prefixed, alias, and static resolution.
func (g *Gateway) resolveModelRef(asked string) (public, supplier string) {
	public, supplier, _ = g.resolveVisibleModelRef(asked, g.showProviders())
	return public, supplier
}

func (g *Gateway) resolveVisibleModelRef(asked string, show bool) (public, supplier string, revision int64) {
	// Resolve once. A switch while authorization or dispatch is in progress
	// must never associate a new revision with the old target.
	if slot, ok := g.lookupSlot(asked); ok {
		return slot.PrimaryModel, "", slot.Revision
	}
	public, supplier = g.resolveDirectModelRef(asked, show)
	return public, supplier, 0
}

func (g *Gateway) resolveDirectModelRef(asked string, show bool) (public, supplier string) {
	id := g.resolveAlias(asked)
	if !show {
		return id, ""
	}
	if !strings.Contains(id, "/") || strings.HasPrefix(id, "managed/") {
		return id, ""
	}
	supplier, public, _ = strings.Cut(id, "/")
	if g.validateQualifiedName(supplier, public) != nil {
		return id, ""
	}
	for _, c := range g.channels.snapshot() {
		if c.PublicModel == public && c.providerID == supplier {
			return public, supplier
		}
	}
	return id, ""
}

// candidates resolves a model and applies provider filters. Managed candidates
// keep configuration order until dispatch knows which can serve the request.
// Static candidates are ordered by prefs.order, then by plugin priority.
func (g *Gateway) candidates(p *access.Principal, asked string, pp ProviderPrefs, pin string) ([]candidate, error) {
	return g.candidatesForVisibility(p, asked, pp, pin, g.showProviders())
}

func (g *Gateway) candidatesForVisibility(p *access.Principal, asked string, pp ProviderPrefs, pin string, show bool) ([]candidate, error) {
	snap := g.channels.snapshot()
	slot, ok := g.lookupSlot(asked)
	if !ok {
		id, supplier := g.resolveDirectModelRef(asked, show)
		return g.candidatesForRef(p, asked, pp, pin, show, id, supplier, false, snap)
	}
	rows, err := g.slotTargetCandidates(p, asked, pp, pin, show, slot.PrimaryModel, slot.Revision, snap)
	if pin != "" {
		// A reply from a fallback carries a pin for that target. Only honor it
		// while the slot still includes it and the primary remains authorized.
		if errors.Is(err, errInvalidSessionPin) || errors.Is(err, category.ErrNoVendor) && g.entitledForModel(p, "managed/"+slot.PrimaryModel, asked) {
			for _, target := range slot.FallbackModels {
				if pinned, e := g.slotTargetCandidates(p, asked, pp, pin, show, target, slot.Revision, snap); e == nil {
					return pinned, nil
				}
			}
		}
		return rows, err
	}
	if err != nil && errors.Is(err, category.ErrNoVendor) && (pp.AllowFallbacks == nil || *pp.AllowFallbacks) && g.entitledForModel(p, "managed/"+slot.PrimaryModel, asked) {
		for idx, target := range slot.FallbackModels {
			next, nextErr := g.slotTargetCandidates(p, asked, pp, "", show, target, slot.Revision, snap)
			if nextErr == nil {
				if rem := slot.FallbackModels[idx+1:]; len(rem) > 0 {
					plan := &slotRoutePlan{slot: slot, targets: rem, channels: snap}
					for i := range next {
						next[i].slotPlan = plan
					}
				}
				return next, nil
			}
			if !errors.Is(nextErr, category.ErrNoVendor) {
				return nil, nextErr
			}
		}
	}
	if len(slot.FallbackModels) > 0 {
		plan := &slotRoutePlan{slot: slot, targets: slot.FallbackModels, channels: snap}
		for i := range rows {
			rows[i].slotPlan = plan
		}
	}
	return rows, err
}

func (g *Gateway) slotTargetCandidates(p *access.Principal, asked string, pp ProviderPrefs, pin string, show bool, id string, revision int64, snap []Channel) ([]candidate, error) {
	qualified := g.hiddenManagedQualifier(id)
	rows, err := g.candidatesForRef(p, asked, pp, pin, show, qualified, "", true, snap)
	if rejected, ok := err.(*channelRejection); ok {
		rejected.slotRevision = revision
	}
	for i := range rows {
		rows[i].slotRevision = revision
	}
	return rows, err
}

func (g *Gateway) candidatesForRef(p *access.Principal, asked string, pp ProviderPrefs, pin string, show bool, id, supplier string, slot bool, snap []Channel) ([]candidate, error) {
	if supplier != "" {
		id = g.hiddenManagedQualifier(id)
	}
	if rows, ok, err := g.channelCandidates(p, id, asked, show, snap); ok {
		if err != nil {
			return nil, err
		}
		public := strings.TrimPrefix(rows[0].id, "managed/")
		pp, err = pp.ConstrainSupplier(supplier)
		if err != nil {
			return nil, &channelRejection{publicModel: public, requestedModel: asked, cause: err}
		}
		// 在预留前将候选与同 revision 快照的优先级绑定，避免后续排序混用新旧配置版本。
		byID := make(map[string]Channel, len(snap))
		var pool []string
		targets := map[string]string{}
		for _, ch := range snap {
			byID[ch.ID] = ch
			if ch.PublicModel == public && (ch.billingPolicy.Mode != pricing.BillingSubscriptionQuota || p != nil && p.Admin && channelID.MatchString(pin)) {
				pool = append(pool, ch.ID)
			}
		}
		if pin != "" {
			for _, c := range rows {
				if c.planRoute.history != "" {
					pool = append(pool, c.planRoute.history)
					targets[c.planRoute.history] = c.deploymentID
				}
			}
			// Resolve before filtering so that a pin naming a deployment that
			// cannot serve right now still fails as unavailable, not invalid.
			var err error
			// Every pin refusal carries the same cause so that the recorded
			// row is identical whatever made the pin unusable.
			if pin, err = g.resolvePin(p, public, pin, pool); err != nil {
				return nil, &channelRejection{publicModel: public, requestedModel: asked, cause: errInvalidSessionPin}
			}
			if target, ok := targets[pin]; ok {
				pin = target
			}
			if pp.CheckPinnedProvider(byID[pin].providerID) != nil {
				return nil, &channelRejection{publicModel: public, requestedModel: asked, cause: errInvalidSessionPin}
			}
		}
		var filtered []candidate
		for _, c := range rows {
			providerID := c.routingProviderID()
			if pin != "" && c.deploymentID != pin {
				continue
			}
			if !pp.Allows(providerID) {
				continue
			}
			if ch, exists := byID[c.deploymentID]; exists && c.matchesConfig(ch) {
				c.priority = ch.Priority
				c.prioritySet = true
			}
			filtered = append(filtered, c)
		}
		if len(filtered) == 0 {
			err := fmt.Errorf("%w: no available channel for model %q", category.ErrNoVendor, id)
			return nil, &channelRejection{publicModel: public, requestedModel: asked, cause: err}
		}
		return filtered, nil
	}
	if slot {
		// A removed managed target must never fall through to a static model.
		public := id
		for strings.HasPrefix(public, "managed/") {
			public = strings.TrimPrefix(public, "managed/")
		}
		cause := error(access.ErrNotEntitled)
		if g.entitledForModel(p, "managed/"+public, asked) {
			cause = fmt.Errorf("%w: no available channel for model %q", category.ErrNoVendor, id)
		}
		return nil, &channelRejection{publicModel: public, requestedModel: asked, cause: cause}
	}
	if pin != "" {
		return nil, badRequestHint("Select a managed model when specifying X-Portico-Channel.")
	}
	if err := g.staticSpending(context.Background(), asked); err != nil {
		return nil, err
	}
	// 隐藏模式下直接输入的名字只能匹配获准的公开模型名，不能解释为指定供应商。
	if strings.Contains(id, "/") && (show || id != asked) {
		m, up, err := g.findModel(id)
		if err != nil {
			return nil, err
		}
		if m == nil {
			// Name what was asked for: an alias may lead to a hidden provider.
			return nil, g.newUnknownModelError(p, asked, show)
		}
		cand := candidate{m: m, id: id, upstream: up}
		if !pp.Allows(cand.routingProviderID()) {
			return nil, fmt.Errorf("%w: no available provider serves %q under provider routing policy", category.ErrNoVendor, id)
		}
		return []candidate{cand}, nil
	}
	var out []candidate
	unconfigured := false
	excluded := false
	for _, m := range g.Plugins() {
		if m.Kind != manifest.KindModel {
			continue
		}
		for _, mid := range g.modelIDs(m) {
			_, name, _ := model.Split(mid)
			if name != id || !g.Access.Entitled(p, "model:"+mid) {
				continue
			}
			cand := candidate{m: m, id: mid, upstream: name}
			if !pp.Allows(cand.routingProviderID()) {
				excluded = true
				continue
			}
			if len(m.MissingSecrets()) > 0 {
				unconfigured = true
				continue
			}
			out = append(out, cand)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := pp.OrderRank(out[i].routingProviderID()), pp.OrderRank(out[j].routingProviderID()); ri != rj {
			return ri < rj
		}
		return out[i].m.Priority > out[j].m.Priority
	})
	if len(out) == 0 {
		if unconfigured || excluded {
			return nil, fmt.Errorf("%w: no configured provider serves %q", category.ErrNoVendor, id)
		}
		return nil, g.newUnknownModelError(p, asked, show)
	}
	return out, nil
}

// attemptWriter holds back an upstream failure (401/403/404, 429, or 5xx, or
// nothing written at all) so the next provider can be tried or redacted.
// Anything else is passed through as soon as the status is known, so streams
// are not buffered.
type attemptWriter struct {
	w           http.ResponseWriter
	hdr         http.Header
	status      int
	buf         bytes.Buffer
	committed   bool
	started     time.Time
	firstByteMS *int64
	// successHeader is sent only when the attempt commits a 2xx status.
	successHeader [2]string
	hideProviders bool
	guardResult   guardrails.RedactResult
	restoreMap    guardrails.RestoreMap
	restoreWriter *EgressRestoreWriter
}

func newAttempt(w http.ResponseWriter) *attemptWriter {
	return &attemptWriter{w: w, hdr: http.Header{}, started: time.Now()}
}

func retryable(status int) bool { return status == 429 || status >= 500 }

func holdBackStatus(status int) bool {
	return status >= http.StatusBadRequest
}

func (a *attemptWriter) Header() http.Header { return a.hdr }

func (a *attemptWriter) WriteHeader(code int) {
	if a.status != 0 {
		return
	}
	a.status = code
	if !holdBackStatus(code) {
		a.commit()
	}
}

func isInternalUpstreamRateHeader(k string) bool {
	lk := strings.ToLower(k)
	return lk == "x-request-id" || lk == "retry-after-ms" ||
		strings.HasPrefix(lk, "anthropic-ratelimit-") ||
		strings.HasPrefix(lk, "x-ratelimit-")
}

func (a *attemptWriter) commit() {
	is2xx := a.status >= 200 && a.status < 300
	willRestore := is2xx && len(a.restoreMap) > 0
	for k, v := range a.hdr {
		// 上游请求编号与内部速率头仅留在网关供健康/账本使用，不向成员响应透传（INV-11）。
		if isInternalUpstreamRateHeader(k) {
			continue
		}
		if willRestore && strings.EqualFold(k, "Content-Length") {
			continue
		}
		if a.hideProviders && (strings.EqualFold(k, model.PorticoWarningHeader) || strings.EqualFold(k, "Warning")) {
			continue
		}
		a.w.Header()[k] = v
	}
	if a.hideProviders {
		if supWarns := neutralizeHiddenSupplierWarnings(model.ExtractSupplierWarnings(a.hdr)); len(supWarns) > 0 {
			model.AddSupplierWarnings(a.w.Header(), supWarns...)
		}
		a.w.Header().Del("X-Portico-Provider")
		a.w.Header().Del("X-Portico-Fallback-From")
	}
	if willRestore {
		a.w.Header().Del("Content-Length")
		a.restoreWriter = NewEgressRestoreWriter(a.w, a.restoreMap)
		a.restoreMap = nil
	}
	if is2xx {
		if a.successHeader[0] != "" {
			a.w.Header().Set(a.successHeader[0], a.successHeader[1])
		}
		ApplyGuardrailHeaders(a.w.Header(), a.guardResult)
	}
	a.w.WriteHeader(a.status)
	a.committed = true
}

func (a *attemptWriter) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.WriteHeader(http.StatusOK)
	}
	if a.committed {
		var (
			n   int
			err error
		)
		if a.restoreWriter != nil {
			n, err = a.restoreWriter.Write(b)
		} else {
			n, err = a.w.Write(b)
		}
		if len(b) > 0 && a.status >= 200 && a.status < 300 && a.firstByteMS == nil {
			elapsed := time.Since(a.started).Milliseconds()
			a.firstByteMS = &elapsed
		}
		return n, err
	}
	return a.buf.Write(b)
}

func (a *attemptWriter) Flush() {
	if !a.committed {
		return
	}
	if a.restoreWriter != nil {
		a.restoreWriter.Flush()
		return
	}
	if f, ok := a.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (a *attemptWriter) closeRestore() error {
	var err error
	if a.restoreWriter != nil {
		err = a.restoreWriter.Close()
		a.restoreWriter = nil
	}
	if a.restoreMap != nil {
		ClearRestoreMap(&a.restoreMap)
	}
	return err
}

// release sends a held-back failure to the client as is.
func (a *attemptWriter) release() {
	if a.committed || a.status == 0 {
		return
	}
	// The retry decision already selected the delay across all attempts.
	a.hdr.Del("Retry-After")
	a.commit()
	_, _ = a.w.Write(a.buf.Bytes())
}
