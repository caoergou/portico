package gateway

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/seal"
)

// Channel maps a client-facing model name to one upstream deployment.
type Channel struct {
	proxyLabel       string
	proxyURL         *url.URL
	sealedSecret     string
	secretMaskedHint string
	secretKeyVersion string
	secretUpdatedAt  *time.Time
	weight           int
	providerID       string
	billingPolicy    pricing.AccountBillingPolicy
	listed           map[string]listedModel // the account's own model list
	accountPrice     *pricing.RateCard      // the account's price, which a route without its own inherits
	ownPrice         bool                   // RateCard belongs to the route itself
	priceOpen        bool                   // see Deployment.priceOpen
	offWithSupplier  bool                   // see Deployment.offWithSupplier
	everEnabled      bool                   // see Deployment.EverEnabled
	ConnectionID     string                 `json:"-"`
	Proxy            string                 `json:"proxy,omitempty"`
	ID               string                 `json:"id"`
	Name             string                 `json:"name"`
	Protocol         string                 `json:"protocol"`
	BaseURL          string                 `json:"base_url"`
	CredentialEnv    string                 `json:"credential_env,omitempty"`
	PublicModel      string                 `json:"public_model"`
	UpstreamModel    string                 `json:"upstream_model"`
	BaseModel        string                 `json:"base_model,omitempty"`
	Priority         int32                  `json:"priority"`
	Weight           int                    `json:"weight,omitempty"`
	RateCard         *pricing.RateCard      `json:"rate_card,omitempty"`
	ClearRateCard    bool                   `json:"clear_rate_card,omitempty"` // write only
	OfficialPrice    *pricing.OfficialLink  `json:"official_price,omitempty"`  // read only; see supplierSettings
	InputModalities  []string               `json:"input_modalities,omitempty"`
	Enabled          bool                   `json:"enabled"`
	DisabledAt       *time.Time             `json:"disabled_at,omitempty"`
	Revision         uint64                 `json:"revision"`

	plan        access.SubscriptionPlan // of the account, for subscriptionGate
	accountName string
}

var (
	channelID               = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	channelModel            = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	channelEnv              = regexp.MustCompile(`^TOLLARCH_CHANNEL_KEY_[A-Z0-9_]+$`)
	channelConflict         = errors.New("channel conflict")
	channelNotFound         = errors.New("channel not found")
	errChannelModelConflict = errors.New("public_model conflicts with a configured model")
)

func connectionFields(id, name, base, credential, proxy string) (*url.URL, error) {
	switch {
	case !channelID.MatchString(id):
		return nil, errors.New("id must contain 1–64 lowercase letters, digits or dashes, starting with a letter or digit")
	case strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 120 || strings.ContainsFunc(name, unicode.IsControl):
		return nil, errors.New("name must contain 1–120 printable characters")
	case !model.ValidProxyProfile(proxy):
		return nil, errors.New("proxy must be system, direct, or an operator-defined profile name")
	case credential != "" && (len(credential) > 128 || !channelEnv.MatchString(credential)):
		return nil, errors.New("credential_env must name a TOLLARCH_CHANNEL_KEY_* environment variable")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(base, "#") || len(base) > 2048 {
		return nil, errors.New("base_url must be an HTTP(S) URL without credentials, query or fragment")
	}
	if _, err := egress.Check(u.Host); err != nil {
		return nil, err
	}
	return u, nil
}

func (c Channel) validate() error {
	u, err := connectionFields(c.ID, c.Name, c.BaseURL, c.CredentialEnv, c.Proxy)
	if err != nil {
		return err
	}
	switch {
	case !supportsChannelProtocol(c.Protocol):
		return fmt.Errorf("unsupported upstream protocol %q", c.Protocol)
	case !channelModel.MatchString(c.PublicModel):
		return errors.New("public_model must be a bare model identifier of at most 128 characters")
	case c.UpstreamModel == "" || len(c.UpstreamModel) > 256 || strings.ContainsFunc(c.UpstreamModel, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return errors.New("upstream_model must contain 1–256 bytes without whitespace")
	case len(c.BaseModel) > 256 || strings.ContainsFunc(c.BaseModel, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return errors.New("base_model must contain at most 256 bytes without whitespace")
	}
	if inputs := c.InputModalities; inputs != nil {
		if !slices.Contains(inputs, "text") {
			return errors.New("input_modalities must contain text, optionally with image and/or video")
		}
		seen := make(map[string]bool, len(inputs))
		for _, m := range inputs {
			if !slices.Contains(inputKinds, m) || seen[m] {
				return errors.New("input_modalities must contain text, optionally with image and/or video")
			}
			seen[m] = true
		}
	}
	path := strings.TrimRight(u.Path, "/")
	if c.Protocol == "anthropic" && (strings.HasSuffix(path, "/v1") || strings.HasSuffix(path, "/messages")) {
		return errors.New("use the Anthropic base URL before /v1/messages")
	}
	if c.Protocol == "openai-chat" && strings.HasSuffix(path, "/chat/completions") {
		return errors.New("use the OpenAI base URL before /chat/completions")
	}
	if c.Protocol == "openai-responses" && strings.HasSuffix(path, "/responses") {
		return errors.New("use the OpenAI base URL before /responses")
	}
	if c.Protocol == "gemini" && (strings.HasSuffix(path, "/models") || strings.Contains(path, "/models/") || strings.HasSuffix(path, "/openai") || strings.Contains(path, "/openai/") || strings.Contains(path, ":generateContent") || strings.Contains(path, ":streamGenerateContent") || strings.Contains(path, ":countTokens")) {
		return errors.New("use the Google Gemini base URL ending at the API version (for example, /v1beta)")
	}
	return nil
}

func (c Channel) effectiveCatalogModel() string { return factsModel(c.UpstreamModel, c.BaseModel) }

// factsModel names the model whose facts describe a route. A base model stands
// in for a deployment ID that means nothing outside the account. For a dated
// version of the base model it is only the source of the price.
func factsModel(upstream, base string) string {
	if base = strings.TrimSpace(base); base != "" && !catalog.IsDatedVersion(upstream, base) {
		return base
	}
	return upstream
}

func (c Channel) configured() bool {
	return c.configurationProblem() == ""
}

func (c Channel) routable() bool {
	return c.Enabled && c.configured()
}

func (c Channel) secretScopeID() string {
	if c.ConnectionID != "" {
		return c.ConnectionID
	}
	return c.ID
}

func (c Channel) resolveSealedSecret() (string, error) {
	if c.sealedSecret == "" {
		return "", nil
	}
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		return "", err
	}
	plain, err := kr.OpenOriginSecret(seal.KindChannel, c.secretScopeID(), c.BaseURL, c.sealedSecret)
	if err != nil {
		return "", err
	}
	secret := string(plain)
	clear(plain)
	return secret, nil
}

func credentialProblemFromError(err error) string {
	switch {
	case errors.Is(err, seal.ErrUnavailable):
		return "missing_seal_key"
	case errors.Is(err, seal.ErrScopeMismatch):
		return "credential_origin_mismatch"
	default:
		return "unopenable_credential"
	}
}

const maxSealedValidationCacheEntries = 1024

type sealedValidationCacheKey struct {
	envHash      [sha256.Size]byte
	scopeID      string
	baseURL      string
	sealedSecret string
}

// sealedValidationCache 仅缓存密封凭据的校验状态字符串（如 "" 或错误码），绝不缓存明文密钥或原始主密钥。
type sealedValidationCache struct {
	mu      sync.RWMutex
	entries map[sealedValidationCacheKey]string
}

var channelSealedValidationCache = &sealedValidationCache{
	entries: make(map[sealedValidationCacheKey]string),
}

func (cache *sealedValidationCache) lookup(key sealedValidationCacheKey) (string, bool) {
	cache.mu.RLock()
	problem, ok := cache.entries[key]
	cache.mu.RUnlock()
	return problem, ok
}

func (cache *sealedValidationCache) store(key sealedValidationCacheKey, problem string) {
	cache.mu.Lock()
	if _, exists := cache.entries[key]; !exists && len(cache.entries) >= maxSealedValidationCacheEntries {
		clear(cache.entries)
	}
	cache.entries[key] = problem
	cache.mu.Unlock()
}

func sealedSecretValidationProblem(scopeID, baseURL, sealedSecret string) string {
	key := sealedValidationCacheKey{
		envHash:      seal.EnvFingerprint(),
		scopeID:      scopeID,
		baseURL:      baseURL,
		sealedSecret: sealedSecret,
	}
	if problem, ok := channelSealedValidationCache.lookup(key); ok {
		return problem
	}

	// 未命中时在同一环境变量快照上无锁完成解封校验，避免并发切换环境变量导致结果写入旧指纹。
	kr, evalFP, err := seal.NewKeyringFromEnvWithFingerprint()
	problem := ""
	if err != nil {
		problem = "missing_seal_key"
	} else {
		plain, err := kr.OpenOriginSecret(seal.KindChannel, scopeID, baseURL, sealedSecret)
		if err != nil {
			problem = credentialProblemFromError(err)
		} else {
			empty := len(plain) == 0
			clear(plain)
			if empty {
				problem = "unopenable_credential"
			}
		}
	}

	key.envHash = evalFP
	channelSealedValidationCache.store(key, problem)
	return problem
}

func (c Channel) configurationProblem() string {
	if provider.CheckCredentialOrigin(c.CredentialEnv, c.BaseURL) != nil {
		return "credential_origin_mismatch"
	}
	if c.sealedSecret != "" {
		if problem := sealedSecretValidationProblem(c.secretScopeID(), c.BaseURL, c.sealedSecret); problem != "" {
			return problem
		}
	} else if c.CredentialEnv != "" && os.Getenv(c.CredentialEnv) == "" {
		return "missing_credential"
	}
	if c.checkProxy() != nil {
		return "missing_proxy"
	}
	return ""
}

func (c Channel) checkProxy() error {
	if c.proxyURL != nil {
		return nil
	}
	if model.IsManagedProxy(c.Proxy) {
		return errors.New("Restore the proxy sealing key or edit the proxy and enter its credentials again.")
	}
	return model.CheckProxyProfile(c.Proxy)
}

func (c Channel) manifest() *manifest.Manifest {
	apiKeyEnv := c.CredentialEnv
	var secretFunc func(string) string
	if c.sealedSecret != "" {
		// Never fall back to process environment variables when a sealed secret is configured.
		apiKeyEnv = ""
		ch := c
		secretFunc = func(field string) string {
			if field != "api_key" {
				return ""
			}
			secret, err := ch.resolveSealedSecret()
			if err != nil {
				return ""
			}
			return secret
		}
	}
	return &manifest.Manifest{
		SupplierID: c.providerID,
		ID:         "channel-" + c.ID, Kind: manifest.KindModel, Name: c.Name,
		Catalog: &manifest.Catalog{Provider: c.ID}, APIKeyEnv: &apiKeyEnv, SecretFunc: secretFunc,
		ProxyProfile: c.Proxy, ProxyURL: c.proxyURL,
		Upstream: manifest.Upstream{Protocol: c.Protocol, URL: c.BaseURL},
	}
}

type channelStore struct {
	mu             sync.RWMutex
	proxies        map[string]savedProxy
	connections    []Connection
	rows           []Channel // immutable after publication, grouped by public model in routing order
	probeHistory   map[string][]savedFeatureProbe
	probing        map[featureProbeKey]bool
	loadGeneration uint64 // a reload may replace the entire channel file with an older snapshot
	laterLogged    map[laterValue]bool
}

func (s *channelStore) snapshot() []Channel {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rows
}

func (g *Gateway) validateChannel(c Channel) error {
	if err := c.validate(); err != nil {
		return err
	}
	if g.resolveAlias(c.PublicModel) != c.PublicModel {
		return errors.New("public_model conflicts with a configured model alias")
	}
	for _, m := range g.Plugins() {
		if m.ID == "channel-"+c.ID {
			return errors.New("channel id conflicts with a configured plugin")
		}
		if m.Kind == manifest.KindModel && slices.Contains(m.ModelList(), c.PublicModel) {
			return errChannelModelConflict
		}
	}
	return nil
}

// A catalog refresh can add an overlapping bare name after a channel was
// saved. Both qualified names continue to work, independent of sync timing.
func (g *Gateway) catalogNameConflict(public string) bool {
	for _, m := range g.Plugins() {
		if m.Kind == manifest.KindModel && m.Catalog != nil && m.Catalog.Source == "models.dev" && m.ModelList() == nil {
			if _, found := g.Catalog.Lookup(m.Provider(), public); found {
				return true
			}
		}
	}
	return false
}

// staticModelNameConflict 报告是否存在与托管公开模型名同名的静态模型插件条目（含目录派生与显式声明列表）。
func (g *Gateway) staticModelNameConflict(public string) bool {
	if g.catalogNameConflict(public) {
		return true
	}
	for _, m := range g.Plugins() {
		if m.Kind == manifest.KindModel && slices.Contains(m.ModelList(), public) {
			return true
		}
	}
	return false
}

// Static names are published verbatim in hidden mode. Managed names have a
// single configured segment, so extending their qualifier cannot alias another managed model.
func (g *Gateway) hiddenManagedQualifier(public string) string {
	name := "managed/" + public
	for g.staticModelNameConflict(name) {
		name = "managed/" + name
	}
	return name
}

func (g *Gateway) validateQualifiedName(providerID, public string) error {
	if providerID == "" {
		return nil
	}
	qualified := providerID + "/" + public
	for _, m := range g.Plugins() {
		if m.Kind == manifest.KindModel && slices.Contains(g.modelIDs(m), qualified) {
			return fmt.Errorf("%w: provider-qualified model %q conflicts with a configured static plugin model; choose another provider ID or public model", channelConflict, qualified)
		}
	}
	return nil
}

func (g *Gateway) validateQualifiedNames(rows, previous []Channel) error {
	existing := map[string]bool{}
	for _, row := range previous {
		if g.validateQualifiedName(row.providerID, row.PublicModel) != nil {
			existing[row.ID+"\x00"+row.providerID+"\x00"+row.PublicModel] = true
		}
	}
	for _, row := range rows {
		if err := g.validateQualifiedName(row.providerID, row.PublicModel); err != nil && !existing[row.ID+"\x00"+row.providerID+"\x00"+row.PublicModel] {
			return err
		}
	}
	return nil
}

func decodeChannelJSON(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON value")
	}
	return nil
}

func sortChannels(rows []Channel) {
	slices.SortFunc(rows, func(a, b Channel) int {
		return cmp.Or(strings.Compare(a.PublicModel, b.PublicModel), cmp.Compare(b.Priority, a.Priority), strings.Compare(a.ID, b.ID))
	})
}

func (g *Gateway) validatePublicName(name, previous string) error {
	if name != previous && g.catalogNameConflict(name) {
		return badRequestHint("public_model conflicts with an existing model; choose another name.")
	}
	return nil
}

func (g *Gateway) validateChannelWrite(c Channel) error {
	return g.validateChannelWriteWithProxies(c, g.channels.proxies)
}

func (g *Gateway) validateChannelWriteWithProxies(c Channel, proxies map[string]savedProxy) error {
	if err := g.validateQualifiedNames([]Channel{c}, g.channels.rows); err != nil {
		return err
	}
	if err := g.validateChannel(c); err != nil {
		return badRequestCause("Check the model name, protocol, and connection settings.", err)
	}
	if err := provider.CheckCredentialOrigin(c.CredentialEnv, c.BaseURL); err != nil {
		return badRequestCause("Use an endpoint that matches the configured credential.", err)
	}
	if c.Enabled {
		c.proxyURL = proxies[c.Proxy].url
		if err := c.checkProxy(); err != nil {
			return badRequestCause("Select a proxy that is ready to use.", err)
		}
		if !c.configured() {
			if c.sealedSecret != "" {
				return badRequestHint("Configure an available credential before enabling the model.")
			}
			return badRequestHint("Set the configured provider credential before enabling the model.")
		}
	}
	return nil
}

// channelRejection carries the public capability and raw requested spelling
// when routing stops before any upstream is selected.
type channelRejection struct {
	slotRevision   int64
	publicModel    string
	requestedModel string
	cause          error
}

func (e *channelRejection) Error() string { return e.cause.Error() }
func (e *channelRejection) Unwrap() error { return e.cause }

func (g *Gateway) channelCandidates(p *access.Principal, id, requestedModel string, show bool, channels []Channel) ([]candidate, bool, error) {
	public := strings.TrimPrefix(id, "managed/")
	if strings.HasPrefix(id, "managed/") {
		public = id[strings.LastIndexByte(id, '/')+1:]
		if id != g.hiddenManagedQualifier(public) {
			// With providers visible, retain the original managed/<name> alias
			// unless a static provider named "managed" owns that exact address.
			// Spending checks below still use the original requested name.
			if !show || id != "managed/"+public || g.validateQualifiedName("managed", public) != nil {
				return nil, false, nil
			}
		}
	}
	route := "managed/" + public
	var candidates []candidate
	known, withheld := false, false
	var unread error
	approved := map[string]subscriptionRoute{}
	reaches := g.subscriptionGateFor(p, requestedModel, approved)
	slot, _ := g.lookupSlot(requestedModel)
	previous := priorTargets(slot, public)
	for _, c := range channels {
		if c.PublicModel != public {
			continue
		}
		if !known {
			known = true
			if id == public && g.staticModelNameConflict(public) {
				// 隐藏模式下托管模型以 managed/<name> 发布，裸名唯一对应静态模型列表项，交由静态路由按成员授权解析。
				if !show {
					return nil, false, nil
				}
				return nil, true, &channelRejection{publicModel: public, requestedModel: requestedModel, cause: badRequestHint("Use a provider-qualified model name or the managed model prefix.")}
			}
			if !g.entitledForModel(p, route, requestedModel) {
				return nil, true, &channelRejection{publicModel: public, requestedModel: requestedModel, cause: access.ErrNotEntitled}
			}
		}
		if !c.routable() {
			if c.Enabled {
				if prob := c.configurationProblem(); prob == "missing_seal_key" || prob == "unopenable_credential" || prob == "credential_origin_mismatch" {
					slog.Warn("skipping channel deployment with unavailable credential", "connection_id", c.ConnectionID, "channel_id", c.ID, "reason", prob)
				}
			}
			continue
		}
		if meteredStandby(channels, c, previous) {
			continue
		}
		if allowed, err := reaches(c); !allowed {
			unread = cmp.Or(err, unread)
			withheld = true
			continue
		}
		next := c.candidate(route)
		if policy, ok := approved[c.ID]; ok {
			next.planRoute = policy
		}
		candidates = append(candidates, next)
	}
	if !compatiblePlans(candidates) {
		return nil, true, &channelRejection{publicModel: public, requestedModel: requestedModel, cause: access.ErrNotEntitled}
	}
	if known && len(candidates) == 0 {
		err := fmt.Errorf("%w: no available channel for model %q", category.ErrNoVendor, id)
		if withheld {
			err = cmp.Or(unread, access.ErrNotEntitled)
		}
		return nil, true, &channelRejection{publicModel: public, requestedModel: requestedModel, cause: err}
	}
	return candidates, known, nil
}

// candidate is c as a route of the model with the capability id.
func (c Channel) candidate(id string) candidate {
	src := c.fundingSource()
	return candidate{binding: src.SubscriptionID, funding: src, accountName: c.accountName, m: c.manifest(), id: id, egressName: c.proxyLabel, connectionID: c.ConnectionID, deploymentID: c.ID, providerID: c.providerID, upstream: c.UpstreamModel, baseModel: c.BaseModel, inputModalities: c.InputModalities, revision: c.Revision, rateCard: c.RateCard, accountRateCard: c.accountPrice, listed: c.listed, billingPolicy: c.billingPolicy, officialPrice: c.OfficialPrice, priceOpen: c.priceOpen}
}

func (g *Gateway) channelCapabilities(p *access.Principal) []Capability {
	return g.capabilitiesForRoutes(p, g.memberSubscriptionRoutes(p, g.channels.snapshot(), ""))
}

func (g *Gateway) capabilitiesForRoutes(p *access.Principal, rows []Channel) []Capability {
	models := g.channelModelClients(rows)
	var out []Capability
	for _, c := range rows {
		if !c.Enabled || (len(out) > 0 && out[len(out)-1].Model == c.PublicModel) {
			continue
		}
		id := "model:managed/" + c.PublicModel
		clients := models[c.PublicModel]
		entitled := g.Access.Entitled(p, id)
		var profile *memberModelProfile
		if entitled && len(clients.ready) > 0 {
			ready := make([]Channel, len(clients.ready))
			for i, route := range clients.ready {
				ready[i] = *route
			}
			if record := g.mergedCatalogModel(ready); record != nil || len(ready) == 1 {
				profile = memberProfile(record, mergedInputPolicy(ready))
				profile.MultipleRoutes = len(ready) > 1
			} else {
				profile = &memberModelProfile{MultipleRoutes: true}
			}
			profile.VerifiedFeatures = g.memberVerifiedFeatures(clients.ready)
		}
		out = append(out, Capability{ID: id, Kind: "model", Name: clients.Model, Model: c.PublicModel,
			Plugin: "managed", Provider: "managed", Credential: "org", Available: len(clients.Protocols) != 0,
			ClientProtocols: clients.Protocols, ClaudeCode: clients.ClaudeCode, CodexWebSearch: clients.CodexWebSearch, Entitled: entitled, ModelProfile: profile, Limits: g.Access.Limits(p, id)})
	}
	return out
}
