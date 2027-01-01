package gateway

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/seal"
	"github.com/caoergou/tollarch/internal/subscription"
)

var (
	connectionProviderPattern    = regexp.MustCompile(`^[a-z0-9-]{2,32}$`)
	connectionProviderSeparators = regexp.MustCompile(`[^a-z0-9-]+`)
)

// Connection owns the transport and credential shared by its model deployments.
type Connection struct {
	disabledSince          map[string]time.Time // immutable timestamps by public model, "" for the account
	preset                 *presetSelection
	presetReceipt          *subscription.ProviderPlugin
	prepareSubscription    bool // one write only, never a routing or consent property
	sealedSecret           string
	secretMaskedHint       string
	secretKeyVersion       string
	secretUpdatedAt        *time.Time
	rateCardID             *string
	weight                 int
	softBudgetMicrodollars *int64
	archivedAt             *time.Time
	createdAt              time.Time
	autoSyncSet            bool
	syncStateRaw           *string // raw non-NULL sync_state_json kept for CAS repair when unreadable
	omitted                omittedBilling
	pendingModels          []modelSelection
	ID                     string               `json:"id"`
	ProviderID             *string              `json:"provider,omitempty"`
	Name                   string               `json:"name"`
	Icon                   *string              `json:"icon,omitempty"`
	BaseURL                string               `json:"base_url"`
	CredentialEnv          string               `json:"credential_env,omitempty"`
	Proxy                  string               `json:"proxy,omitempty"`
	Weight                 int                  `json:"weight,omitempty"`
	RateCard               *pricing.RateCard    `json:"rate_card,omitempty"`
	ClearRateCard          bool                 `json:"clear_rate_card,omitempty"` // write only
	Revision               uint64               `json:"revision"`
	Deployments            []Deployment         `json:"deployments"`
	DefaultGroups          []string             `json:"default_groups"`
	AutoSync               bool                 `json:"auto_sync"`
	SyncState              *connectionSyncState `json:"sync_state,omitempty"`
	BillingMode            string               `json:"billing_mode,omitempty"`
	CostFactorBPS          *int64               `json:"cost_factor_bps,omitempty"`
	PreferredCurrency      string               `json:"preferred_currency,omitempty"`
	// OfficialPricing is set when the account charges the makers' official
	// prices times CostFactorBPS.
	OfficialPricing *pricing.OfficialTerms `json:"official_pricing,omitempty"`
}

// omittedBilling names the billing settings that an account write left out. The
// write keeps the saved ones; the values of the Connection apply otherwise.
type omittedBilling struct{ mode, factor, currency, official bool }

// continueAs takes over the settings of the shared account that its only route
// has left. Both call the same address, so the agreement with the provider, the
// list read there and the choices of the administrator still apply.
func (c *Connection) continueAs(shared Connection) {
	c.BaseURL = shared.BaseURL
	c.BillingMode, c.CostFactorBPS, c.PreferredCurrency = shared.BillingMode, cloneInt64Ptr(shared.CostFactorBPS), shared.PreferredCurrency
	c.OfficialPricing = cloneTerms(shared.OfficialPricing)
	c.softBudgetMicrodollars = cloneInt64Ptr(shared.softBudgetMicrodollars)
	c.AutoSync, c.DefaultGroups, c.SyncState = shared.AutoSync, slices.Clone(shared.DefaultGroups), shared.SyncState.clone()
	c.releaseUnrouted()
}

// releaseUnrouted lets the listed models that lost their last route be added again.
func (c *Connection) releaseUnrouted() {
	if c.SyncState == nil {
		return
	}
	for i := range c.SyncState.Upstream {
		entry := &c.SyncState.Upstream[i]
		if entry.Status == "configured" && !slices.ContainsFunc(c.Deployments, func(d Deployment) bool {
			return d.archivedAt == nil && d.UpstreamModel == entry.ID
		}) {
			entry.Status = "new"
		}
	}
}

// defaultPrice is the price in use for the routes without one of their own. Official
// prices replace it. It stays saved then, and applies again once they are off.
func (c Connection) defaultPrice() *string {
	if c.OfficialPricing != nil {
		return nil
	}
	return c.rateCardID
}

func (c Connection) billingPolicy() pricing.AccountBillingPolicy {
	return pricing.AccountBillingPolicy{
		Mode:              pricing.BillingMode(strings.TrimSpace(c.BillingMode)),
		CostFactorBPS:     cloneInt64Ptr(c.CostFactorBPS),
		PreferredCurrency: strings.ToUpper(strings.TrimSpace(c.PreferredCurrency)),
		Official:          cloneTerms(c.OfficialPricing),
	}
}

func cloneTerms(t *pricing.OfficialTerms) *pricing.OfficialTerms {
	if t == nil {
		return nil
	}
	return new(*t)
}

// connectionSyncState is the persisted upstream directory snapshot of one
// supplier account. It never changes deployments or grants by itself. A price in
// it applies until the administrator sets one; see pricing.Resolve.
type connectionSyncState struct {
	PartialBaseline bool                                  `json:"partial_baseline,omitempty"`
	raw             *string                               // original representation, for comparison across versions
	Changes         []providerChange                      `json:"changes,omitempty"`
	Official        map[string]*catalog.CardCurrencyPrice `json:"official,omitempty"`
	Unchecked       bool                                  `json:"unchecked,omitempty"`
	OnPlan          bool                                  `json:"on_plan,omitempty"` // read while no price applied

	listed       map[string]listedModel // see index
	LastSyncedAt *time.Time             `json:"last_synced_at"`
	LastError    string                 `json:"last_error,omitempty"`
	Upstream     []upstreamModelEntry   `json:"upstream"`
	// ListAddress is where the list was read. Its prices apply only there.
	ListAddress string `json:"list_address,omitempty"`
}

// upstreamModelEntry pairs one upstream model ID with the backend's diff verdict
// (new, configured or retired) and the catalog card fields shown in the console.
type upstreamModelEntry struct {
	DateSource string `json:"date_source,omitempty"`
	Status     string `json:"status"`
	providerModelCard
	// ListPrice is the price that the provider's list stated at ListPriceAt.
	// Versions without these fields ignore them.
	ListPrice   *catalog.CardCurrencyPrice `json:"list_price,omitempty"`
	ListPriceAt *time.Time                 `json:"list_price_at,omitempty"`
}

func (s *connectionSyncState) clone() *connectionSyncState {
	if s == nil {
		return nil
	}
	out := *s
	out.LastSyncedAt = cloneTimePtr(s.LastSyncedAt)
	out.Upstream = slices.Clone(s.Upstream)
	out.Changes = slices.Clone(s.Changes)
	return &out
}

// notePlan forgets the prices read before a plan. None of them applies on it,
// and the first ones read after it are the next baseline, also when nobody read
// the list meanwhile or a version did that does not note the plan.
func (c *Connection) notePlan() {
	if c.SyncState == nil || !c.onPlan() {
		return
	}
	c.SyncState.OnPlan, c.SyncState.Official = true, nil
	c.SyncState.Changes = slices.DeleteFunc(c.SyncState.Changes, func(p providerChange) bool { return p.Kind == "price" })
}

func encodeSyncState(s *connectionSyncState) *string {
	if s == nil {
		return nil
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	text := string(raw)
	return &text
}

func decodeSyncState(raw *string) *connectionSyncState {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil
	}
	var s connectionSyncState
	if err := json.Unmarshal([]byte(*raw), &s); err != nil {
		return nil
	}
	s.raw = raw
	s.index()
	return &s
}

// storedSyncState returns the persisted sync_state_json text for CAS checks,
// preserving an unreadable raw value so a later sync or save can repair it
// without disabling optimistic concurrency control.
func (c Connection) storedSyncState() *string {
	if c.SyncState != nil {
		return snapshotText(c.SyncState)
	}
	return c.syncStateRaw
}

type Deployment struct {
	rateCardID             *string
	weight                 int
	softBudgetMicrodollars *int64
	archivedAt             *time.Time
	createdAt              time.Time
	// offWithSupplier marks a route turned off because its whole supplier was.
	// Turning the supplier on again leaves routes that were off before.
	offWithSupplier bool
	// priceOpen marks a route that a version without official prices saved, until
	// SettleOfficialPrices has decided about its price.
	priceOpen     bool
	laterInputs   []string          // input kinds of a later release, see later_values.go
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Protocol      string            `json:"protocol"`
	PublicModel   string            `json:"public_model"`
	UpstreamModel string            `json:"upstream_model"`
	BaseModel     string            `json:"base_model,omitempty"`
	Priority      int32             `json:"priority"`
	Weight        int               `json:"weight,omitempty"`
	RateCard      *pricing.RateCard `json:"rate_card,omitempty"`
	ClearRateCard bool              `json:"clear_rate_card,omitempty"` // write only: return to the inherited or catalog price
	// OfficialPrice is the maker's price that an administrator chose. It changes
	// only through supplierSettings, which checks that there is such a price.
	OfficialPrice   *pricing.OfficialLink `json:"official_price,omitempty"`
	InputModalities []string              `json:"input_modalities,omitempty"`
	Enabled         bool                  `json:"enabled"`
	// EverEnabled records that the route has been enabled at least once, so a
	// retest can tell a route that never ran from one that was paused.
	EverEnabled bool `json:"ever_enabled"`
	// DisabledAt records when the route became off. It is read-only: writes
	// keep the saved time while the route stays off and clear it on enable.
	DisabledAt *time.Time `json:"disabled_at,omitempty"`
	Revision   uint64     `json:"revision"`
	BasePath   string     `json:"base_path,omitempty"`
}

type secretUpdate struct {
	apiKey    *string
	rotateKey bool
	reseal    bool
}

func cloneTimePtr(p *time.Time) *time.Time {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func strPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	v := s
	return &v
}

func normalizeConnectionGroups(groups []string) []string {
	out := make([]string, 0, len(groups))
	for _, group := range groups {
		if name := strings.TrimSpace(group); name != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (g *Gateway) validateConnectionGroups(groups []string) error {
	if len(groups) == 0 || g.Access == nil {
		return nil
	}
	known := make(map[string]bool)
	for _, group := range g.Access.GroupList() {
		known[group.Name] = true
	}
	for _, name := range groups {
		if !known[name] {
			return badRequestHint("Default groups must name existing organization groups.")
		}
	}
	return nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func effectiveWeight(w int) int {
	if w > 0 {
		return w
	}
	return 1
}

func parseRateCard(raw *string) *pricing.RateCard {
	if raw == nil {
		return nil
	}
	s := strings.TrimSpace(*raw)
	if !strings.HasPrefix(s, "{") {
		return nil
	}
	// A malformed optional annotation must never discard an otherwise valid
	// override and silently fall back to a cheaper connection-wide price.
	var stored struct {
		pricing.RateCard
		Threshold json.RawMessage `json:"context_threshold_tokens"`
	}
	if err := json.Unmarshal([]byte(s), &stored); err != nil {
		return nil
	}
	if len(stored.Threshold) != 0 {
		var tokens int64
		if json.Unmarshal(stored.Threshold, &tokens) == nil {
			stored.ContextThresholdTokens = &tokens
			if pricing.ResolveModelRates(&stored.RateCard, nil, "", "").ContextThresholdTokens == 0 {
				stored.ContextThresholdTokens = nil
			}
		}
	}
	return &stored.RateCard
}

// applyRateCard is the one rule for a price in a write: omitted keeps the saved
// price, clear removes it, and a card replaces it.
func applyRateCard(saved *string, rc *pricing.RateCard, clear bool) (*string, error) {
	switch {
	case clear && rc != nil:
		return nil, badRequestHint("Send either rate_card or clear_rate_card.")
	case clear:
		return nil, nil
	case rc == nil:
		return saved, nil
	}
	return encodeRateCard(rc)
}

type routePriorState struct {
	hidden          bool
	hasTokens       bool
	hasSearch       bool
	hadOfficial     bool
	droppedOfficial bool
}

func captureRoutePrior(defaultCardRaw *string, d Deployment) routePriorState {
	if defaultCardRaw == nil {
		return routePriorState{}
	}
	rc := parseRateCard(d.rateCardID)
	return routePriorState{
		hidden:      (d.rateCardID != nil && *d.rateCardID != *defaultCardRaw) || (d.rateCardID == nil && d.OfficialPrice != nil),
		hasTokens:   rc.HasOwnTokenPrice(),
		hasSearch:   rc != nil && rc.SearchPerCallMicrodollars != nil,
		hadOfficial: d.OfficialPrice != nil,
	}
}

func searchOnlyRateCard(rc *pricing.RateCard) (*string, bool) {
	if rc == nil || rc.SearchPerCallMicrodollars == nil {
		return nil, false
	}
	cur := strings.ToUpper(strings.TrimSpace(rc.Currency))
	if *rc.SearchPerCallMicrodollars < 0 || (cur != "" && !pricing.ValidCurrency(cur)) {
		return nil, false
	}
	encoded, err := encodeRateCard(&pricing.RateCard{
		Currency:                  rc.Currency,
		SearchPerCallMicrodollars: cloneInt64Ptr(rc.SearchPerCallMicrodollars),
	})
	if err != nil || encoded == nil {
		return nil, false
	}
	return encoded, true
}

// clearSingleRouteDefault removes an inherited or duplicated account-level
// default card when a route-level write replaces or clears all live routes'
// pricing, narrows token+search defaults to search-only when hidden search
// fees must survive, and refuses mixed supplier writes whose routes conflict.
func clearSingleRouteDefault(conn *Connection, editedRoutes int, clearCard, setOfficial bool, newCard *pricing.RateCard, priors []routePriorState) error {
	if conn.defaultPrice() == nil || conn.liveRoutes() != editedRoutes {
		return nil
	}
	defaultCard := parseRateCard(conn.defaultPrice())
	defaultHasTokens := defaultCard.HasOwnTokenPrice()
	defaultHasSearch := defaultCard != nil && defaultCard.SearchPerCallMicrodollars != nil
	switch {
	case clearCard:
	case setOfficial:
		var anyNeedSearch, anyStrippedSearch bool
		for _, p := range priors {
			if defaultHasSearch && ((p.hasTokens && p.hasSearch) || (defaultHasTokens && !p.hidden && !p.hasSearch)) {
				anyStrippedSearch = true
			}
			if defaultHasSearch && !p.hasSearch && (p.hidden || !defaultHasTokens) {
				anyNeedSearch = true
			}
		}
		if anyStrippedSearch && anyNeedSearch {
			return badRequestHint("This account has a default search fee that conflicts with mixed route overrides; edit the account default or clear route overrides first.")
		}
		if anyNeedSearch {
			if defaultHasTokens {
				searchCard, ok := searchOnlyRateCard(defaultCard)
				if !ok {
					return badRequestHint("This account has a default rate card that conflicts with route overrides; edit the account default first.")
				}
				conn.rateCardID, conn.RateCard = searchCard, nil
			}
			return nil
		}
		if !defaultHasTokens && !anyStrippedSearch {
			return nil
		}
	case newCard != nil:
		newHasSearch := newCard.SearchPerCallMicrodollars != nil
		newHasTokens := newCard.HasOwnTokenPrice() || !newHasSearch
		var anyNeedTokens, anyNeedSearch, anyStrippedTokens, anyStrippedSearch bool
		for _, p := range priors {
			if defaultHasTokens && !newHasTokens {
				if !p.hasTokens && !p.hadOfficial {
					anyNeedTokens = true
				} else if p.hasTokens || p.droppedOfficial {
					anyStrippedTokens = true
				}
			}
			if defaultHasSearch && !newHasSearch {
				if p.hidden && !p.hasSearch {
					anyNeedSearch = true
				} else {
					anyStrippedSearch = true
				}
			}
		}
		if (anyStrippedSearch && anyNeedSearch) || (anyStrippedTokens && anyNeedTokens) || (anyNeedTokens && anyStrippedSearch) {
			return badRequestHint("This account has a default rate card that conflicts with mixed route overrides; edit the account default or include both token and search prices.")
		}
		if anyNeedSearch && defaultHasTokens && !anyNeedTokens {
			if searchCard, ok := searchOnlyRateCard(defaultCard); ok {
				conn.rateCardID, conn.RateCard = searchCard, nil
				return nil
			}
			return badRequestHint("This account has a default rate card that conflicts with mixed route overrides; edit the account default first.")
		}
		if anyNeedTokens || anyNeedSearch {
			return nil
		}
	default:
		var anyDroppedSearchOnly, anyNeedTokens, anyNeedSearch bool
		for _, p := range priors {
			if p.droppedOfficial && p.hasSearch && !p.hasTokens {
				anyDroppedSearchOnly = true
				continue
			}
			if defaultHasTokens && !p.hasTokens && (!p.hadOfficial || p.droppedOfficial) {
				anyNeedTokens = true
			}
			if defaultHasSearch && !p.hasSearch {
				anyNeedSearch = true
			}
		}
		if !anyDroppedSearchOnly {
			return nil
		}
		if anyNeedTokens {
			return badRequestHint("This account has a default rate card that conflicts with mixed route overrides; edit the account default or clear route overrides first.")
		}
		if anyNeedSearch {
			if defaultHasTokens {
				searchCard, ok := searchOnlyRateCard(defaultCard)
				if !ok {
					return badRequestHint("This account has a default rate card that conflicts with mixed route overrides; edit the account default first.")
				}
				conn.rateCardID, conn.RateCard = searchCard, nil
			}
			return nil
		}
	}
	conn.rateCardID, conn.RateCard = nil, nil
	return nil
}

func encodeRateCard(rc *pricing.RateCard) (*string, error) {
	if rc == nil {
		return nil, nil
	}
	if rc.ContextThresholdTokens != nil && pricing.ResolveModelRates(rc, nil, "", "").ContextThresholdTokens == 0 {
		return nil, badRequestHint("Set a positive safe integer token threshold and complete input and output prices.")
	}
	for _, ptr := range []*int64{
		rc.InputMicrodollarsPer1M,
		rc.OutputMicrodollarsPer1M,
		rc.CacheReadMicrodollarsPer1M,
		rc.CacheWriteMicrodollarsPer1M,
		rc.SearchPerCallMicrodollars,
		rc.ExplicitCacheReadMicrodollarsPer1M,
		rc.CacheWrite1hMicrodollarsPer1M,
	} {
		if ptr != nil && *ptr < 0 {
			return nil, badRequestHint("Set non-negative prices in rate_card.")
		}
	}
	if rc.ExplicitCacheReadBps < 0 || rc.CacheWrite1hBps < 0 {
		return nil, badRequestHint("Set non-negative cache rules in rate_card.")
	}
	copyCard := *rc
	copyCard.Currency = strings.ToUpper(strings.TrimSpace(copyCard.Currency))
	if copyCard.Currency == "" {
		copyCard.Currency = "USD"
	}
	if !pricing.ValidCurrency(copyCard.Currency) {
		return nil, badRequestHint("Set rate_card.currency to a three-letter code such as USD or CNY.")
	}
	raw, err := json.Marshal(copyCard)
	if err != nil {
		return nil, err
	}
	s := string(raw)
	return &s, nil
}

func (c Connection) resolveSealedSecret() (string, error) {
	if c.sealedSecret == "" {
		return "", nil
	}
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		return "", err
	}
	plain, err := kr.OpenOriginSecret(seal.KindChannel, c.ID, c.BaseURL, c.sealedSecret)
	if err != nil {
		return "", err
	}
	secret := string(plain)
	clear(plain)
	return secret, nil
}

func (c Connection) clone() Connection {
	c.ProviderID = cloneStrPtr(c.ProviderID)
	c.Icon = cloneStrPtr(c.Icon)
	c.secretUpdatedAt = cloneTimePtr(c.secretUpdatedAt)
	c.rateCardID = cloneStrPtr(c.rateCardID)
	c.softBudgetMicrodollars = cloneInt64Ptr(c.softBudgetMicrodollars)
	c.CostFactorBPS = cloneInt64Ptr(c.CostFactorBPS)
	c.OfficialPricing = cloneTerms(c.OfficialPricing)
	c.archivedAt = cloneTimePtr(c.archivedAt)
	c.DefaultGroups = slices.Clone(c.DefaultGroups)
	c.SyncState = c.SyncState.clone()
	c.syncStateRaw = cloneStrPtr(c.syncStateRaw)
	if c.pendingModels != nil {
		c.pendingModels = slices.Clone(c.pendingModels)
		for i := range c.pendingModels {
			c.pendingModels[i].Protocols = slices.Clone(c.pendingModels[i].Protocols)
		}
	}
	deployments := make([]Deployment, len(c.Deployments))
	copy(deployments, c.Deployments)
	for i := range deployments {
		deployments[i].InputModalities = slices.Clone(deployments[i].InputModalities)
		deployments[i].rateCardID = cloneStrPtr(deployments[i].rateCardID)
		deployments[i].softBudgetMicrodollars = cloneInt64Ptr(deployments[i].softBudgetMicrodollars)
		deployments[i].archivedAt = cloneTimePtr(deployments[i].archivedAt)
		deployments[i].DisabledAt = cloneTimePtr(deployments[i].DisabledAt)
	}
	c.Deployments = deployments
	return c
}

func resolveConnectionProvider(endpoint, configured, defaultName, accountID string) string {
	if id, _ := provider.IdentifyEndpoint(endpoint); id != "" {
		return id
	}
	if _, registered := provider.Lookup(configured); !registered && connectionProviderPattern.MatchString(configured) {
		return configured
	}
	slug := connectionProviderSeparators.ReplaceAllString(strings.ToLower(defaultName), "-")
	slug = strings.Trim(slug[:min(len(slug), 32)], "-")
	if _, registered := provider.Lookup(slug); registered {
		slug = "custom-" + slug
		slug = strings.TrimRight(slug[:min(len(slug), 32)], "-")
	}
	if _, registered := provider.Lookup(slug); !registered && connectionProviderPattern.MatchString(slug) {
		return slug
	}
	// Accounts without an ASCII slug get a stable identifier without exposing the account ID itself.
	digest := sha256.Sum256([]byte(accountID))
	return fmt.Sprintf("acct-%x", digest[:12])
}

// loadedProvider is the provider of a stored account, whose row can be older
// than the registry.
func loadedProvider(endpoint, saved, name, accountID string) string {
	if _, registered := provider.Lookup(saved); !registered {
		name = ""
	}
	return resolveConnectionProvider(endpoint, saved, name, accountID)
}

func (g *Gateway) listConnections() []Connection {
	conns, _ := g.routingSnapshot()
	return conns
}

// Read the route state and its account and model timestamps under the same
// lock. A ledger scan can take long enough for routing to change again.
func (g *Gateway) routingSnapshot() ([]Connection, []Channel) {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	result := make([]Connection, len(g.channels.connections))
	for i, conn := range g.channels.connections {
		result[i] = conn.clone()
	}
	return result, g.channels.rows
}

func (g *Gateway) configRepo() access.ConfigRepository {
	if g == nil || g.Access == nil {
		return nil
	}
	return g.Access.ConfigRepo()
}

func encodeFeatureProbeBlobs(history map[string][]savedFeatureProbe) (map[string]json.RawMessage, error) {
	if len(history) == 0 {
		return nil, nil
	}
	out := make(map[string]json.RawMessage, len(history))
	for depID, probes := range history {
		if len(probes) == 0 {
			continue
		}
		raw, err := json.Marshal(probes)
		if err != nil {
			return nil, err
		}
		out[depID] = raw
	}
	return out, nil
}

func loadFeatureProbesRepo(ctx context.Context, repo access.ConfigRepository, later laterValues) (map[string][]savedFeatureProbe, error) {
	blobs, err := repo.LoadFeatureProbeBlobs(ctx)
	if err != nil || len(blobs) == 0 {
		return nil, err
	}
	history := make(map[string][]savedFeatureProbe, len(blobs))
	for depID, raw := range blobs {
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			return nil, err
		}
		probes := make([]savedFeatureProbe, 0, len(entries))
		for _, entry := range entries {
			var p savedFeatureProbe
			err := json.Unmarshal(entry, &p)
			if value := p.laterValue(); value != "" {
				later.add(depID, "feature_probes", value)
				p = savedFeatureProbe{later: entry}
			} else if err != nil {
				return nil, err
			}
			probes = append(probes, p)
		}
		history[depID] = probes
	}
	return history, nil
}

func syncFeatureProbesRepo(ctx context.Context, repo access.ConfigRepository, history map[string][]savedFeatureProbe) error {
	blobs, err := encodeFeatureProbeBlobs(history)
	if err != nil {
		return err
	}
	return repo.SyncFeatureProbeBlobs(ctx, blobs)
}

// A path override is relative to the origin, never a second origin or an
// encoded path. Without an override the operator's full base is preserved.
func (c Connection) channel(d Deployment) (Channel, error) {
	base := c.BaseURL
	if path := d.BasePath; path != "" {
		if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") || strings.ContainsAny(path, "\\%?#") ||
			strings.Contains(path+"/", "/../") || strings.Contains(path+"/", "/./") ||
			strings.ContainsFunc(path, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return Channel{}, badRequestHint("Set base_path to an origin-relative path beginning with /.")
		}
		u, err := url.Parse(base)
		if err != nil {
			return Channel{}, badRequestHint("Enter a valid base_url.")
		}
		u.Path, u.RawPath = path, ""
		base = u.String()
	}
	weight := 0
	if d.weight > 1 || c.weight > 1 {
		weight = d.weight
		if weight <= 0 {
			weight = c.weight
		}
	}
	dCard, accountPrice := parseRateCard(d.rateCardID), parseRateCard(c.defaultPrice())
	ownPrice := dCard.HasOwnTokenPrice()
	rc := dCard
	if rc == nil && d.OfficialPrice == nil {
		rc = accountPrice
	}
	return Channel{
		plan: c.subscriptionPlan(), accountName: c.Name,
		sealedSecret:     c.sealedSecret,
		secretMaskedHint: c.secretMaskedHint,
		secretKeyVersion: c.secretKeyVersion,
		secretUpdatedAt:  cloneTimePtr(c.secretUpdatedAt),
		weight:           weight,
		providerID:       derefStr(c.ProviderID),
		billingPolicy:    c.billingPolicy(),
		listed:           c.listedModels(),
		accountPrice:     accountPrice,
		ownPrice:         ownPrice,
		priceOpen:        d.priceOpen,
		OfficialPrice:    d.OfficialPrice,
		ConnectionID:     c.ID, ID: d.ID, Name: d.Name, Protocol: d.Protocol, BaseURL: base,
		CredentialEnv: c.CredentialEnv, Proxy: c.Proxy, PublicModel: d.PublicModel, UpstreamModel: d.UpstreamModel, BaseModel: strings.TrimSpace(d.BaseModel),
		offWithSupplier: d.offWithSupplier, Priority: d.Priority, Weight: weight, RateCard: rc,
		InputModalities: d.InputModalities, Enabled: d.Enabled, DisabledAt: cloneTimePtr(d.DisabledAt), everEnabled: d.EverEnabled || d.Enabled, Revision: d.Revision,
	}, nil
}

func deploymentFromChannel(c Channel) Deployment {
	return Deployment{OfficialPrice: c.OfficialPrice, priceOpen: c.priceOpen, ID: c.ID, Name: c.Name, Protocol: c.Protocol, PublicModel: c.PublicModel, UpstreamModel: c.UpstreamModel, BaseModel: strings.TrimSpace(c.BaseModel),
		Priority: c.Priority, Weight: c.Weight, RateCard: c.RateCard, InputModalities: slices.Clone(c.InputModalities), Enabled: c.Enabled, DisabledAt: cloneTimePtr(c.DisabledAt), EverEnabled: c.Enabled, Revision: c.Revision}
}

func singleConnection(id string, rev uint64, c Channel) Connection {
	return Connection{
		sealedSecret:     c.sealedSecret,
		secretMaskedHint: c.secretMaskedHint,
		secretKeyVersion: c.secretKeyVersion,
		secretUpdatedAt:  cloneTimePtr(c.secretUpdatedAt),
		weight:           c.weight,
		ID:               id, Name: c.Name, BaseURL: c.BaseURL, CredentialEnv: c.CredentialEnv, Proxy: c.Proxy,
		Weight: c.Weight, RateCard: c.RateCard,
		Revision: rev, Deployments: []Deployment{deploymentFromChannel(c)},
	}
}

func projectChannels(connections []Connection, proxies map[string]savedProxy) ([]Channel, error) {
	var rows []Channel
	for _, c := range connections {
		for _, d := range c.Deployments {
			if d.archivedAt != nil {
				continue
			}
			row, err := c.channel(d)
			if err != nil {
				return nil, err
			}
			proxy := proxies[row.Proxy]
			row.proxyURL, row.proxyLabel = proxy.url, proxy.Name
			rows = append(rows, row)
		}
	}
	sortChannels(rows)
	return rows, nil
}

func (g *Gateway) loadChannelsFromRepo(ctx context.Context, repo access.ConfigRepository) ([]Connection, map[string][]savedFeatureProbe, map[string]savedProxy, error) {
	chRecs, err := repo.ListChannels(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	proxyRecs, err := repo.ListProxies(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	later := laterValues{}
	history, err := loadFeatureProbesRepo(ctx, repo, later)
	if err != nil {
		return nil, nil, nil, err
	}

	var proxies map[string]savedProxy
	if len(proxyRecs) > 0 {
		proxies = make(map[string]savedProxy, len(proxyRecs))
		for _, pr := range proxyRecs {
			proxies[pr.ID] = savedProxy{
				proxySpec: proxySpec{Name: pr.Name, Scheme: pr.Scheme, Address: pr.Address},
				Revision:  pr.Revision,
				Secret:    pr.SealedSecret,
				createdAt: pr.CreatedAt,
			}
		}
		if err := loadProxies(proxies); err != nil {
			return nil, nil, nil, err
		}
	}

	conns := make([]Connection, 0, len(chRecs))
	for _, rec := range chRecs {
		conns = append(conns, persistedConnection(rec, later))
	}
	g.channels.logLater(later)
	return conns, history, proxies, nil
}

func persistedConnection(rec access.ChannelRecord, later laterValues) Connection {
	deps := make([]Deployment, 0, len(rec.Deployments))
	for _, d := range rec.Deployments {
		inputs, laterInputs := readInputs(d.InputModalities)
		for _, kind := range laterInputs {
			later.add(d.ID, "input_modalities", kind)
		}
		var official *pricing.OfficialLink
		if d.OfficialList != "" && !parseRateCard(d.RateCardID).HasOwnTokenPrice() { // an earlier version can have set an own price since
			official = &pricing.OfficialLink{List: d.OfficialList, Model: d.OfficialModel}
		}
		var disabledAt *time.Time
		if !d.Enabled {
			disabledAt = cloneTimePtr(d.DisabledAt)
		}
		deps = append(deps, Deployment{
			OfficialPrice:          official,
			priceOpen:              d.PriceOpen,
			rateCardID:             cloneStrPtr(d.RateCardID),
			weight:                 d.Weight,
			softBudgetMicrodollars: cloneInt64Ptr(d.SoftBudgetMicrodollars),
			archivedAt:             cloneTimePtr(d.ArchivedAt),
			createdAt:              d.CreatedAt,
			offWithSupplier:        d.OffWithSupplier,
			ID:                     d.ID,
			Name:                   d.Name,
			Protocol:               d.Protocol,
			PublicModel:            d.PublicModel,
			UpstreamModel:          d.UpstreamModel,
			BaseModel:              d.BaseModel,
			Priority:               d.Priority,
			InputModalities:        inputs,
			laterInputs:            laterInputs,
			Enabled:                d.Enabled,
			EverEnabled:            d.EverEnabled || d.Enabled,
			DisabledAt:             disabledAt,
			Revision:               d.Revision,
			BasePath:               d.BasePath,
		})
	}
	syncState := decodeSyncState(rec.SyncStateJSON)
	var syncStateRaw *string
	if syncState == nil && rec.SyncStateJSON != nil {
		syncStateRaw = cloneStrPtr(rec.SyncStateJSON)
	}
	c := Connection{
		disabledSince:          maps.Clone(rec.DisabledSince),
		sealedSecret:           derefStr(rec.SealedSecret),
		secretMaskedHint:       derefStr(rec.SecretMaskedHint),
		secretKeyVersion:       derefStr(rec.SecretKeyVersion),
		secretUpdatedAt:        cloneTimePtr(rec.SecretUpdatedAt),
		rateCardID:             cloneStrPtr(rec.RateCardID),
		weight:                 rec.Weight,
		softBudgetMicrodollars: cloneInt64Ptr(rec.SoftBudgetMicrodollars),
		archivedAt:             cloneTimePtr(rec.ArchivedAt),
		createdAt:              rec.CreatedAt,
		ID:                     rec.ID,
		ProviderID:             strPtrOrNil(rec.ProviderID),
		Name:                   rec.Name,
		Icon:                   cloneStrPtr(rec.Icon),
		BaseURL:                rec.BaseURL,
		CredentialEnv:          rec.CredentialEnv,
		Proxy:                  rec.Proxy,
		Revision:               rec.Revision,
		Deployments:            deps,
		DefaultGroups:          slices.Clone(rec.DefaultGroups),
		AutoSync:               rec.AutoSync,
		SyncState:              syncState,
		syncStateRaw:           syncStateRaw,
		BillingMode:            rec.BillingMode,
		CostFactorBPS:          cloneInt64Ptr(rec.CostFactorBPS),
		PreferredCurrency:      rec.PreferredCurrency,
	}
	if rec.OfficialCurrency != "" {
		c.OfficialPricing = &pricing.OfficialTerms{Currency: rec.OfficialCurrency, RateMicros: rec.OfficialRateMicros}
	}
	c.notePlan()
	return c
}

// subscriptionNotice is what an approver acknowledges. A changed text needs a
// new acknowledgment on the next approval.
const subscriptionNotice = "Forwarding this subscription through an API, sharing it, or using it for unattended automation may violate your provider agreement and lead to restrictions, suspension or a ban. Check that your plan permits the intended use. Confirm your agreement covers the organization, current and future model users and the displayed purposes. The provider must stop at the limit without extra charges. Acknowledging this notice grants no additional rights."

func subscriptionNoticeSHA256() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(subscriptionNotice)))
}

func (c Connection) onSubscription() bool {
	return c.billingPolicy().Mode == pricing.BillingSubscriptionQuota
}

// subscriptionPlan names what an approval of this account is given for.
func (c Connection) subscriptionPlan() access.SubscriptionPlan {
	plan := access.SubscriptionPlan{Provider: derefStr(c.ProviderID), BaseURL: c.BaseURL, CreatedAt: c.createdAt,
		Credential: access.CredentialRef(c.CredentialEnv, c.secretUpdatedAt)}
	if definition, ok := provider.Lookup(plan.Provider); ok {
		for _, region := range definition.Regions {
			for _, endpoint := range region.Endpoints {
				if region.DefaultBillingMode == string(pricing.BillingSubscriptionQuota) && endpoint == strings.TrimRight(c.BaseURL, "/") {
					plan.Name = region.Name
				}
			}
		}
	}
	return plan
}

// subscriptionTermsURL links the terms that are known. Other plans get none
// rather than a guessed address.
func subscriptionTermsURL(plan access.SubscriptionPlan) string {
	_, url := planRestriction(plan)
	return url
}

func (g *Gateway) subscriptionConsent(id string, plan access.SubscriptionPlan) (access.SubscriptionConsent, error) {
	repo := g.configRepo()
	if repo == nil {
		return access.SubscriptionConsent{State: access.SubscriptionNone, Plan: plan}, nil
	}
	return access.ReadSubscriptionConsent(context.Background(), repo, id, plan)
}

func unreadableConsent(id string, err error) error {
	if err == nil {
		return nil
	}
	slog.Warn("subscription consent cannot be read; refusing the account", "connection_id", id, "err", err)
	return fmt.Errorf("%w: subscription consent: %w", access.ErrStoreUnreadable, err)
}

// checkSubscription decides right before sending. Another replica may have
// changed the account since this one loaded it, so with a shared database the
// stored account and its approval decide, and they must be about the plan and
// credential that this replica is going to use.
func (g *Gateway) checkSubscription(p *access.Principal, ch Channel, asked string, c *candidate) error {
	slot, _ := g.lookupSlot(asked)
	previous := priorTargets(slot, ch.PublicModel)
	if slot.Revision != c.slotRevision {
		// A fallback edit can leave an ordinary in-flight chain intact.
		// Never cross a subscription in either version of the chain.
		plan := c.slotPlan
		if plan == nil || plan.slot.PrimaryModel != slot.PrimaryModel {
			return routeChangedError{"fixed name changed"}
		}
		previous = append([]string{slot.PrimaryModel}, plan.slot.FallbackModels...)
		previous = append(previous, slot.FallbackModels...)
		if hasSubscriptionTarget(plan.channels, previous) || hasSubscriptionTarget(g.channels.snapshot(), previous) {
			return routeChangedError{"subscription chain changed"}
		}
	}
	stored, shared, err := access.ReadStoredAccount(context.Background(), g.configRepo(), ch.ConnectionID, ch.ID, asked, previous)
	if err != nil {
		return unreadableConsent(ch.ConnectionID, err)
	}
	var consent access.SubscriptionConsent
	subscription := ch.billingPolicy.Mode == pricing.BillingSubscriptionQuota
	if !shared {
		if meteredStandby(g.channels.snapshot(), ch, previous) {
			return routeChangedError{"subscription priority changed"}
		}
		if !subscription {
			allowed, err := g.subscriptionGate(p, asked)(ch)
			if err == nil && !allowed {
				return access.ErrNotEntitled
			}
			return err
		}
		if restrictedEndpoint(ch) {
			return access.ErrNotEntitled
		}
		consent, err = g.subscriptionConsent(ch.ConnectionID, ch.plan)
	} else {
		if stored == nil {
			return routeChangedError{"removed"}
		}
		stored.Plan.Provider = loadedProvider(stored.Plan.BaseURL, stored.Plan.Provider, stored.Name, ch.ConnectionID)
		if (stored.Subscription || subscription) && !stored.Plan.SameAs(ch.plan) {
			return routeChangedError{"account changed"}
		}
		if restricted, _ := endpointPolicy(stored.Plan.BaseURL, ch.billingPolicy.Mode); restricted != "" || restrictedEndpoint(ch) {
			return access.ErrNotEntitled
		}
		// A fixed name can be reassigned from a metered primary to a
		// subscription on another account without editing this paid one.
		if stored.DeploymentRevision != int64(ch.Revision) || stored.SlotRevision != slot.Revision {
			return routeChangedError{"model route changed"}
		}
		if !stored.Subscription {
			if stored.Free != (ch.billingPolicy.Mode == pricing.BillingFreePool) {
				return routeChangedError{"billing mode changed"}
			}
			if meteredRoute(ch) && stored.MeteredStandby {
				return routeChangedError{"subscription priority changed"}
			}
			if subscription {
				return routeChangedError{"billing mode changed"}
			}
			if !meteredRoute(ch) {
				return nil
			}
			direct, alias, err := stored.SpendingBoundaries(ch.PublicModel, asked)
			if err != nil {
				return g.fundingReadError(ch.ConnectionID, err)
			}
			if ok, err := g.paidEntryWith(ch, asked, direct, alias, stored, true); err != nil {
				return err
			} else if !ok {
				return routeChangedError{"subscription-only name"}
			}
			return nil
		}
		consent, err = stored.Consent(ch.ConnectionID)
	}
	if err != nil {
		return unreadableConsent(ch.ConnectionID, err)
	}
	if !g.approvedEntry(consent, p, ch, asked) {
		return access.ErrNotEntitled
	}
	// With no consent this is still a refusal. Only after approval does
	// the old replica need to refresh its reservation and pricing mode.
	if !subscription {
		return routeChangedError{"billing mode changed"}
	}
	// Freeze evidence from this very decision. Neither the initial candidate
	// list nor a fresh lookup at settlement may describe the actual sender.
	target := subscriptionRouteFor(ch, consent)
	if c.planRoute.history != "" && c.planRoute.history != target.history {
		return routeChangedError{"subscription context changed"}
	}
	stops, _, err := g.readSubscriptionStops(context.Background())
	if err != nil {
		return unreadableConsent(ch.ConnectionID, err)
	}
	if stops.blocked(ch.PublicModel, ch.ConnectionID, consent) || g.capacityReader(context.Background()).capacity(consent, ch.UpstreamModel).blocked {
		return access.ErrNotEntitled
	}
	c.planRoute = target
	c.funding = ch.approvedFunding(consent, g.agreements != nil)
	return nil
}

// subscriptionGate applies the same source policy for a caller: listing, routing
// and, with one writer, the check before each attempt use it. Metered and free accounts pass. A
// decision that cannot be read is an error, not a refusal (INV-03).
func (g *Gateway) subscriptionGate(p *access.Principal, asked string) func(Channel) (bool, error) {
	return g.subscriptionGateFor(p, asked, nil)
}

func (g *Gateway) subscriptionGateFor(p *access.Principal, asked string, approved map[string]subscriptionRoute) func(Channel) (bool, error) {
	type read struct {
		consent access.SubscriptionConsent
		err     error
	}
	type boundaryRead struct {
		boundary access.SpendingBoundary
		err      error
	}
	known := map[string]read{}
	boundaries := map[string]boundaryRead{}
	limits := g.capacityReader(context.Background())
	var stops *subscriptionStops
	return func(c Channel) (bool, error) {
		if restrictedEndpoint(c) {
			return false, nil
		}
		if c.billingPolicy.Mode != pricing.BillingSubscriptionQuota {
			if !meteredRoute(c) {
				return true, nil
			}
			var toFetch []string
			if _, ok := boundaries[c.PublicModel]; !ok {
				toFetch = append(toFetch, c.PublicModel)
			}
			checkAlias := asked != "" && asked != c.PublicModel
			if checkAlias {
				if _, ok := boundaries[asked]; !ok {
					toFetch = append(toFetch, asked)
				}
			}
			if len(toFetch) > 0 {
				repo := g.configRepo()
				loaded, err := access.ReadSpendingBoundaries(context.Background(), repo, toFetch...)
				if err != nil && len(toFetch) > 1 {
					// Isolate per-target errors so a corrupt sibling model cannot poison asked.
					for _, name := range toFetch {
						b, singleErr := access.ReadSpendingBoundary(context.Background(), repo, name)
						boundaries[name] = boundaryRead{boundary: b, err: singleErr}
					}
				} else {
					for _, name := range toFetch {
						boundaries[name] = boundaryRead{boundary: loaded[name], err: err}
					}
				}
			}
			direct := boundaries[c.PublicModel]
			if direct.err != nil {
				return false, g.fundingReadError(c.ConnectionID, direct.err)
			}
			var alias boundaryRead
			if checkAlias {
				alias = boundaries[asked]
				if alias.err != nil {
					return false, g.fundingReadError(c.ConnectionID, alias.err)
				}
			}
			return g.paidEntryWith(c, asked, direct.boundary, alias.boundary, nil, false)
		}
		r, ok := known[c.ConnectionID]
		if !ok {
			r.consent, r.err = g.subscriptionConsent(c.ConnectionID, c.plan)
			r.err = unreadableConsent(c.ConnectionID, r.err)
			known[c.ConnectionID] = r
		}
		if r.err != nil {
			return false, r.err
		}
		if stops == nil {
			s, _, err := g.readSubscriptionStops(context.Background())
			if err != nil {
				return false, unreadableConsent(c.ConnectionID, err)
			}
			stops = &s
		}
		ok = !stops.blocked(c.PublicModel, c.ConnectionID, r.consent) && g.approvedEntry(r.consent, p, c, asked)
		if ok {
			room := limits.capacity(r.consent, c.UpstreamModel)
			if room.blocked {
				return false, nil
			}
			if approved != nil {
				policy := subscriptionRouteFor(c, r.consent)
				policy.capacity = room
				approved[c.ID] = policy
			}
		}
		return ok, nil
	}
}

// currentCallers lists the people and service accounts that are not disabled.
func (g *Gateway) currentCallers(ctx context.Context, serviceOwners map[string]string) (out []*access.Principal, err error) {
	people, err := g.Access.PeopleNames(ctx)
	if err != nil {
		return nil, err
	}
	for _, person := range people {
		p, err := g.Access.PrincipalFor(person.User)
		if errors.Is(err, access.ErrUnauthenticated) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	services, err := g.Access.ServiceAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range services {
		if !a.Disabled {
			if serviceOwners != nil {
				serviceOwners[a.ID] = a.Owner
			}
			out = append(out, &access.Principal{User: a.ID, Name: a.Name, Groups: a.Groups, Kind: access.PrincipalKindService})
		}
	}
	return out, nil
}

var subscriptionConsentActions = map[string]string{"approve": access.SubscriptionApproved, "revoke": access.SubscriptionRevoked}

// subscriptionDecision is one approval or withdrawal sent by an administrator.
type subscriptionDecision struct {
	OperationID     string `json:"operation_id,omitempty"`
	Preview         string `json:"preview,omitempty"`
	Action          string `json:"action"`
	Revision        int64  `json:"revision"`
	Automation      bool   `json:"automation"`
	Authorized      bool   `json:"provider_authorized"`
	HardStop        bool   `json:"stops_at_limit"`
	AcknowledgeRisk bool   `json:"acknowledge_risk"`
	NoticeSHA256    string `json:"notice_sha256"`
}

// Audit the reviewed usage conditions without a duplicate directory of users.
func auditSubscription(before, after access.SubscriptionConsent) access.AuditChanges {
	var out access.AuditChanges
	out.Add("", "revision", strconv.FormatInt(before.Revision, 10), strconv.FormatInt(after.Revision, 10))
	// What this decision was made about, even when it repeats the one before.
	out.Add("", "provider", "", after.Plan.Provider)
	out.Add("Plan", "name", "", after.Plan.Name)
	out.Add("Risk notice SHA-256", "note", "", after.NoticeSHA256)
	out.Add("Terms", "address", "", after.TermsURL)
	out.Add("Agreement", "note", before.AgreementRef, after.AgreementRef)
	if ref := after.Plugin; ref != nil {
		// The request stores the approval revision at dispatch. Preserve its
		// exact installation even after the live catalog and consent change.
		out.Add("Provider plugin", "name", "", ref.ID)
		out.Add("Provider plugin", "version", "", ref.Version)
		out.Add("Provider plugin", "origin", "", ref.Origin)
		out.Add("Provider plugin", "package", "", ref.Digest)
		out.Add("Provider plugin activation", "revision", "", strconv.FormatInt(ref.Activation, 10))
	}
	out.Add("", "status", before.State, after.State)
	out.Add("Service accounts", "status", strconv.FormatBool(before.Automation), strconv.FormatBool(after.Automation))
	out.Add("Subscription only", "note", strings.Join(before.ProtectedNames, ", "), strings.Join(after.ProtectedNames, ", "))
	return out
}

// decideSubscription approves or withdraws the distribution of one account.
func (g *Gateway) decideSubscription(ctx context.Context, id string, revision uint64, in subscriptionDecision, actor auditActorContext) (Connection, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	index := connectionIndex(g.channels.connections, id)
	if index < 0 {
		return Connection{}, channelNotFound
	}
	c := g.channels.connections[index]
	repo := g.configRepo()
	state := subscriptionConsentActions[in.Action]
	switch {
	case c.Revision != revision:
		return Connection{}, fmt.Errorf("%w: connection revision changed, reload before saving", channelConflict)
	case !c.onSubscription():
		return Connection{}, badRequestHint("Only subscription_quota accounts have a distribution approval.")
	case in.Revision < 0 || in.OperationID != "" && !access.ValidOperationID(in.OperationID):
		return Connection{}, errBadRequest
	case state == "":
		return Connection{}, badRequestHint("Set subscription_consent.action to approve or revoke.")
	case repo == nil:
		return Connection{}, badRequestHint("Configure a database before approving a subscription.")
	}
	plan := c.subscriptionPlan()
	previous, err := g.subscriptionConsent(id, plan)
	if err != nil {
		return Connection{}, fmt.Errorf("%w: subscription consent: %w", access.ErrStoreUnreadable, err)
	}
	next := access.SubscriptionConsent{OperationID: in.OperationID, State: state, Revision: in.Revision, Plan: plan, Automation: in.Automation, Authorized: in.Authorized, HardStop: in.HardStop}
	now := g.clockUTC()
	if state == access.SubscriptionApproved {
		if !in.AcknowledgeRisk || in.NoticeSHA256 != subscriptionNoticeSHA256() {
			return Connection{}, badRequestHint("Read the current risk notice and send acknowledge_risk: true with its notice_sha256.")
		}
		if !in.Authorized || !in.HardStop || in.Preview == "" {
			return Connection{}, badRequestHint("Review model access, confirm organizational API use and verify that the provider stops before additional charges.")
		}
		if restricted, _ := planRestriction(plan); restricted != "" {
			return Connection{}, badRequestHint("This plan restricts gateway distribution. Check the provider terms.")
		}
		review, err := g.reviewSubscription(ctx, c, previous, &next, g.channels.rows)
		if err != nil {
			return Connection{}, err
		}
		if review.Preview != in.Preview {
			return Connection{}, fmt.Errorf("%w: subscription eligibility changed, review again", channelConflict)
		}
		if !review.CanApprove || review.Automation != in.Automation {
			return Connection{}, badRequestHint("Check model access and whether the provider permits service accounts.")
		}
		next.NoticeSHA256, next.ApprovedBy, next.ApprovedAt = in.NoticeSHA256, actor.actor, &now
	}
	// Withdrawal ends access but does not turn a plugin account into a direct account.
	if state == access.SubscriptionRevoked && previous.Plan.CreatedAt.Equal(plan.CreatedAt) {
		next.Plugin = previous.Plugin
	}
	if state == access.SubscriptionRevoked && previous.Plan.SameAs(plan) {
		next.Scope = previous.Scope
		next.PlanFee = previous.PlanFee
		next.Attribution = previous.Attribution
		next.AgreementRef = previous.AgreementRef
		next.ProtectedNames = previous.ProtectedNames
	}
	recorded := next
	recorded.Revision++
	if state == access.SubscriptionRevoked { // the record names what the withdrawn approval was given on
		recorded.NoticeSHA256, recorded.TermsURL = previous.NoticeSHA256, previous.TermsURL
	}
	ev := access.AuditEvent{
		RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod, Action: "connection.update",
		Summary: fmt.Sprintf("subscription %s for %s (revision=%d, provider=%s, plan=%s, notice_sha256=%s, terms_url=%s, model permissions, automation=%t, provider_authorized=%t, stops_at_limit=%t)",
			in.Action, id, recorded.Revision, plan.Provider, plan.Name, recorded.NoticeSHA256, recorded.TermsURL, recorded.Automation, recorded.Authorized, recorded.HardStop), CreatedAt: now,
	}
	err = access.WriteSubscriptionConsent(ctx, repo, id, revision, next, withAuditChanges(ev, c.Name, auditSubscription(previous, recorded)))
	if errors.Is(err, access.ErrQuotaSettingsConflict) {
		return Connection{}, fmt.Errorf("%w: subscription approval changed, reload before saving", channelConflict)
	}
	return c.clone(), err
}

// LoadChannels loads channels, deployments, proxies, and feature probes from the attached database store.
func (g *Gateway) requiresPersistentDatabase() bool {
	return g.Cfg != nil && strings.TrimSpace(g.Cfg.Database) != ""
}

func (g *Gateway) LoadChannels() error {
	repo := g.configRepo()
	if repo == nil {
		if g.requiresPersistentDatabase() {
			return errors.New("database store is closed")
		}
		return nil
	}
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	g.slots.mu.Lock()
	defer g.slots.mu.Unlock()

	conns, history, proxies, err := g.loadChannelsFromRepo(context.Background(), repo)
	if err != nil {
		return err
	}

	seen := map[string]bool{}
	for i := range conns {
		c := &conns[i]
		if c.DefaultGroups == nil {
			c.DefaultGroups = []string{}
		}
		if _, err := connectionFields(c.ID, c.Name, c.BaseURL, c.CredentialEnv, c.Proxy); err != nil {
			return fmt.Errorf("invalid connection %q: %w", c.ID, err)
		}
		if c.Icon != nil {
			if err := validateConnectionIcon(*c.Icon); err != nil {
				return fmt.Errorf("invalid icon for connection %q: %w", c.ID, err)
			}
			if *c.Icon == "" {
				c.Icon = nil
			}
		}
		if c.Revision == 0 || c.Deployments == nil || seen[c.ID] {
			return fmt.Errorf("invalid revision, missing deployments or duplicate connection %q", c.ID)
		}
		seen[c.ID] = true
	}
	for i := range conns {
		c := &conns[i]
		id := loadedProvider(c.BaseURL, derefStr(c.ProviderID), c.Name, c.ID)
		if id != derefStr(c.ProviderID) {
			c.ProviderID = &id
		}
	}
	rows, err := projectChannels(conns, proxies)
	if err != nil {
		return err
	}
	clear(seen)
	qualifiedWarnings := map[string]bool{}
	for _, row := range rows {
		qualifiedErr := g.validateQualifiedName(row.providerID, row.PublicModel)
		if err := g.validateChannel(row); err != nil {
			if !errors.Is(err, errChannelModelConflict) || qualifiedErr == nil {
				return fmt.Errorf("invalid channel state for %q: %w", row.ID, err)
			}
		}
		if qualifiedErr != nil {
			qualified := row.providerID + "/" + row.PublicModel
			if !qualifiedWarnings[qualified] {
				slog.Warn("provider-qualified model collision on load", "managed_model", "managed/"+row.PublicModel, "static_model", qualified)
				qualifiedWarnings[qualified] = true
			}
		}
		if row.Revision == 0 || seen[row.ID] {
			return fmt.Errorf("invalid revision or duplicate deployment %q", row.ID)
		}
		seen[row.ID] = true
		if row.sealedSecret != "" {
			if prob := row.configurationProblem(); prob != "" && prob != "missing_proxy" {
				slog.Warn("channel credential unavailable on load", "connection_id", row.ConnectionID, "channel_id", row.ID, "reason", prob)
			}
		}
	}
	for _, c := range conns {
		for _, d := range c.Deployments {
			if d.archivedAt == nil {
				continue
			}
			if seen[d.ID] {
				return fmt.Errorf("duplicate removed deployment %q", d.ID)
			}
			seen[d.ID] = true // its test history stays valid
		}
	}
	if err := validateFeatureProbeHistory(history, seen); err != nil {
		return fmt.Errorf("invalid feature probe history in database: %w", err)
	}
	if err := g.loadModelSlots(rows); err != nil {
		return err
	}
	if g.channels.loadGeneration == 0 {
		if err := g.Access.RetireOrphanedModels(context.Background()); err != nil {
			return err
		}
	}
	g.channels.connections, g.channels.rows, g.channels.probeHistory = conns, rows, history
	g.setProxiesLocked(proxies)
	g.channels.loadGeneration++
	return nil
}

func (g *Gateway) commitRoutingWithAudit(conns []Connection, proxies map[string]savedProxy, auditEv *access.AuditEvent) error {
	return g.commitRoutingRename(conns, proxies, auditEv, nil)
}

// commitRoutingRename also moves what belongs to a model's name. prepare runs
// with the fixed model names locked and returns the rename to store.
func (g *Gateway) commitRoutingRename(conns []Connection, proxies map[string]savedProxy, auditEv *access.AuditEvent, prepare func() (access.ModelRename, error)) error {
	if g.PublicDemo != nil {
		curModels := 0
		for _, conn := range g.channels.connections {
			curModels += len(conn.Deployments)
		}
		nextModels := 0
		for _, conn := range conns {
			nextModels += len(conn.Deployments)
		}
		if len(conns) > publicDemoMaxProviders && len(conns) > len(g.channels.connections) {
			return badRequestHint("The public demo allows at most 10 providers.")
		}
		if nextModels > publicDemoMaxModels && nextModels > curModels {
			return badRequestHint("The public demo allows at most 40 models.")
		}
	}
	// A new account gets its creation time before its routes take it.
	now := g.clockUTC()
	trackDisabledSets(g.channels.connections, conns, now)
	for i := range conns {
		if conns[i].createdAt.IsZero() {
			// A new account created off starts at the same instant as
			// its initial routes, even if validation crossed a clock tick.
			conns[i].createdAt = now
			if at, ok := conns[i].disabledSince[""]; ok {
				conns[i].createdAt = at
			}
		}
	}
	rows, err := projectChannels(conns, proxies)
	if err != nil {
		return err
	}
	if err := g.validateQualifiedNames(rows, g.channels.rows); err != nil {
		return err
	}
	g.slots.mu.Lock()
	defer g.slots.mu.Unlock()
	for _, row := range rows {
		for _, name := range []string{row.PublicModel, row.providerID + "/" + row.PublicModel} {
			if _, found := g.lookupSlot(name); found {
				return fmt.Errorf("%w: model %q conflicts with a model slot", channelConflict, name)
			}
		}
	}
	var rename *access.ModelRename
	if prepare != nil {
		r, err := prepare()
		if err != nil {
			return err
		}
		rename = &r
	}
	if repo := g.configRepo(); repo != nil {
		expected := &access.RoutingRevisions{
			Accounts:  make(map[string]uint64, len(g.channels.connections)),
			SyncState: make(map[string]*string, len(g.channels.connections)),
			Proxies:   make(map[string]uint64, len(g.channels.proxies)),
		}
		for _, c := range g.channels.connections {
			expected.Accounts[c.ID] = c.Revision
			expected.SyncState[c.ID] = c.storedSyncState()
		}
		for id, p := range g.channels.proxies {
			expected.Proxies[id] = p.Revision
		}
		switch err := commitRenameRepo(context.Background(), repo, expected, conns, g.channels.probeHistory, proxies, auditEv, rename, now); {
		case errors.Is(err, access.ErrRoutingChanged):
			return fmt.Errorf("%w: provider settings changed, reload before saving", channelConflict)
		case errors.Is(err, access.ErrSubscriptionDraftName):
			return fmt.Errorf("%w: subscription draft needs an independent model name", channelConflict)
		case errors.Is(err, access.ErrSubscriptionActive):
			return badRequestHint("Revoke the subscription distribution of this account before changing its billing mode, address or provider.")
		case err != nil:
			return err
		}
	} else if g.requiresPersistentDatabase() {
		return errors.New("database store is closed")
	} else if auditEv != nil && g.Access != nil && g.Access.Store() != nil {
		if _, err := g.Access.InsertAuditEvent(context.Background(), *auditEv); err != nil {
			return err
		}
	}
	for i := range conns {
		conns[i].prepareSubscription = false
		conns[i].presetReceipt = nil
		conns[i].syncStateRaw = nil
	}
	g.channels.connections, g.channels.rows = conns, rows
	g.setProxiesLocked(proxies)
	if rename != nil && len(rename.Slots) > 0 {
		slots := g.slotList()
		for _, changed := range rename.Slots {
			if i, found := slotIndex(slots, changed.Name); found {
				changed.Revision++
				slots[i] = changed
			}
		}
		g.slots.rows.Store(&slots)
	}
	return nil
}

func commitRoutingRepo(ctx context.Context, repo access.ConfigRepository, conns []Connection, history map[string][]savedFeatureProbe, proxies map[string]savedProxy, auditEv *access.AuditEvent) error {
	var now time.Time
	if auditEv != nil && !auditEv.CreatedAt.IsZero() {
		now = auditEv.CreatedAt.UTC()
	}
	return commitRenameRepo(ctx, repo, nil, conns, history, proxies, auditEv, nil, now)
}

func commitRenameRepo(ctx context.Context, repo access.ConfigRepository, expected *access.RoutingRevisions, conns []Connection, history map[string][]savedFeatureProbe, proxies map[string]savedProxy, auditEv *access.AuditEvent, rename *access.ModelRename, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	proxyRecs := make([]access.ProxyRecord, 0, len(proxies))
	for id, p := range proxies {
		created := p.createdAt
		if created.IsZero() {
			created = now
		}
		proxyRecs = append(proxyRecs, access.ProxyRecord{
			ID:           id,
			Name:         p.Name,
			Scheme:       p.Scheme,
			Address:      p.Address,
			SealedSecret: p.Secret,
			Revision:     p.Revision,
			CreatedAt:    created,
			UpdatedAt:    now,
		})
	}
	chRecs := make([]access.ChannelRecord, 0, len(conns))
	for i := range conns {
		c := &conns[i]
		if c.createdAt.IsZero() {
			c.createdAt = now
		}
		weight := c.weight
		if weight == 0 {
			weight = 1
		}
		rec := access.ChannelRecord{
			DisabledSince:          maps.Clone(c.disabledSince),
			PrepareSubscription:    c.prepareSubscription,
			ID:                     c.ID,
			ProviderID:             derefStr(c.ProviderID),
			Name:                   c.Name,
			Icon:                   cloneStrPtr(c.Icon),
			BaseURL:                c.BaseURL,
			CredentialEnv:          c.CredentialEnv,
			SealedSecret:           strPtrOrNil(c.sealedSecret),
			SecretMaskedHint:       strPtrOrNil(c.secretMaskedHint),
			SecretKeyVersion:       strPtrOrNil(c.secretKeyVersion),
			SecretUpdatedAt:        cloneTimePtr(c.secretUpdatedAt),
			Proxy:                  c.Proxy,
			RateCardID:             cloneStrPtr(c.rateCardID),
			Weight:                 weight,
			SoftBudgetMicrodollars: cloneInt64Ptr(c.softBudgetMicrodollars),
			Revision:               c.Revision,
			ArchivedAt:             cloneTimePtr(c.archivedAt),
			CreatedAt:              c.createdAt,
			UpdatedAt:              now,
			Deployments:            make([]access.DeploymentRecord, 0, len(c.Deployments)),
			DefaultGroups:          slices.Clone(c.DefaultGroups),
			AutoSync:               c.AutoSync,
			SyncStateJSON:          encodeSyncState(c.SyncState),
			BillingMode:            c.BillingMode,
			CostFactorBPS:          cloneInt64Ptr(c.CostFactorBPS),
			PreferredCurrency:      c.PreferredCurrency,
		}
		if terms := c.OfficialPricing; terms != nil {
			rec.OfficialCurrency, rec.OfficialRateMicros = terms.Currency, terms.RateMicros
		}
		if c.SyncState != nil {
			snapshot := *c.SyncState
			snapshot.raw = rec.SyncStateJSON
			c.SyncState = &snapshot
		}
		for j := range c.Deployments {
			d := &c.Deployments[j]
			if d.createdAt.IsZero() {
				d.createdAt = c.createdAt
			}
			dWeight := d.weight
			if dWeight == 0 {
				dWeight = 1
			}
			official := cmp.Or(d.OfficialPrice, &pricing.OfficialLink{})
			var disabledAt *time.Time
			if !d.Enabled {
				disabledAt = cloneTimePtr(d.DisabledAt)
			}
			rec.Deployments = append(rec.Deployments, access.DeploymentRecord{
				OfficialList:           official.List,
				OfficialModel:          official.Model,
				PriceOpen:              d.priceOpen,
				ID:                     d.ID,
				ChannelID:              c.ID,
				Name:                   d.Name,
				Protocol:               d.Protocol,
				PublicModel:            d.PublicModel,
				UpstreamModel:          d.UpstreamModel,
				BaseModel:              strings.TrimSpace(d.BaseModel),
				BasePath:               d.BasePath,
				Priority:               d.Priority,
				Weight:                 dWeight,
				InputModalities:        d.storedInputs(),
				RateCardID:             cloneStrPtr(d.rateCardID),
				SoftBudgetMicrodollars: cloneInt64Ptr(d.softBudgetMicrodollars),
				Enabled:                d.Enabled,
				EverEnabled:            d.EverEnabled || d.Enabled,
				OffWithSupplier:        d.offWithSupplier && !d.Enabled,
				DisabledAt:             disabledAt,
				Revision:               d.Revision,
				ArchivedAt:             cloneTimePtr(d.archivedAt),
				CreatedAt:              d.createdAt,
				UpdatedAt:              now,
			})
		}
		if c.presetReceipt != nil {
			rec.PresetDraft = &access.SubscriptionConsent{State: access.SubscriptionNone, Plugin: c.presetReceipt, Plan: c.subscriptionPlan()}
		}
		chRecs = append(chRecs, rec)
	}
	probeBlobs, err := encodeFeatureProbeBlobs(history)
	if err != nil {
		return err
	}
	if rename != nil {
		return repo.CommitModelRename(ctx, expected, chRecs, probeBlobs, proxyRecs, *rename, *auditEv)
	}
	return repo.CommitRouting(ctx, expected, chRecs, probeBlobs, proxyRecs, auditEv)
}

func nextRevision(current uint64) (uint64, error) {
	if current == math.MaxUint64 {
		return current, fmt.Errorf("%w: revision limit reached", channelConflict)
	}
	return current + 1, nil
}

func connectionIndex(conns []Connection, id string) int {
	return slices.IndexFunc(conns, func(c Connection) bool { return c.ID == id })
}

func validateUpstreamAPIKey(raw string) error {
	if strings.TrimSpace(raw) == "" || len(raw) > 4096 {
		return badRequestHint("Api_key must be a non-empty printable secret of at most 4096 bytes.")
	}
	allowStructuredWS := provider.IsAWSIAMCredential(raw) || provider.IsServiceAccountJSON(raw)
	if strings.ContainsFunc(raw, func(r rune) bool {
		if allowStructuredWS && (r == '\n' || r == '\r' || r == '\t') {
			return false
		}
		return unicode.IsControl(r)
	}) {
		return badRequestHint("Api_key must be a non-empty printable secret of at most 4096 bytes.")
	}
	return nil
}

func sameEndpointOrigin(rawA, rawB string) bool {
	scopeA, errA := seal.OriginScope(seal.KindChannel, "origin", rawA)
	scopeB, errB := seal.OriginScope(seal.KindChannel, "origin", rawB)
	return errA == nil && errB == nil && bytes.Equal(scopeA, scopeB)
}

func sealConnectionSecret(connID, baseURL, apiKey string) (seal.SealedCredential, error) {
	kr, err := seal.NewKeyringFromEnv()
	if errors.Is(err, seal.ErrUnavailable) {
		return seal.SealedCredential{}, badRequestHint("Configure credential encryption before saving an API key.")
	}
	if err != nil {
		return seal.SealedCredential{}, err
	}
	cred, err := kr.SealOriginSecret(seal.KindChannel, connID, baseURL, []byte(apiKey))
	if err != nil {
		return seal.SealedCredential{}, badRequestCause("Check the connection endpoint and credential encryption, then re-enter the API key.", err)
	}
	return cred, nil
}

func (g *Gateway) applyConnectionSecret(c *Connection, previous Connection, upd secretUpdate, create bool) (string, error) {
	if upd.rotateKey && upd.reseal {
		return "", badRequestHint("Choose either rotate_key or reseal.")
	}
	if upd.rotateKey {
		if create {
			return "", badRequestHint("Cannot rotate a key during creation.")
		}
		if upd.apiKey == nil || *upd.apiKey == "" {
			return "", badRequestHint("Api_key is required when rotating.")
		}
	}
	if upd.reseal {
		if create {
			return "", badRequestHint("Cannot reseal during creation.")
		}
		if upd.apiKey != nil {
			return "", badRequestHint("Do not supply api_key when resealing.")
		}
		if previous.sealedSecret == "" {
			return "", badRequestHint("Connection has no sealed credential to reseal.")
		}
		if !sameEndpointOrigin(previous.BaseURL, c.BaseURL) {
			return "", badRequestHint("Enter api_key again when changing the upstream origin.")
		}
		kr, err := seal.NewKeyringFromEnv()
		if errors.Is(err, seal.ErrUnavailable) {
			return "", badRequestHint("Configure credential encryption before resealing.")
		}
		if err != nil {
			return "", err
		}
		cred, _, err := kr.ResealOriginSecret(seal.KindChannel, c.ID, c.BaseURL, previous.sealedSecret)
		if err != nil {
			if errors.Is(err, seal.ErrScopeMismatch) {
				return "", badRequestHint("Credential origin mismatch; enter api_key again.")
			}
			return "", badRequestHint("Restore the previous sealing key or enter api_key again.")
		}
		c.sealedSecret = cred.Envelope
		c.secretKeyVersion = cred.KeyVersion
		if cred.MaskedHint != "" {
			c.secretMaskedHint = cred.MaskedHint
		} else {
			c.secretMaskedHint = previous.secretMaskedHint
		}
		// The key is the same, so an approval given for it stays.
		c.secretUpdatedAt = cloneTimePtr(previous.secretUpdatedAt)
		return "secret.reseal", nil
	}
	if upd.apiKey != nil {
		if *upd.apiKey == "" {
			c.sealedSecret = ""
			c.secretMaskedHint = ""
			c.secretKeyVersion = ""
			c.secretUpdatedAt = nil
			if previous.sealedSecret != "" {
				return "secret.clear", nil
			}
			return "", nil
		}
		if g.configRepo() == nil {
			return "", badRequestHint("Configure SQLite state store before saving upstream API keys.")
		}
		if err := validateUpstreamAPIKey(*upd.apiKey); err != nil {
			return "", err
		}
		if provider.IsServiceAccountJSON(*upd.apiKey) && !provider.AcceptsServiceAccount(derefStr(c.ProviderID), c.BaseURL) {
			return "", badRequestHint("Use a service account key only with the official project address of its provider.")
		}
		if provider.IsAWSIAMCredential(*upd.apiKey) && !provider.AcceptsIAMCredential(derefStr(c.ProviderID), c.BaseURL) {
			return "", badRequestHint("Use an IAM credential only with an official regional address of its provider.")
		}
		cred, err := sealConnectionSecret(c.ID, c.BaseURL, *upd.apiKey)
		if err != nil {
			return "", err
		}
		c.sealedSecret = cred.Envelope
		c.secretMaskedHint = cred.MaskedHint
		c.secretKeyVersion = cred.KeyVersion
		c.secretUpdatedAt = &cred.UpdatedAt
		if previous.sealedSecret != "" || upd.rotateKey {
			return "secret.rotate", nil
		}
		return "secret.set", nil
	}
	if !create && previous.sealedSecret != "" {
		if !sameEndpointOrigin(previous.BaseURL, c.BaseURL) {
			return "", badRequestHint("Enter api_key again or clear it when changing the upstream origin.")
		}
		c.sealedSecret = previous.sealedSecret
		c.secretMaskedHint = previous.secretMaskedHint
		c.secretKeyVersion = previous.secretKeyVersion
		c.secretUpdatedAt = cloneTimePtr(previous.secretUpdatedAt)
	}
	return "", nil
}

func (g *Gateway) saveConnection(input Connection, create bool) (Connection, error) {
	return g.saveConnectionWithSecretAndAudit(input, create, secretUpdate{}, g.defaultAuditActor())
}

// draftConnection returns the account that a write would store, before its secret and
// its routes: the settings are checked, and what the write left out stays as it was.
// A preview of its prices uses it too, so that both see the same account.
func draftConnection(input, previous Connection, exists bool) (Connection, error) {
	c := input.clone()
	c.BaseURL = provider.SanitizeEndpointBaseURL(c.BaseURL)
	if _, err := connectionFields(c.ID, c.Name, c.BaseURL, c.CredentialEnv, c.Proxy); err != nil {
		return Connection{}, badRequestCause("Check the connection ID, name, endpoint, and proxy settings.", err)
	}
	if err := provider.CheckCredentialOrigin(c.CredentialEnv, c.BaseURL); err != nil {
		return Connection{}, badRequestCause("Use an endpoint that matches the configured credential.", err)
	}
	if exists {
		c.createdAt = previous.createdAt
		c.rateCardID = cloneStrPtr(previous.rateCardID)
		c.weight = previous.weight
		c.softBudgetMicrodollars = cloneInt64Ptr(previous.softBudgetMicrodollars)
		c.archivedAt = cloneTimePtr(previous.archivedAt)
		if c.omitted.mode {
			c.BillingMode = previous.BillingMode
		}
		if c.omitted.factor {
			c.CostFactorBPS = cloneInt64Ptr(previous.CostFactorBPS)
		}
		if c.omitted.currency {
			c.PreferredCurrency = previous.PreferredCurrency
		}
		if c.omitted.official {
			c.OfficialPricing = cloneTerms(previous.OfficialPricing)
		}
	}
	omitted := c.omitted
	c.omitted = omittedBilling{} // it describes this write, not the account
	configured := derefStr(previous.ProviderID)
	if c.ProviderID != nil {
		configured = *c.ProviderID
		if !connectionProviderPattern.MatchString(configured) {
			return Connection{}, badRequestHint("Use 2 to 32 lowercase letters, digits, or hyphens for the provider ID.")
		}
	}
	id := resolveConnectionProvider(c.BaseURL, configured, c.Name, c.ID)
	if c.ProviderID != nil && configured != id {
		if _, registered := provider.Lookup(id); registered {
			return Connection{}, badRequestHint("Set provider to the registered ID for this endpoint.")
		}
		return Connection{}, badRequestHint("Set provider to a custom ID that does not match a registered provider.")
	}
	c.ProviderID = &id
	c.BillingMode = strings.TrimSpace(c.BillingMode)
	if !pricing.ValidBillingMode(c.BillingMode) {
		return Connection{}, badRequestHint("Set billing_mode to paygo, subscription_quota, or free_pool.")
	}
	if c.CostFactorBPS != nil && (*c.CostFactorBPS < 0 || *c.CostFactorBPS > pricing.MaxCostFactorBPS) {
		return Connection{}, badRequestHint("Set cost_factor_bps between 0 and 1000000 (10000 = 1.00x).")
	}
	c.PreferredCurrency = strings.ToUpper(strings.TrimSpace(c.PreferredCurrency))
	if c.PreferredCurrency != "" && !pricing.ValidCurrency(c.PreferredCurrency) {
		return Connection{}, badRequestHint("Set preferred_currency to a three-letter code such as USD or CNY.")
	}
	if c.Weight < 0 {
		return Connection{}, badRequestHint("Weight must be positive.")
	}
	if c.Weight > 0 {
		c.weight = c.Weight
	}
	if rateCardID, err := applyRateCard(c.rateCardID, c.RateCard, c.ClearRateCard); err != nil {
		return Connection{}, err
	} else {
		c.rateCardID, c.ClearRateCard = rateCardID, false
	}
	if err := c.checkOfficialPricing(omitted); err != nil {
		return Connection{}, err
	}
	c.SyncState = previous.SyncState.clone()
	c.notePlan()
	return c, nil
}

func (g *Gateway) saveConnectionWithSecretAndAudit(input Connection, create bool, upd secretUpdate, actor auditActorContext) (Connection, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	conns := slices.Clone(g.channels.connections)
	index := connectionIndex(conns, input.ID)
	switch {
	case create && (index >= 0 || input.Revision != 0):
		return input, fmt.Errorf("%w: duplicate connection or revision supplied on creation", channelConflict)
	case !create && index < 0:
		return input, channelNotFound
	case !create && conns[index].Revision != input.Revision:
		return input, fmt.Errorf("%w: connection revision changed, reload before saving", channelConflict)
	}
	var previous Connection
	if index >= 0 {
		previous = conns[index]
	}
	c, err := draftConnection(input, previous, index >= 0)
	if err != nil {
		return input, err
	}
	if c.Proxy != previous.Proxy && model.IsManagedProxy(c.Proxy) && g.channels.proxies[c.Proxy].Revision == 0 {
		return input, badRequestHint("Select a saved proxy.")
	}
	// Updates from an older client omit the icon. An explicit empty string
	// restores automatic artwork without touching any deployment revisions.
	if c.Icon == nil {
		c.Icon = cloneStrPtr(previous.Icon)
	} else if *c.Icon == "" {
		c.Icon = nil
	} else if err := validateConnectionIcon(*c.Icon); err != nil {
		return input, badRequestCause("Choose a supported connection icon.", err)
	}
	c.DefaultGroups = normalizeConnectionGroups(c.DefaultGroups)
	if err := g.validateConnectionGroups(c.DefaultGroups); err != nil {
		return input, err
	}
	secAction, err := g.applyConnectionSecret(&c, previous, upd, create)
	if err != nil {
		return input, err
	}
	if create {
		if !c.autoSyncSet {
			c.AutoSync = c.sealedSecret != "" || c.CredentialEnv != ""
		}
	} else if !c.autoSyncSet {
		c.AutoSync = previous.AutoSync
	}
	if create && len(c.pendingModels) > 0 {
		extra, err := g.expandNativeDeployments(c, c.pendingModels)
		if err != nil {
			return input, err
		}
		c.Deployments = append(c.Deployments, extra...)
		c.pendingModels = nil
	}
	if err := g.prepareDeployments(&c, previous); err != nil {
		return input, err
	}
	if c.Revision, err = nextRevision(previous.Revision); err != nil {
		return input, err
	}
	if c.preset != nil && (!create || !c.prepareSubscription || !c.onSubscription() || !g.stagePreset(&c)) {
		return input, badRequestHint("Check the installed plugin, subscription endpoint and selected protocol.")
	}
	if create {
		conns = append(conns, c)
	} else {
		conns[index] = c
	}

	ev := buildConnectionAuditEvent(actor, c, previous, create, secAction)
	if err := g.commitRoutingWithAudit(conns, g.channels.proxies, &ev); err != nil {
		return input, err
	}
	if create && c.presetReceipt != nil {
		saved := conns[len(conns)-1].clone()
		if canAutoSync(saved) {
			g.queueConnectionSync(saved.ID)
		}
		return saved, nil
	}
	saved := c.clone()
	if canAutoSync(saved) {
		g.queueConnectionSync(saved.ID)
	}
	return saved, nil
}

func (g *Gateway) rotateOrResealConnection(id string, revision uint64, upd secretUpdate, actor auditActorContext) (Connection, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	conns := slices.Clone(g.channels.connections)
	index := connectionIndex(conns, id)
	if index < 0 {
		return Connection{}, channelNotFound
	}
	previous := conns[index]
	if previous.Revision != revision {
		return Connection{}, fmt.Errorf("%w: connection revision changed, reload before saving", channelConflict)
	}
	c := previous.clone()
	secAction, err := g.applyConnectionSecret(&c, previous, upd, false)
	if err != nil {
		return Connection{}, err
	}
	if err := g.prepareDeployments(&c, previous); err != nil {
		return Connection{}, err
	}
	if c.Revision, err = nextRevision(previous.Revision); err != nil {
		return Connection{}, err
	}
	conns[index] = c
	ev := buildConnectionAuditEvent(actor, c, previous, false, secAction)
	if err := g.commitRoutingWithAudit(conns, g.channels.proxies, &ev); err != nil {
		return Connection{}, err
	}
	saved := c.clone()
	if upd.rotateKey && canAutoSync(saved) {
		g.queueConnectionSync(saved.ID)
	}
	return saved, nil
}

func deploymentsEqual(a, b Deployment) bool {
	return a.ID == b.ID &&
		a.Name == b.Name &&
		a.Protocol == b.Protocol &&
		a.PublicModel == b.PublicModel &&
		a.UpstreamModel == b.UpstreamModel &&
		strings.TrimSpace(a.BaseModel) == strings.TrimSpace(b.BaseModel) &&
		a.Priority == b.Priority &&
		effectiveWeight(a.weight) == effectiveWeight(b.weight) &&
		derefStr(a.rateCardID) == derefStr(b.rateCardID) &&
		a.OfficialPrice.Same(b.OfficialPrice) &&
		slices.Equal(a.InputModalities, b.InputModalities) &&
		a.Enabled == b.Enabled &&
		a.Revision == b.Revision &&
		a.BasePath == b.BasePath
}

var errOfficialPriceWrite = badRequestHint("Choose an official price with PUT /admin/api/suppliers.")

// supplierOfficialPrice 返回同一账号下同一公开模型与供应商模型的存活路由共同使用的官方价链接；
// 若不存在路由或各路由未一致指向同一官方价，则返回 nil。
func (c Connection) supplierOfficialPrice(publicModel, upstreamModel string) *pricing.OfficialLink {
	var link *pricing.OfficialLink
	for _, d := range c.Deployments {
		if d.archivedAt != nil || d.PublicModel != publicModel || d.UpstreamModel != upstreamModel {
			continue
		}
		if d.OfficialPrice == nil {
			return nil
		}
		if link == nil {
			v := *d.OfficialPrice
			link = &v
		} else if !d.OfficialPrice.Same(link) {
			return nil
		}
	}
	return link
}

// keepOfficialPrice carries the chosen official price over from the saved route,
// or from the existing routes of the same supplier for a new route. A write that
// names another price is refused: only supplierSettings checks a new choice.
func (d *Deployment) keepOfficialPrice(saved Deployment, inherited *pricing.OfficialLink) error {
	want := saved.OfficialPrice
	if saved.ID == "" {
		want = inherited
	}
	if d.OfficialPrice != nil && !d.OfficialPrice.Same(want) {
		return errOfficialPriceWrite
	}
	d.OfficialPrice, d.priceOpen = nil, false
	if saved.ID != "" {
		if d.UpstreamModel == saved.UpstreamModel {
			d.OfficialPrice, d.priceOpen = saved.OfficialPrice, saved.priceOpen
		}
		return nil
	}
	if inherited != nil {
		v := *inherited
		d.OfficialPrice = &v
	}
	return nil
}

func (g *Gateway) prepareDeployments(c *Connection, previous Connection) error {
	return g.prepareDeploymentsWithProxies(c, previous, g.channels.proxies)
}

// stampDisabledAt records when a route became off and clears the time when it
// is on. A route that stays off keeps its saved time, including an unknown one.
func stampDisabledAt(d *Deployment, prior *Deployment, now time.Time) {
	switch {
	case d.Enabled:
		d.DisabledAt = nil
	case prior != nil && !prior.Enabled:
		d.DisabledAt = cloneTimePtr(prior.DisabledAt)
	default:
		at := now.UTC()
		d.DisabledAt = &at
	}
}

func (g *Gateway) prepareDeploymentsWithProxies(c *Connection, previous Connection, proxies map[string]savedProxy) error {
	now := g.clockUTC()
	old := make(map[string]Deployment, len(previous.Deployments))
	var removed []Deployment
	for _, d := range previous.Deployments {
		if d.archivedAt != nil {
			removed = append(removed, d)
			continue
		}
		old[d.ID] = d
	}
	occupied := make(map[string]bool, len(g.channels.rows))
	for _, conn := range g.channels.connections {
		if conn.ID == c.ID {
			continue
		}
		for _, d := range conn.Deployments {
			occupied[d.ID] = true
		}
	}
	// Callers never see a removed route. Carry it over as it was saved.
	c.Deployments = slices.DeleteFunc(c.Deployments, func(d Deployment) bool {
		return slices.ContainsFunc(removed, func(r Deployment) bool { return r.ID == d.ID })
	})
	defer func() { c.Deployments = append(c.Deployments, removed...) }()
	for i := range c.Deployments {
		d := &c.Deployments[i]
		if occupied[d.ID] {
			return fmt.Errorf("%w: deployment ID %q already exists", channelConflict, d.ID)
		}
		occupied[d.ID] = true
		prior, exists := old[d.ID]
		if d.Revision != prior.Revision {
			return fmt.Errorf("%w: revision changed for deployment %q, reload before saving", channelConflict, d.ID)
		}
		if !exists && d.Enabled {
			return badRequestHint("Save a new model route as disabled before enabling it.")
		}
		if exists {
			d.createdAt = prior.createdAt
			d.weight = prior.weight
			d.rateCardID = cloneStrPtr(prior.rateCardID)
			d.softBudgetMicrodollars = cloneInt64Ptr(prior.softBudgetMicrodollars)
			d.archivedAt = cloneTimePtr(prior.archivedAt)
			d.offWithSupplier = prior.offWithSupplier && !d.Enabled
			d.laterInputs = prior.laterInputs
			d.EverEnabled = prior.EverEnabled || d.Enabled
			stampDisabledAt(d, &prior, now)
		} else {
			d.EverEnabled = d.Enabled
			stampDisabledAt(d, nil, now)
		}
		d.BaseModel = strings.TrimSpace(d.BaseModel)
		var peer *pricing.OfficialLink
		if !exists {
			peer = previous.supplierOfficialPrice(d.PublicModel, d.UpstreamModel)
		}
		if err := d.keepOfficialPrice(prior, peer); err != nil {
			return err
		}
		if d.Weight < 0 {
			return badRequestHint("Set a positive weight for each model route.")
		}
		if d.Weight > 0 {
			d.weight = d.Weight
		}
		if rateCardID, err := applyRateCard(d.rateCardID, d.RateCard, d.ClearRateCard); err != nil {
			return err
		} else {
			d.rateCardID, d.ClearRateCard = rateCardID, false
			if d.RateCard != nil && parseRateCard(rateCardID).HasOwnTokenPrice() {
				d.OfficialPrice = nil
			}
		}
		row, err := c.channel(*d)
		if err != nil {
			return err
		}
		delete(old, d.ID)
		if exists && deploymentsEqual(prior, *d) && c.CredentialEnv == previous.CredentialEnv && c.Proxy == previous.Proxy && c.sealedSecret == previous.sealedSecret {
			oldRow, err := previous.channel(prior)
			if err != nil {
				return err
			}
			if row.BaseURL == oldRow.BaseURL {
				continue
			}
		}
		if err := g.validateChannelWriteWithProxies(row, proxies); err != nil {
			return err
		}
		if err := g.validatePublicName(row.PublicModel, prior.PublicModel); err != nil {
			return err
		}
		if d.Revision, err = nextRevision(prior.Revision); err != nil {
			return err
		}
	}
	if len(old) != 0 {
		return badRequestHint("Include every existing deployment; disable a deployment to stop routing it.")
	}
	return nil
}

// Legacy edits which change a shared transport split off just that deployment.
func (g *Gateway) saveChannel(c Channel, create bool) (Channel, error) {
	return g.saveChannelWithSecretAndAudit(c, create, secretUpdate{}, g.defaultAuditActor())
}

func (g *Gateway) saveChannelWithSecretAndAudit(c Channel, create bool, upd secretUpdate, actor auditActorContext) (Channel, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	conns := slices.Clone(g.channels.connections)
	var existing Channel
	for _, row := range g.channels.rows {
		if row.ID == c.ID {
			existing = row
			break
		}
	}
	// A removed route keeps its ID, because past requests refer to it.
	reused := existing.ID == "" && slices.ContainsFunc(conns, func(conn Connection) bool {
		return slices.ContainsFunc(conn.Deployments, func(d Deployment) bool { return d.ID == c.ID })
	})
	// The legacy API reports malformed payloads before duplicate IDs or stale
	// revisions. Existing channel editors rely on these field validation errors.
	c.providerID = resolveConnectionProvider(c.BaseURL, existing.providerID, c.Name, c.ID)
	if err := g.validateQualifiedNames([]Channel{c}, g.channels.rows); err != nil {
		return c, err
	}
	if err := g.validateChannel(c); err != nil {
		return c, badRequestCause("Check the model name, protocol, and connection settings.", err)
	}
	if err := provider.CheckCredentialOrigin(c.CredentialEnv, c.BaseURL); err != nil {
		return c, badRequestCause("Use an endpoint that matches the configured credential.", err)
	}
	switch {
	case create && c.OfficialPrice != nil:
		return c, errOfficialPriceWrite
	case create && (existing.ID != "" || reused || c.Revision != 0):
		return c, fmt.Errorf("%w: duplicate channel or revision supplied on creation", channelConflict)
	case !create && existing.ID == "":
		return c, channelNotFound
	case !create && c.Revision != existing.Revision:
		return c, fmt.Errorf("%w: revision changed, reload before saving", channelConflict)
	}
	if c.Proxy != existing.Proxy && model.IsManagedProxy(c.Proxy) && g.channels.proxies[c.Proxy].Revision == 0 {
		return c, badRequestHint("Select a saved proxy.")
	}
	if err := g.validatePublicName(c.PublicModel, existing.PublicModel); err != nil {
		return c, err
	}
	var err error
	if c.Revision, err = nextRevision(c.Revision); err != nil {
		return c, err
	}
	now := g.clockUTC()

	detach, sameAddress, cleared := false, false, false
	var splitRoute Deployment
	var inheritedIcon, inheritedPrice *string
	var prior routePriorState
	var splitFrom Connection // the shared account that a detached route leaves
	var previousProvider string
	var secAction string
	var auditTarget Connection

	if !create {
		ci := connectionIndex(conns, existing.ConnectionID)
		conn := conns[ci].clone()
		previousProvider = derefStr(conn.ProviderID)
		di := slices.IndexFunc(conn.Deployments, func(d Deployment) bool { return d.ID == c.ID })
		prevDep := conn.Deployments[di]
		d := deploymentFromChannel(c)
		d.BasePath = prevDep.BasePath
		if err := d.keepOfficialPrice(prevDep, nil); err != nil {
			return c, err
		}
		d.rateCardID = cloneStrPtr(prevDep.rateCardID)
		d.weight = prevDep.weight
		if c.Weight < 0 {
			return c, badRequestHint("Weight must be positive.")
		}
		if c.Weight > 0 {
			d.weight = c.Weight
		}
		cleared = c.ClearRateCard
		prior = captureRoutePrior(conn.defaultPrice(), prevDep)
		prior.droppedOfficial = prevDep.OfficialPrice != nil && d.OfficialPrice == nil
		if rateCardID, err := applyRateCard(d.rateCardID, c.RateCard, c.ClearRateCard); err != nil {
			return c, err
		} else {
			var encodedNewCard *pricing.RateCard
			if c.RateCard != nil {
				encodedNewCard = parseRateCard(rateCardID)
			}
			if err := clearSingleRouteDefault(&conn, 1, cleared, false, encodedNewCard, []routePriorState{prior}); err != nil {
				return c, err
			}
			d.rateCardID, c.ClearRateCard = rateCardID, false
			if encodedNewCard.HasOwnTokenPrice() {
				d.OfficialPrice = nil
			}
			c.OfficialPrice, c.priceOpen = d.OfficialPrice, d.priceOpen
		}
		d.softBudgetMicrodollars = cloneInt64Ptr(conn.Deployments[di].softBudgetMicrodollars)
		d.archivedAt = cloneTimePtr(conn.Deployments[di].archivedAt)
		d.createdAt = conn.Deployments[di].createdAt
		d.offWithSupplier = conn.Deployments[di].offWithSupplier && !d.Enabled
		d.laterInputs = conn.Deployments[di].laterInputs
		d.EverEnabled = prevDep.EverEnabled || d.Enabled
		stampDisabledAt(&d, &prevDep, now)
		c.DisabledAt = cloneTimePtr(d.DisabledAt)

		endpointChanged := c.BaseURL != existing.BaseURL
		secretChanged := upd.apiKey != nil
		detach = conn.liveRoutes() > 1 && (endpointChanged || c.CredentialEnv != existing.CredentialEnv || c.Proxy != existing.Proxy || secretChanged)
		if detach {
			if upd.reseal {
				return c, badRequestHint("Reseal the shared connection directly instead of detaching a deployment.")
			}
			if existing.sealedSecret != "" && upd.apiKey == nil {
				return c, badRequestHint("Enter api_key again or clear it when isolating a deployment to a new connection.")
			}
			if sameAddress = !endpointChanged; endpointChanged {
				d.BasePath = "" // the new address is complete
			}
			splitFrom, splitRoute = conn.clone(), d
			splitFrom.weight = cmp.Or(d.weight, conn.weight)
			inheritedIcon = cloneStrPtr(conn.Icon)
			if inheritedPrice = d.rateCardID; inheritedPrice == nil && !cleared && d.OfficialPrice == nil {
				inheritedPrice = cloneStrPtr(conn.defaultPrice()) // the account default this route was billed at
			}
			conn.Deployments = slices.Delete(conn.Deployments, di, di+1)
			conn.releaseUnrouted()
		} else {
			prevConn := conn.clone()
			if endpointChanged {
				conn.BaseURL, d.BasePath = c.BaseURL, ""
				// Another address starts as pay-as-you-go, as for a route split off:
				// a plan that does not cover it would count its costs as zero.
				conn.BillingMode, conn.CostFactorBPS, conn.PreferredCurrency, conn.OfficialPricing = "", nil, "", nil
			}
			id := resolveConnectionProvider(conn.BaseURL, previousProvider, conn.Name, conn.ID)
			conn.ProviderID = &id
			conn.CredentialEnv, conn.Proxy = c.CredentialEnv, c.Proxy
			secAction, err = g.applyConnectionSecret(&conn, prevConn, upd, false)
			if err != nil {
				return c, err
			}
			c.sealedSecret = conn.sealedSecret
			c.secretMaskedHint = conn.secretMaskedHint
			c.secretKeyVersion = conn.secretKeyVersion
			c.secretUpdatedAt = cloneTimePtr(conn.secretUpdatedAt)
			conn.Deployments[di] = d
			auditTarget = conn
		}
		if conn.Revision, err = nextRevision(conn.Revision); err != nil {
			return c, err
		}
		conns[ci] = conn
		c.ConnectionID = conn.ID
	}
	attached := false
	if create && upd.apiKey == nil && !upd.rotateKey && !upd.reseal {
		for ci := range conns {
			if conns[ci].BaseURL != c.BaseURL || conns[ci].CredentialEnv != c.CredentialEnv || conns[ci].Proxy != c.Proxy {
				continue
			}
			conn := conns[ci].clone()
			d := deploymentFromChannel(c)
			stampDisabledAt(&d, nil, now)
			c.DisabledAt = cloneTimePtr(d.DisabledAt)
			if c.Weight < 0 {
				return c, badRequestHint("Weight must be positive.")
			}
			if c.Weight > 0 {
				d.weight = c.Weight
			}
			if rateCardID, err := applyRateCard(d.rateCardID, c.RateCard, c.ClearRateCard); err != nil {
				return c, err
			} else {
				d.rateCardID, c.ClearRateCard = rateCardID, false
			}
			if !parseRateCard(d.rateCardID).HasOwnTokenPrice() {
				d.OfficialPrice = conn.supplierOfficialPrice(d.PublicModel, d.UpstreamModel)
				c.OfficialPrice = d.OfficialPrice
			}
			c.sealedSecret = conn.sealedSecret
			c.secretMaskedHint = conn.secretMaskedHint
			c.secretKeyVersion = conn.secretKeyVersion
			c.secretUpdatedAt = cloneTimePtr(conn.secretUpdatedAt)
			conn.Deployments = append(conn.Deployments, d)
			if conn.Revision, err = nextRevision(conn.Revision); err != nil {
				return c, err
			}
			conns[ci] = conn
			c.ConnectionID = conn.ID
			auditTarget = conn
			attached = true
			break
		}
	}
	if (create || detach) && !attached {
		id := c.ID
		for n := 2; connectionIndex(conns, id) >= 0; n++ {
			suffix := "-" + strconv.Itoa(n)
			id = c.ID[:min(len(c.ID), 64-len(suffix))] + suffix
		}
		conn := singleConnection(id, 1, c)
		if detach {
			conn.Deployments[0] = splitRoute
		} else {
			stampDisabledAt(&conn.Deployments[0], nil, now)
		}
		c.DisabledAt = cloneTimePtr(conn.Deployments[0].DisabledAt)
		if sameAddress {
			conn.continueAs(splitFrom)
		}
		providerID := resolveConnectionProvider(conn.BaseURL, previousProvider, conn.Name, conn.ID)
		conn.ProviderID = &providerID
		if c.Weight < 0 {
			return c, badRequestHint("Weight must be positive.")
		}
		conn.weight = splitFrom.weight
		if c.Weight > 0 {
			conn.weight = c.Weight
		}
		conn.Deployments[0].weight = conn.weight
		// A created route has no saved price. A route split off keeps its own.
		price, err := applyRateCard(inheritedPrice, c.RateCard, false)
		if err != nil {
			return c, err
		}
		c.ClearRateCard = false
		conn.rateCardID, conn.Deployments[0].rateCardID = cloneStrPtr(price), price
		priceCard := parseRateCard(price)
		if detach && !cleared && splitRoute.OfficialPrice == nil && price != nil && !priceCard.HasOwnTokenPrice() && !prior.hasTokens && !prior.hadOfficial && parseRateCard(splitFrom.defaultPrice()).HasOwnTokenPrice() {
			conn.rateCardID = cloneStrPtr(splitFrom.defaultPrice())
		} else if detach && !cleared && (c.RateCard == nil || (c.RateCard.SearchPerCallMicrodollars == nil && prior.hidden && !prior.hasSearch)) {
			if acct := parseRateCard(splitFrom.defaultPrice()); acct != nil && acct.SearchPerCallMicrodollars != nil && conn.OfficialPricing == nil {
				if (splitRoute.OfficialPrice != nil && price == nil) || (price != nil && (priceCard == nil || priceCard.SearchPerCallMicrodollars == nil)) {
					searchCard, ok := searchOnlyRateCard(acct)
					if !ok {
						return c, badRequestHint("This account has a default rate card that conflicts with route overrides; edit the account default first.")
					}
					conn.rateCardID = searchCard
				}
			}
		}
		if price == nil && conn.OfficialPricing != nil {
			conn.rateCardID = cloneStrPtr(splitFrom.rateCardID) // not in use, and not lost either
		}
		conn.Icon = inheritedIcon
		secAction, err = g.applyConnectionSecret(&conn, Connection{}, upd, true)
		if err != nil {
			return c, err
		}
		c.sealedSecret = conn.sealedSecret
		c.secretMaskedHint = conn.secretMaskedHint
		c.secretKeyVersion = conn.secretKeyVersion
		c.secretUpdatedAt = cloneTimePtr(conn.secretUpdatedAt)
		conns = append(conns, conn)
		c.ConnectionID = id
		auditTarget = conn
	}
	if err := g.validateChannelWrite(c); err != nil {
		return c, err
	}

	var before Connection
	if i := connectionIndex(g.channels.connections, existing.ConnectionID); !create && i >= 0 {
		before = g.channels.connections[i]
	}
	ev := buildChannelAuditEvent(actor, c, auditTarget, before, create, secAction)
	if err := g.commitRoutingWithAudit(conns, g.channels.proxies, &ev); err != nil {
		return c, err
	}
	if canAutoSync(auditTarget) {
		g.queueConnectionSync(auditTarget.ID)
	}
	return c, nil
}

func (g *Gateway) rotateOrResealChannel(id string, revision uint64, upd secretUpdate, actor auditActorContext) (Channel, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	conns := slices.Clone(g.channels.connections)
	var existing Channel
	for _, row := range g.channels.rows {
		if row.ID == id {
			existing = row
			break
		}
	}
	if existing.ID == "" {
		return Channel{}, channelNotFound
	}
	if existing.Revision != revision {
		return Channel{}, fmt.Errorf("%w: revision changed, reload before saving", channelConflict)
	}
	ci := connectionIndex(conns, existing.ConnectionID)
	conn := conns[ci].clone()
	prevConn := conn.clone()
	secAction, err := g.applyConnectionSecret(&conn, prevConn, upd, false)
	if err != nil {
		return Channel{}, err
	}
	if err := g.prepareDeployments(&conn, prevConn); err != nil {
		return Channel{}, err
	}
	if conn.Revision, err = nextRevision(prevConn.Revision); err != nil {
		return Channel{}, err
	}
	conns[ci] = conn
	di := slices.IndexFunc(conn.Deployments, func(d Deployment) bool { return d.ID == id })
	updated, err := conn.channel(conn.Deployments[di])
	if err != nil {
		return Channel{}, err
	}
	proxy := g.channels.proxies[updated.Proxy]
	updated.proxyURL, updated.proxyLabel = proxy.url, proxy.Name
	if err := g.validateChannelWrite(updated); err != nil {
		return Channel{}, err
	}
	ev := buildChannelAuditEvent(actor, updated, conn, prevConn, false, secAction)
	if err := g.commitRoutingWithAudit(conns, g.channels.proxies, &ev); err != nil {
		return Channel{}, err
	}
	if upd.rotateKey && canAutoSync(conn) {
		g.queueConnectionSync(conn.ID)
	}
	return updated, nil
}

// ResealAllCredentials re-wraps every sealed channel and proxy credential onto the active primary keyring key atomically.
func (g *Gateway) ResealAllCredentials(ctx context.Context, actor auditActorContext) (int, error) {
	n, _, err := g.resealAllCredentials(ctx, actor)
	return n, err
}

func (g *Gateway) resealAllCredentials(_ context.Context, actor auditActorContext) (int, string, error) {
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		return 0, "", err
	}
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	conns := make([]Connection, len(g.channels.connections))
	for i := range g.channels.connections {
		conns[i] = g.channels.connections[i].clone()
	}
	proxies := maps.Clone(g.channels.proxies)
	now := g.clockUTC()
	resealed := 0
	var targets []string

	for id, p := range proxies {
		if p.Secret == "" {
			continue
		}
		if !kr.NeedsReseal(p.Secret) {
			if p.url == nil {
				auth, err := p.openWith(kr, id)
				if err != nil {
					return 0, "", fmt.Errorf("reseal proxy %q: %w", id, err)
				}
				u, err := p.addressURL()
				if err != nil {
					return 0, "", fmt.Errorf("reseal proxy %q: %w", id, err)
				}
				u.User = url.UserPassword(auth.Username, auth.Password)
				p.url = u
				proxies[id] = p
			}
			continue
		}
		auth, err := p.openWith(kr, id)
		if err != nil {
			return 0, "", fmt.Errorf("reseal proxy %q: %w", id, err)
		}
		raw, err := json.Marshal(auth)
		if err != nil {
			return 0, "", err
		}
		cred, err := kr.SealOriginSecret(seal.KindProxy, id, p.Scheme+"://"+p.Address, raw)
		clear(raw)
		if err != nil {
			return 0, "", fmt.Errorf("reseal proxy %q: %w", id, err)
		}
		if p.url == nil {
			u, err := p.addressURL()
			if err != nil {
				return 0, "", fmt.Errorf("reseal proxy %q: %w", id, err)
			}
			u.User = url.UserPassword(auth.Username, auth.Password)
			p.url = u
		}
		p.Secret = cred.Envelope
		if p.Revision, err = nextRevision(p.Revision); err != nil {
			return 0, "", err
		}
		proxies[id] = p
		resealed++
		targets = append(targets, "proxy:"+id)
	}

	for i := range conns {
		c := &conns[i]
		if c.sealedSecret == "" || !kr.NeedsReseal(c.sealedSecret) {
			continue
		}
		prev := c.clone()
		cred, changed, err := kr.ResealOriginSecret(seal.KindChannel, c.ID, c.BaseURL, c.sealedSecret)
		if err != nil {
			return 0, "", fmt.Errorf("reseal channel %q: %w", c.ID, err)
		}
		if !changed {
			continue
		}
		c.sealedSecret = cred.Envelope
		c.secretKeyVersion = cred.KeyVersion
		if cred.MaskedHint != "" {
			c.secretMaskedHint = cred.MaskedHint
		}
		if err := g.prepareDeploymentsWithProxies(c, prev, proxies); err != nil {
			return 0, "", err
		}
		if c.Revision, err = nextRevision(prev.Revision); err != nil {
			return 0, "", err
		}
		resealed++
		targets = append(targets, "channel:"+c.ID)
	}

	keyVersion := kr.PrimaryVersion()
	if resealed == 0 {
		return 0, keyVersion, nil
	}
	slices.Sort(targets)
	ev := access.AuditEvent{
		RequestID:     actor.requestID,
		Actor:         actor.actor,
		AuthMethod:    actor.authMethod,
		Action:        "vault.keyring.reseal",
		TargetKind:    "vault",
		TargetID:      keyVersion,
		ChangedFields: []string{"sealed_secret", "secret_key_version"},
		Summary:       fmt.Sprintf("resealed %d credential(s) to key_version=%s (%s)", resealed, keyVersion, strings.Join(targets, ",")),
		CreatedAt:     now,
	}
	if err := g.commitRoutingWithAudit(conns, proxies, &ev); err != nil {
		return 0, "", err
	}
	return resealed, keyVersion, nil
}
