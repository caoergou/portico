// Package gateway wires identity, entitlements, quota, plugins and metering
// into one HTTP data plane.
package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/ext"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
	"github.com/caoergou/tollarch/internal/quota/cost"
	"github.com/caoergou/tollarch/internal/seal"
	"github.com/caoergou/tollarch/internal/skills"
	"github.com/caoergou/tollarch/plugins/archive"
)

// Version is set at build time.
var Version = "dev"

// Gateway is the data plane.
type Gateway struct {
	reportCache   reportCache
	agreements    agreementSource
	hostPreset    presetResolver
	demoSimulator bool
	PublicDemo    *PublicDemo
	DemoTime      time.Time // local screenshot clock, never used to authenticate a session
	Archive       *archive.Plugin
	Cfg           *config.Config
	Access        *access.Service
	Ledger        *meter.Ledger
	Catalog       *catalog.Catalog
	Router        *category.Router
	Bus           *hooks.Bus
	Ext           *ext.Pipeline
	MeterOut      *ext.MeterDispatcher
	Auth          *auth.Manager
	ConnectBinDir string
	cliLogins     *cliLoginLimits
	setup         *setupState

	activeSessions sync.Map // IDs of sessions whose activity is being written

	role             Role
	channels         channelStore
	slots            modelSlotState
	memberVisibility memberVisibilityState
	guardrails       guardrailPolicyState
	affinity         affinityRuntime
	traffic          trafficRuntime
	hasKeyring       bool
	probeKey         [32]byte
	pinKey           [32]byte
	pinKeys          [][32]byte
	traceKey         traceKey
	pauses           pauseCache
	supplierLogs     supplierLogCache
	firstAnswered    atomic.Bool
	legacyAnswered   atomic.Bool
	clientSearch     clientSearch
	legacySearch     legacySearch
	pinNow           func() time.Time // tests only; nil means time.Now
	syncLoop         connectionSyncScheduler
	reviewUsage      atomic.Pointer[reviewUsageCache]

	mu        sync.RWMutex
	plugins   []*manifest.Manifest
	upstreams map[string]*mcp.Upstream
	skills    map[string]*skills.Skill // plugin id -> loaded skill folder
	toolCache sync.Map                 // credKey -> cachedTools
	unsaved   unsavedTools
	metrics   *metrics
	mcpServer *mcp.Server

	experimentalCapabilityHub atomic.Bool
	routingOnce               sync.Once
	routing                   *routerState
}

type cachedTools struct {
	at    time.Time
	tools []mcp.Tool
}

const priceNoEgress = "no_egress"

// Call is the payload that flows through hooks for one use of a capability.
type Call struct {
	refusal            *cost.Refusal
	accessDenied       bool
	sessionPaused      bool
	guardBlocked       bool
	quotaHeld          bool
	holdRates          map[string]float64   // nil only when this attempt placed no hold
	ledgerAck          chan<- error         // optional receipt for operations that publish a reference to this call
	ledgerIntentID     string               // 有意图的调用只更新原行
	intent             *meter.AttemptIntent // as the ledger stored it; nil without an event sink
	settled            *meter.LedgerEvent   // what the ledger made of it; nil without a sink or when this call did not settle it
	managedRoute       bool                 // the capability is a managed deployment, not a static provider named "managed"; false without a sink
	quotaExempt        bool
	otelSupplierID     *string // Endpoint vendor for GenAI metrics, including an explicit unknown.
	RequestID          string
	Client             string
	Principal          *access.Principal
	Capability         string
	tested             string // of an administrator's test, see meter.Row.Tested
	RequestedModel     string
	slotRevision       int64
	slotObserved       bool
	UpstreamModel      string
	Plugin             string
	Started            time.Time
	Skipped            []meter.SkippedChannel
	Attempts           []meter.Attempt
	Dims               []meter.Dim
	microdollars       *int64 // set with priceSource when the call was priced by the managed resolver
	currency           string
	native             nativeCost
	priceSource        string
	costPending        bool
	costEstimated      bool
	quotaUse           map[string]float64 // what a failed call takes from the daily quotas
	contextTierApplied int
	archiveSession     *archive.CaptureSession
	Status             string
	Err                string
}

func configSessionSecret(cfg *config.Config) string {
	if s := os.Getenv("TOLLARCH_SESSION_SECRET"); len(s) >= 32 {
		return s
	}
	if cfg != nil && cfg.OIDC != nil {
		return cfg.OIDC.SessionSecret
	}
	return ""
}

// shownTime is the clock of what the console shows: the held time of a local
// demo, otherwise the real one. Sessions and access never read it.
func (g *Gateway) shownTime() time.Time {
	if !g.DemoTime.IsZero() {
		return g.DemoTime.UTC()
	}
	return time.Now().UTC()
}

// New builds a gateway and registers the built-in hooks.
func New(cfg *config.Config, plugins []*manifest.Manifest, ledger *meter.Ledger, cat *catalog.Catalog) *Gateway {
	kr, _ := seal.NewKeyringFromEnv()
	return NewWithRuntime(cfg, access.New(cfg), plugins, ledger, cat, kr, configSessionSecret(cfg))
}

// NewWithRuntime builds a gateway with pre-initialized store, sealing keyring,
// and session secret so every HKDF runtime subkey is deterministically derived
// before channels, probes, or HTTP handlers initialize.
func NewWithRuntime(cfg *config.Config, accessSvc *access.Service, plugins []*manifest.Manifest, ledger *meter.Ledger, cat *catalog.Catalog, kr *seal.Keyring, sessionSecret string) *Gateway {
	if accessSvc == nil {
		accessSvc = access.New(cfg)
	}
	if sessionSecret == "" {
		sessionSecret = configSessionSecret(cfg)
	}
	g := &Gateway{
		Cfg: cfg, Access: accessSvc, Ledger: ledger, Catalog: cat,
		Router: category.NewRouter(), Bus: hooks.New(), Ext: ext.NewPipeline(), upstreams: map[string]*mcp.Upstream{},
		metrics: newMetrics(), cliLogins: newCLILoginLimits(),
	}
	if cat != nil {
		cat.SetHTTPClientProvider(func() *http.Client { return g.catalogHTTPClientForProfile("") })
	}
	g.experimentalCapabilityHub.Store(ExperimentalCapabilityHubEnabledFromEnv())
	g.initGuardrails()
	g.ApplyRuntimeKeys(kr, sessionSecret)
	g.initAffinity()
	g.initTraffic()
	g.initArchive()
	g.memberVisibility.show = true // 无存储时的默认值；挂库后以持久化值为准，读取失败按隐藏处理
	g.SetPlugins(plugins)
	g.installBuiltins()
	g.mcpServer = &mcp.Server{
		Name: "tollarch", Version: Version, OnDemandOver: 40, Provider: mcpProvider{g},
		Instructions: g.mcpInstructions, WriteToolError: writeMCPBillingError,
	}
	return g
}

// ApplyRuntimeKeys configures all gateway runtime cryptographic subkeys from the
// root sealing keyring via HKDF-SHA256 domain separation. When no sealing keyring
// is present (e.g., OIDC-only without sealed channels, or unit tests), it falls
// back to deterministic HMAC derivation from sessionSecret (>= 32 bytes), and
// only uses ephemeral per-process randomness when neither secret exists.
func (g *Gateway) ApplyRuntimeKeys(kr *seal.Keyring, sessionSecret string) {
	if kr != nil {
		g.hasKeyring = true
		if rsKeys, err := kr.DeriveAllPurposeKeys(seal.PurposeReasoningEnvelope); err == nil && len(rsKeys) > 0 {
			_ = model.SetReasoningEnvelopeKeys(rsKeys...)
		}
		if gSeed, ok := resolveGuardrailSeedFromKeyring(kr); ok {
			_ = g.RotateGuardrailSeed(gSeed[:])
		}
		if pKeys, err := kr.DeriveAllPurposeKeys(seal.PurposeSessionPin); err == nil && len(pKeys) > 0 {
			ring := make([][32]byte, 0, len(pKeys))
			for _, raw := range pKeys {
				var k [32]byte
				copy(k[:], raw)
				ring = append(ring, k)
			}
			g.pinKey = ring[0]
			g.pinKeys = ring
		}
		if prKey, err := kr.DerivePurposeKey(seal.PurposeChannelProbe); err == nil && len(prKey) == 32 {
			copy(g.probeKey[:], prKey)
		}
		if trKey, err := kr.DerivePurposeKey(seal.PurposeTraceCorrelation); err == nil && len(trKey) == 32 {
			copy(g.traceKey[:], trKey)
		}
		return
	}

	g.hasKeyring = false
	if pk, ok := deriveSessionPinKeyFromSecret(sessionSecret); ok {
		g.pinKey = pk
		g.pinKeys = [][32]byte{pk}
	} else {
		g.pinKey = newSessionPinKey(g.Cfg)
		g.pinKeys = [][32]byte{g.pinKey}
	}
	if prk, ok := deriveProbeKeyFromSecret(sessionSecret); ok {
		g.probeKey = prk
	} else {
		g.probeKey = newProbeKey(g.Cfg)
	}
	g.traceKey = deriveTraceKey(sessionSecret)
	if g.traceKey == (traceKey{}) {
		// A non-persistent demo can only link requests in this process.
		_, _ = rand.Read(g.traceKey[:])
	}
}

// SetPlugins replaces the loaded plugin set (used at start and on reload).
func (g *Gateway) SetPlugins(ps []*manifest.Manifest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.plugins = ps
	g.skills = map[string]*skills.Skill{}
	for _, m := range ps {
		if m.Kind == manifest.KindMCP && g.upstreams[m.ID] == nil {
			g.upstreams[m.ID] = mcp.NewUpstream(m.Upstream.URL)
		}
		if m.Kind == manifest.KindSkill {
			sk, err := skills.Load(m.ID, m.Path)
			if err != nil {
				slog.Warn("skill not loaded", "plugin", m.ID, "err", err)
				continue
			}
			g.skills[m.ID] = sk
		}
	}
}

// Plugins returns the current plugin set.
func (g *Gateway) Plugins() []*manifest.Manifest {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.plugins
}

func (g *Gateway) plugin(id string) *manifest.Manifest {
	for _, m := range g.Plugins() {
		if m.ID == id {
			return m
		}
	}
	return nil
}

// installBuiltins registers the core policy as ordinary hook listeners.
func (g *Gateway) installBuiltins() {
	g.Bus.On(healthWake, "builtin/route-health", 100, g.flushRouteHealth)
	g.Bus.On(sessionActiveEvent, "builtin/session-active", 100, g.writeSessionActive)
	g.Bus.On(hooks.Entitle, "builtin/entitlements", 100, func(_ context.Context, p any) (any, error) {
		c := p.(*Call)
		allowed := false
		if strings.HasPrefix(c.Capability, "model:") {
			allowed = g.entitledForModel(c.Principal, c.Capability, c.RequestedModel)
		} else {
			allowed = g.Access.Entitled(c.Principal, c.Capability)
		}
		if !allowed {
			return fmt.Errorf("%w: %s may not use %s", access.ErrNotEntitled, c.Principal.User, c.Capability), nil
		}
		return nil, nil
	})
	g.Bus.On(hooks.QuotaReserve, "builtin/quota", 100, func(_ context.Context, p any) (any, error) {
		c := p.(*Call)
		return nil, g.Access.Check(c.Principal, c.Capability)
	})
	g.Bus.On(hooks.QuotaReserve, "builtin/budget", 90, func(ctx context.Context, p any) (any, error) {
		c := p.(*Call)
		if strings.HasPrefix(c.Capability, "model:") {
			return nil, nil
		}
		return nil, g.checkBudget(ctx, c.Principal)
	})
	g.Bus.On(hooks.MeterRecord, "builtin/metrics", 50, func(_ context.Context, p any) (any, error) {
		g.metrics.observe(p.(*Call))
		return nil, nil
	})
	g.Bus.On(hooks.MeterRecord, "builtin/ledger", 100, func(ctx context.Context, p any) (any, error) {
		c := p.(*Call)
		if c.slotObserved {
			defer g.slots.recorded(c)
		}
		var err error
		var row meter.Row
		if c.ledgerIntentID == "" {
			task := taskFromContext(ctx)
			source := meter.SourceFrom(ctx)
			billingGroupID, runID := meter.BillingAttribution(ctx, task.hash)
			row = meter.Row{
				BillingGroupID: billingGroupID, RunID: runID,
				Refusal:  c.refusal,
				ClientIP: source.IP, ClientVersion: source.Version, Origin: source.Origin, Tested: c.tested,
				SessionKeyHash: task.hash, SessionSource: task.source,
				Time: c.Started, RequestID: c.RequestID, User: c.Principal.User, Key: c.Principal.KeyName, KeyID: c.Principal.KeyID,
				Client: c.Client, Capability: c.Capability, Plugin: c.Plugin, Status: c.Status, Error: c.Err,
				RequestedModel: c.RequestedModel, SlotRevision: c.slotRevision, UpstreamModel: c.UpstreamModel,
				LatencyMS: time.Since(c.Started).Milliseconds(), Upload: meter.UploadFrom(ctx), Dims: c.Dims, Attempts: c.Attempts, Skipped: c.Skipped,
				PrincipalKind: c.Principal.LedgerKind(), QuotaExempt: c.quotaExempt,
				Microdollars: c.microdollars, Currency: c.currency, PriceSource: c.priceSource, CostPending: c.costPending, CostEstimated: c.costEstimated,
				ContextTierApplied: c.contextTierApplied,
			}
			if g.PublicDemo != nil {
				row.Error = demoError(row.Error)
			}
			if c.microdollars != nil {
				row.NativeCurrency, row.NativeCostMicros, row.FXRateBps = c.native.currency, c.native.micros, c.native.bps
			}
			// An access denial, pause or pre-egress guard block is stored as zero. So is
			// any denial of a search, which lists every call to a provider. Other
			// refusals of a model, such as an exhausted limit, are stored without an
			// amount; the billing export and report read them as zero (see
			// billingExportAmount).
			// Never infer this from missing usage on a historical or dispatched row.
			if c.localRefusal() {
				row.Microdollars, row.PriceSource = new(int64), priceNoEgress
			}
			if c.ledgerAck != nil {
				err = g.Ledger.RecordDurable(row)
			} else {
				err = g.Ledger.Record(row)
			}
			if err != nil {
				slog.Error("usage ledger append failed", "request_id", c.RequestID, "error", err)
			}
		}
		if c.Status == "ok" {
			g.Access.Consume(c.Principal, c.Capability, pricing.Quantities(c.Dims))
		} else if c.quotaUse != nil {
			g.Access.Consume(c.Principal, c.Capability, c.quotaUse)
		}
		// One event for each record whose write the ledger acknowledged. When a
		// write ends in an error, the record can be stored all the same: the event
		// is left out and logged, never guessed (docs/plugin-model.md).
		// Here and not in a listener of its own: listeners run side by side, and
		// an event must not come before its row.
		if g.MeterOut.HasSinks() {
			if ev, ok := g.callMeterEvent(ctx, c, row, err); ok {
				g.emitMeterEvent(ev)
			}
		}
		if c.ledgerAck != nil {
			c.ledgerAck <- err
		}
		return nil, nil
	})
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// begin runs entitlement and quota for one call.
var errLedgerUnavailable = errors.New("usage ledger unavailable")
var (
	errGuardrailPolicyUnavailable = errors.New("guardrail policy unavailable")
	// errGuardrailPolicyUnread is the case that ends by itself: every request
	// reads the policy again.
	errGuardrailPolicyUnread = fmt.Errorf("%w: not read", errGuardrailPolicyUnavailable)
	// An activation conflict is retryable but does not indicate an unreadable
	// or damaged store. The alert looks for those two ledger reasons exactly.
	errGuardrailPolicyChanged = fmt.Errorf("%w: policy changed during read", errGuardrailPolicyUnread)
)

func callID(c *Call) string {
	if c == nil {
		return ""
	}
	return c.RequestID
}

type responseBindingKey struct{}

type responseBinding struct {
	locale  string // of the messages for the caller
	mu      sync.Mutex
	header  http.Header
	id      string
	written bool
}

func withResponseBinding(ctx context.Context, header http.Header) (context.Context, *responseBinding) {
	b := &responseBinding{header: header}
	return context.WithValue(ctx, responseBindingKey{}, b), b
}

// requestLocale is the language of a request that carries no response writer.
func requestLocale(ctx context.Context) string {
	if b, _ := ctx.Value(responseBindingKey{}).(*responseBinding); b != nil && b.locale != "" {
		return b.locale
	}
	return serverFallbackLocale
}

func (b *responseBinding) markWritten() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.written = true
	b.mu.Unlock()
}

func bindRecordedRequestID(ctx context.Context, id string) {
	if id == "" {
		return
	}
	b, _ := ctx.Value(responseBindingKey{}).(*responseBinding)
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.id = id
	if !b.written && b.header != nil {
		b.header.Set("X-Tollarch-Request-Id", id)
	}
}

func (g *Gateway) begin(ctx context.Context, p *access.Principal, capability string) (*Call, error) {
	return g.beginCall(ctx, p, capability, "", recordedClient(ctx), 0, false)
}

func (g *Gateway) beginModel(w http.ResponseWriter, r *http.Request, id, asked string, slotRevision int64, managed bool) (*Call, error) {
	ctx := r.Context()
	c, err := g.beginCall(ctx, principalFrom(ctx), "model:"+id, asked, recordedClient(ctx), slotRevision, managed)
	if c != nil {
		w.Header().Set("X-Tollarch-Request-Id", c.RequestID)
	}
	return c, err
}

// managed is kept only for a meter sink, which names a managed model without its prefix.
func (g *Gateway) beginCall(ctx context.Context, p *access.Principal, capability, requestedModel, client string, slotRevision int64, managed bool) (*Call, error) {
	if g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil {
		return nil, errLedgerUnavailable
	}
	c := &Call{RequestID: newID(), Principal: p, Client: client, Capability: capability, RequestedModel: requestedModel, slotRevision: slotRevision, Started: time.Now(), managedRoute: managed && g.MeterOut.HasSinks()}
	bindRecordedRequestID(ctx, c.RequestID)
	if err := g.checkCallPolicy(ctx, c); err != nil {
		c.deny(err)
		g.recordDenial(ctx, c)
		return c, err
	}
	return c, nil
}

// Only the final refusal belongs to this call. A rejected candidate or a
// dry run must never change the evidence of a later successful request.
func (c *Call) rememberRefusal(err error) {
	var detail *BudgetDetail
	if !errors.As(err, &detail) || detail == nil || !detail.Refusal.Valid() {
		return
	}
	r := *detail.Refusal
	switch r.Layer {
	case quota.LayerPerson:
		r.OwnerID, r.OwnerName = c.Principal.User, c.Principal.Name
	case "key":
		r.OwnerID, r.OwnerName = c.Principal.KeyID, c.Principal.KeyName
	case quota.LayerGroup, "group_pool":
		if r.OwnerName == "" && r.OwnerID != "" {
			// Never consult a newer policy for a historical display name.
			r.OwnerName = r.OwnerID
		}
	}
	c.refusal = &r
}

// A durable intent can precede the final access check. The same evidence
// of a local refusal applies whether we settle an intent or append a row.
func (c *Call) localRefusal() bool {
	return (c.accessDenied || c.sessionPaused || c.guardBlocked || c.Capability == access.WebSearch) && c.Status == "denied" &&
		sessionCapability(c.Capability) && len(c.Attempts) == 0 && len(c.Dims) == 0
}

func (c *Call) deny(err error) {
	c.Status, c.Err = "denied", err.Error()
	c.rememberRefusal(err)
}

// For a budget decision, wait for the ledger before the caller can
// follow the request ID. The listener logs write failures. Never retry
// the request or change the original denial when recording fails.
func (g *Gateway) recordDenial(ctx context.Context, c *Call) {
	if c.refusal != nil && c.ledgerIntentID == "" {
		_ = g.recordDurableCall(ctx, c)
		return
	}
	g.Bus.Emit(ctx, hooks.MeterRecord, c)
}

// Checking another target must not create a second request or refusal row.
func (g *Gateway) checkCallPolicy(ctx context.Context, c *Call) error {
	if err := g.checkCallEntitlement(ctx, c); err != nil {
		return err
	}
	return g.Bus.Serial(ctx, hooks.QuotaReserve, c)
}

func (g *Gateway) checkCallEntitlement(ctx context.Context, c *Call) error {
	if v, err := g.Bus.Bail(ctx, hooks.Entitle, c); err != nil || v != nil {
		if err == nil {
			err, _ = v.(error)
			if err == nil {
				err = fmt.Errorf("%w: %v", access.ErrNotEntitled, v)
			}
		}
		c.accessDenied = errors.Is(err, access.ErrNotEntitled)
		return err
	}
	return nil
}

// finish prices and records the call.
func (g *Gateway) finish(ctx context.Context, c *Call, m *manifest.Manifest, upstreamModel string, u pricing.Usage, err error) {
	g.priceCall(ctx, c, m, upstreamModel, u, err)
	g.Bus.Emit(ctx, hooks.MeterRecord, c)
}

func (g *Gateway) priceCall(ctx context.Context, c *Call, m *manifest.Manifest, upstreamModel string, u pricing.Usage, err error) {
	if m != nil {
		c.Plugin = m.ID
		c.UpstreamModel = upstreamModel
		if u != nil {
			c.Dims = pricing.Price(m, g.Catalog, upstreamModel, u)
			if !errors.Is(err, model.ErrAcceptanceUnknown) && len(c.Dims) > 0 {
				if micros, cur, ok := dimsMicrosAndCurrency(c.Dims); ok {
					c.Dims, c.microdollars, c.currency = g.settleCurrency(ctx, c, c.Dims, &micros, cur)
					c.priceSource = string(pricing.SourceRateCard)
				} else {
					c.Dims, _, _ = g.settleCurrency(ctx, c, c.Dims, nil, "")
				}
			}
		}
	}
	c.Status = "ok"
	if err != nil {
		c.Status, c.Err = "error", err.Error()
		if errors.Is(err, model.ErrAcceptanceUnknown) {
			c.Status = "unknown"
		}
	}
}

// Capability evidence outlives the request. Wait for this call's ledger write
// while leaving the remaining meter listeners asynchronous.
func (g *Gateway) finishProbeCall(ctx context.Context, c *Call) error {
	return g.recordDurableCall(ctx, c)
}

func (g *Gateway) recordDurableCall(ctx context.Context, c *Call) error {
	ack := make(chan error, 1)
	c.ledgerAck = ack
	g.Bus.Emit(ctx, hooks.MeterRecord, c)
	return <-ack
}

// --- HTTP plumbing ---

type ctxKey struct{}

func principalFrom(ctx context.Context) *access.Principal {
	p, _ := ctx.Value(ctxKey{}).(*access.Principal)
	return p
}

func (g *Gateway) dataPlaneAuth(next http.HandlerFunc) http.HandlerFunc {
	return g.dataPlaneAuthWith(writeErr, next)
}

func (g *Gateway) dataPlaneAuthWith(fail func(http.ResponseWriter, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var (
			p   *access.Principal
			err error
		)
		if requestNeedsBillingGroup(r) {
			p, err = g.Access.AuthenticateRequestWithBilling(r)
		} else {
			p, err = g.Access.AuthenticateRequest(r)
		}
		if err != nil {
			fail(w, err)
			return
		}
		ctx, err := g.requestBillingContext(r, p)
		if err != nil {
			fail(w, err)
			return
		}
		next(w, r.WithContext(ctx))
	}
}

type mcpRequestKey struct{}

func (g *Gateway) mcpOriginCheck(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Body errors can return before a call is recorded. A recorded call
		// replaces this initial ID through the usual response binding.
		ensureRequestID(w)
		if len(r.Header.Values("Origin")) > 0 && !sameOriginRequest(r, g.Cfg.PublicURL) {
			writeErr(w, fmt.Errorf("%w: cross-origin MCP request rejected", access.ErrNotEntitled))
			return
		}
		// Recheck the key before a search, including a fallback vendor.
		next(w, r.WithContext(context.WithValue(r.Context(), mcpRequestKey{}, r)))
	}
}

func (g *Gateway) portalAuth(next http.HandlerFunc) http.HandlerFunc {
	return g.portalAuthWith(writeErr, next)
}

const portalClient = "Tollarch"

func (g *Gateway) portalAuthWith(onErr func(http.ResponseWriter, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, viaCookie, err := g.authenticatePortal(r)
		if err != nil {
			onErr(w, err)
			return
		}
		if viaCookie && isMutatingMethod(r.Method) && !g.enforceCookieMutation(w, r) {
			return
		}
		ctx, err := g.requestBillingContext(r, p)
		if err != nil {
			onErr(w, err)
			return
		}
		// Demo users can try models and read skills with a key in the console.
		// Mark those calls after authentication without changing the key charged.
		if !viaCookie && strings.HasPrefix(r.URL.Path, "/portal/api/") {
			source := meter.SourceFrom(ctx)
			source.Client = portalClient
			ctx = meter.WithSource(ctx, source)
		}
		next(w, r.WithContext(ctx))
	}
}

func requestNeedsBillingGroup(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch r.URL.Path {
	case "/v1/embeddings", "/v1/rerank", "/v1/audio/transcriptions", "/v1/audio/translations", "/v1/audio/speech",
		"/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/decisions",
		"/portal/api/try", "/portal/api/try/chat/completions", "/portal/api/try/responses",
		"/portal/api/try/messages", "/portal/api/try/decisions":
		return true
	default:
		return false
	}
}

func (g *Gateway) requestBillingContext(r *http.Request, p *access.Principal) (context.Context, error) {
	ctx := context.WithValue(r.Context(), ctxKey{}, p)
	if r.Method != http.MethodPost {
		return ctx, nil
	}
	if r.URL.Path == "/mcp" {
		ctx = g.withTask(r.WithContext(ctx), nil).Context()
		// MCP also serves discovery and notifications. Resolve only when a
		// tool reaches metering, and use the same result for the whole request.
		return g.deferBillingGroup(ctx, p), nil
	}
	if requestNeedsBillingGroup(r) {
		// Model handlers refine task attribution with body markers once decoded.
		return g.withHeaderAttribution(r.WithContext(ctx))
	}
	return ctx, nil
}

// Capture the authenticated caller's task and billing group even if the
// upload stops before the handler can decode the body.
func (g *Gateway) withHeaderAttribution(r *http.Request) (context.Context, error) {
	ctx := g.withTask(r, nil).Context()
	return g.withBillingGroup(ctx, principalFrom(ctx))
}

type deferredBillingGroupKey struct{}

func (g *Gateway) deferBillingGroup(ctx context.Context, p *access.Principal) context.Context {
	load := sync.OnceValues(func() (string, error) { return g.billingGroup(ctx, p) })
	return context.WithValue(ctx, deferredBillingGroupKey{}, load)
}

func withDeferredBillingGroup(ctx context.Context) (context.Context, error) {
	load, ok := ctx.Value(deferredBillingGroupKey{}).(func() (string, error))
	if !ok {
		return ctx, nil
	}
	group, err := load()
	if err != nil {
		return ctx, err
	}
	return meter.WithBillingGroup(ctx, group), nil
}

func (g *Gateway) withBillingGroup(ctx context.Context, p *access.Principal) (context.Context, error) {
	group, err := g.billingGroup(ctx, p)
	return meter.WithBillingGroup(ctx, group), err
}

func (g *Gateway) billingGroup(ctx context.Context, p *access.Principal) (string, error) {
	if group, ok := p.CachedPrimaryBillingGroup(); ok {
		return group, nil
	}
	group, err := g.Access.GetPrimaryBillingGroup(ctx, p.User)
	if errors.Is(err, access.ErrNotFound) || errors.Is(err, access.ErrNoStore) {
		return "", nil
	}
	if err != nil {
		return "", errLedgerUnavailable
	}
	return group, nil
}

func (g *Gateway) authenticatePortal(r *http.Request) (*access.Principal, bool, error) {
	if g.Cfg.Profile == "selfhost" {
		if hasKeyHeader(r) {
			return nil, false, fmt.Errorf("%w: sign in with your organization account", access.ErrNotEntitled)
		}
		return g.sessionPrincipal(r)
	}
	if key := access.BearerKey(r); key != "" || g.Auth == nil {
		var (
			p   *access.Principal
			err error
		)
		if requestNeedsBillingGroup(r) {
			p, err = g.Access.AuthenticateRequestWithBilling(r)
		} else {
			p, err = g.Access.AuthenticateRequest(r)
		}
		if err == nil && p.Kind == access.PrincipalKindService {
			return nil, false, access.ErrNotEntitled
		}
		return p, false, err
	}
	return g.sessionPrincipal(r)
}

func (g *Gateway) sessionPrincipal(r *http.Request) (*access.Principal, bool, error) {
	s, err := g.session(r)
	if err != nil {
		return nil, false, err
	}
	var p *access.Principal
	if requestNeedsBillingGroup(r) {
		p, err = g.Access.PrincipalForWithBilling(s.User)
	} else {
		p, err = g.Access.PrincipalFor(s.User)
	}
	if err == nil {
		g.sessionActive(r, s)
	}
	return p, true, err
}

// session returns the session of a request. The error tells a request without a
// valid session from one whose session cannot be checked now.
func (g *Gateway) session(r *http.Request) (auth.Session, error) {
	if g.Auth == nil {
		return auth.Session{}, access.ErrUnauthenticated
	}
	s, err := g.Auth.Session(r)
	if err == nil && s.User == "" {
		err = access.ErrUnauthenticated
	}
	return s, err
}

// accessLost reports that the caller may not use the model any more, or that it
// cannot be checked. No other provider changes that, so nothing more is sent.
func accessLost(err error) bool {
	return errors.Is(err, access.ErrNotEntitled) || errors.Is(err, access.ErrUnauthenticated) || errors.Is(err, access.ErrStoreUnreadable)
}

func (g *Gateway) admin(next http.HandlerFunc) http.HandlerFunc {
	return g.portalAuth(func(w http.ResponseWriter, r *http.Request) {
		if !principalFrom(r.Context()).CanAdminister() {
			writeErr(w, fmt.Errorf("%w: admin only", access.ErrNotEntitled))
			return
		}
		next(w, r)
	})
}

// noStore keeps every answer of a route, refusals included, out of caches.
func noStore(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

func isMutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User != nil || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", false
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, true
}

func expectedOrigin(r *http.Request, publicURL string) (string, bool) {
	if publicURL != "" {
		return canonicalOrigin(publicURL)
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return canonicalOrigin(scheme + "://" + r.Host)
}

// sameOriginRequest 校验请求是否携带显式同源证明；缺失来源头或仅带 Referer 时默认拒绝。
func sameOriginRequest(r *http.Request, publicURL string) bool {
	expected, ok := expectedOrigin(r, publicURL)
	if !ok {
		return false
	}
	if origins := r.Header.Values("Origin"); len(origins) > 0 {
		if len(origins) != 1 {
			return false
		}
		got, ok := canonicalOrigin(origins[0])
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
			return false
		}
		if sfs := r.Header.Values("Sec-Fetch-Site"); len(sfs) > 0 {
			return len(sfs) == 1 && (sfs[0] == "same-origin" || sfs[0] == "none")
		}
		return true
	}
	sfs := r.Header.Values("Sec-Fetch-Site")
	return len(sfs) == 1 && sfs[0] == "same-origin"
}

// reportOriginMismatch can explain a refusal, never authorize a write. A
// same-origin GET does not normally send Origin, so the sign-in page supplies
// its address on /auth/info before offering a key, password or OIDC redirect.
func (g *Gateway) reportOriginMismatch(w http.ResponseWriter, r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if r.Method == http.MethodGet {
		origins = r.Header.Values("X-Tollarch-Console-Origin")
		if sent := r.Header.Values("Origin"); len(sent) != 0 &&
			(len(sent) != 1 || len(origins) != 1 || sent[0] != origins[0]) {
			return false
		}
	}
	if len(origins) != 1 {
		return false
	}
	got, ok := canonicalOrigin(origins[0])
	if !ok {
		return false
	}
	expected, ok := canonicalOrigin(g.Cfg.PublicURL)
	if !ok || got == expected {
		return false
	}
	// A TLS terminator can change the scheme but must preserve Host.
	// Without Fetch Metadata require the full request origin to match.
	requestOrigin, ok := expectedOrigin(r, "")
	if sites := r.Header.Values("Sec-Fetch-Site"); len(sites) != 0 {
		if len(sites) != 1 || sites[0] != "same-origin" {
			return false
		}
		if r.TLS == nil && strings.HasPrefix(got, "https://") {
			requestOrigin, ok = canonicalOrigin("https://" + r.Host)
		}
	}
	if !ok || got != requestOrigin {
		return false
	}
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	slog.Warn("console origin mismatch", "expected_origin", expected, "received_origin", got,
		"request_id", w.Header().Get("X-Tollarch-Request-Id"))
	writeActionableError(w, http.StatusForbidden, "origin_mismatch", "origin_mismatch", false, originMismatch(expected))
	return true
}

func (g *Gateway) enforceCookieMutation(w http.ResponseWriter, r *http.Request) bool {
	if !sameOriginRequest(r, g.Cfg.PublicURL) {
		if !g.reportOriginMismatch(w, r) {
			writeErr(w, fmt.Errorf("%w: cross-origin request rejected", access.ErrNotEntitled))
		}
		return false
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{
			"error": map[string]string{"type": "unsupported_media_type", "message": "Send the request as application/json."},
		})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	status, code := errStatus(w.Header(), err)
	typ := code
	if code == "rate_limited" {
		typ = "no_vendor"
	}
	writeActionableError(w, status, code, typ, false, err)
}

func writeAnthropicErr(w http.ResponseWriter, err error) {
	status, code := errStatus(w.Header(), err)
	writeActionableError(w, status, code, "", true, err)
}

// errStatus reads from the headers written so far only whether a time to come
// back is known.
func errStatus(h http.Header, err error) (int, string) {
	status, typ := http.StatusBadGateway, "upstream_error"
	var maxBytesErr *http.MaxBytesError
	var pause *pausedSession
	var blocked *egressSecret
	var compBlocked *catalog.ComplianceBlockedError
	switch {
	case errors.As(err, &pause):
		status, typ = http.StatusTooManyRequests, pauseCode
	case errors.Is(err, egress.ErrPublicDemo):
		status, typ = http.StatusForbidden, demoUnavailable
	case errors.As(err, &blocked):
		status, typ = http.StatusBadRequest, secretDetected
	case errors.As(err, &maxBytesErr):
		status, typ = http.StatusRequestEntityTooLarge, "request_too_large"
	case errors.Is(err, errUploadTimeout), errors.Is(err, errUploadStopped):
		status, typ = http.StatusRequestTimeout, "upload_incomplete"
	case errors.Is(err, access.ErrUnauthenticated):
		status, typ = http.StatusUnauthorized, "unauthenticated"
	case errors.Is(err, errZDRPolicyBlocked), errors.As(err, &compBlocked):
		status, typ = http.StatusForbidden, "zdr_policy_blocked"
	case errors.Is(err, ErrBulkheadSaturated):
		status, typ = http.StatusTooManyRequests, "principal_rate_limited"
	case errors.Is(err, access.ErrNotEntitled):
		status, typ = http.StatusForbidden, "not_entitled"
	case errors.Is(err, access.ErrQuotaSettingsConflict):
		status, typ = http.StatusConflict, "conflict"
	case errors.Is(err, errQuotaTargetNotFound):
		status, typ = http.StatusNotFound, "not_found"
	case errors.Is(err, quota.ErrReservationReleased):
		status, typ = http.StatusConflict, "reservation_released"
	case errors.Is(err, access.ErrBudget):
		status, typ = http.StatusPaymentRequired, "budget_exhausted"
	case errors.Is(err, access.ErrQuota):
		status, typ = http.StatusTooManyRequests, "quota_exhausted"
	case errors.Is(err, ErrUnpricedModel):
		status, typ = http.StatusServiceUnavailable, "unpriced_model"
	case errors.Is(err, errGuardrailPolicyUnavailable):
		status, typ = http.StatusServiceUnavailable, "guardrail_policy_unavailable"
	case errors.Is(err, quota.ErrMissingExchangeRate):
		status, typ = http.StatusServiceUnavailable, "missing_exchange_rate"
	case errors.Is(err, quota.ErrNoBound):
		status, typ = http.StatusBadRequest, "request_cost_unbounded"
	case errors.Is(err, errBadRequest), errors.Is(err, category.ErrSearchInput):
		status, typ = http.StatusBadRequest, "invalid_request"
	case errors.Is(err, errLedgerUnavailable), errors.Is(err, access.ErrStoreUnreadable):
		status, typ = http.StatusServiceUnavailable, "ledger_unavailable"
	case errors.Is(err, category.ErrNoVendor):
		status, typ = http.StatusServiceUnavailable, "no_vendor"
		if h.Get("Retry-After") != "" {
			typ = "rate_limited"
		}
	}
	return status, typ
}

var errBadRequest = errors.New("bad request")

func decode(r *http.Request, v any) error {
	body := http.MaxBytesReader(nil, r.Body, 16<<20)
	err := json.NewDecoder(body).Decode(v)
	if err == nil {
		err = readToEnd(body)
	}
	if err != nil {
		return badRequestCause("Send a valid JSON request body.", err)
	}
	return nil
}

// Defensive HTTP server defaults (WriteTimeout stays unset so SSE streams are not truncated).
const (
	DefaultReadHeaderTimeout = 10 * time.Second
	DefaultReadTimeout       = 60 * time.Second
	DefaultIdleTimeout       = 120 * time.Second
	DefaultMaxHeaderBytes    = 32 << 10
)

// NewHTTPServer returns an http.Server with defensive gateway timeouts, limits,
// and support for HTTP/1.1, TLS HTTP/2, and unencrypted prior-knowledge HTTP/2 (h2c).
func (g *Gateway) NewHTTPServer(addr string) *http.Server {
	// 加载持久化设置后才开始接流量；读取失败时后续请求仍按隐藏处理并重试。
	g.visibility()
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	return &http.Server{
		Addr:              addr,
		Handler:           g.Handler(),
		Protocols:         protocols,
		ReadHeaderTimeout: DefaultReadHeaderTimeout,
		ReadTimeout:       DefaultReadTimeout,
		IdleTimeout:       DefaultIdleTimeout,
		MaxHeaderBytes:    DefaultMaxHeaderBytes,
	}
}

func bodyLimitForRequest(r *http.Request) int64 {
	path := r.URL.Path
	switch {
	case path == "/v1/audio/transcriptions", path == "/v1/audio/translations":
		return maxAudioUploadBytes
	case path == "/v1/audio/speech":
		return maxAudioSpeechBytes
	case path == "/v1/decisions":
		return maxDecisionRequestBytes
	case path == "/v1/chat/completions", path == "/v1/messages", path == "/v1/messages/count_tokens", path == "/v1/responses", path == "/v1/embeddings", path == "/v1/rerank",
		strings.HasPrefix(path, "/v1beta/models/"),
		path == "/portal/api/try/chat/completions", path == "/portal/api/try/messages", path == "/portal/api/try/responses":
		return modelRequestBodyBytes
	case path == "/mcp", strings.HasPrefix(path, "/mcp/"):
		return 4 << 20
	case path == "/admin/api/connections", strings.HasPrefix(path, "/admin/api/connections/"):
		return 1 << 20
	default:
		return 64 << 10
	}
}

func limitRequestBodies(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(w, r.Body, bodyLimitForRequest(r))
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if expected := strings.TrimSpace(os.Getenv("TOLLARCH_METRICS_TOKEN")); expected != "" {
		got := ""
		if h := r.Header.Get("Authorization"); len(h) >= 7 && strings.EqualFold(h[:7], "Bearer ") {
			got = strings.TrimSpace(h[7:])
		}
		if got == "" {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeErr(w, access.ErrUnauthenticated)
			return
		}
		if subtle.ConstantTimeCompare([]byte(got), []byte(expected)) != 1 {
			writeErr(w, fmt.Errorf("%w: invalid metrics token", access.ErrNotEntitled))
			return
		}
		g.metrics.ServeHTTP(w, r)
		return
	}
	if hasKeyHeader(r) || (g.Auth != nil && g.Auth.SessionUser(r) != "") {
		writeErr(w, fmt.Errorf("%w: metrics require a configured token or unproxied loopback access", access.ErrNotEntitled))
		return
	}
	if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Forwarded") != "" || r.Header.Get("X-Real-IP") != "" {
		writeErr(w, fmt.Errorf("%w: forwarded metrics requests require TOLLARCH_METRICS_TOKEN", access.ErrNotEntitled))
		return
	}
	if !isLoopbackRemoteAddr(r.RemoteAddr) {
		writeErr(w, hintMetricsAccess)
		return
	}
	g.metrics.ServeHTTP(w, r)
}

func isLoopbackRemoteAddr(remoteAddr string) bool {
	host := strings.TrimSpace(remoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// Handler returns the HTTP routes.
func (g *Gateway) Handler() http.Handler {
	return g.routes(http.NewServeMux())
}

type gatewayMux interface {
	http.Handler
	Handler(*http.Request) (http.Handler, string)
	Handle(string, http.Handler)
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}

func (g *Gateway) routes(mux gatewayMux) http.Handler {
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if g.Ledger.WriteError() != nil {
			http.Error(w, errLedgerUnavailable.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ready"))
	})
	mux.HandleFunc("GET /metrics", g.handleMetrics)

	wellKnownSkills := g.dataPlaneMethodAuth(true, "Authorization, X-API-Key", g.handleWellKnownAgentSkills)
	if g.servesDataPlane() {
		mux.HandleFunc("GET /.well-known/agent-skills/index.json", wellKnownSkills)
		mux.HandleFunc("HEAD /.well-known/agent-skills/index.json", wellKnownSkills)

		mux.HandleFunc("GET /v1/models", g.dataPlaneAuth(g.handleModels))
		mux.HandleFunc("GET /v1/me/limits", g.dataPlaneMethodAuth(false, "Authorization, X-API-Key, Cookie", g.handleMeLimits))
		mux.HandleFunc("POST /v1/chat/completions", g.dataPlaneAuth(g.withModelGzip(modelRequestBodyBytes, false, g.modelHandler(chatAPI))))
		mux.HandleFunc("POST /v1/responses", g.dataPlaneAuth(g.withModelGzip(modelRequestBodyBytes, false, g.modelHandler(responsesAPI))))
		mux.HandleFunc("POST /v1/embeddings", g.dataPlaneAuth(g.withModelGzip(modelRequestBodyBytes, false, g.handleEmbeddings)))
		mux.HandleFunc("POST /v1/rerank", g.dataPlaneAuth(g.withModelGzip(modelRequestBodyBytes, false, g.handleRerank)))
		mux.HandleFunc("POST /v1/decisions", g.dataPlaneAuth(g.withModelGzip(maxDecisionRequestBytes, false, g.handleDecisions)))
		mux.HandleFunc("POST /v1/messages", g.dataPlaneAuthWith(writeAnthropicErr, g.withModelGzip(modelRequestBodyBytes, true, g.modelHandler(messagesAPI))))
		mux.HandleFunc("POST /v1/messages/count_tokens", g.dataPlaneAuthWith(writeAnthropicErr, g.withModelGzip(modelRequestBodyBytes, true, g.handleCountTokens)))
		mux.HandleFunc("POST /v1/audio/transcriptions", g.dataPlaneAuth(g.handleAudioTranscriptions))
		mux.HandleFunc("POST /v1/audio/translations", g.dataPlaneAuth(g.handleAudioTranslations))
		mux.HandleFunc("POST /v1/audio/speech", g.dataPlaneAuth(g.handleAudioSpeech))
		// 原生 Gemini 数据面路由；?key= 拦截已在 ServeMux 前置中间件统一执行。
		for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
			mux.HandleFunc(m+" /v1beta/models", g.dataPlaneAuth(g.handleGeminiModels))
			mux.HandleFunc(m+" /v1beta/models/", g.dataPlaneAuth(g.withModelGzip(modelRequestBodyBytes, false, g.handleGeminiModelAction)))
			mux.HandleFunc(m+" /v1beta", g.dataPlaneAuth(g.handleGeminiNotFound))
			mux.HandleFunc(m+" /v1beta/", g.dataPlaneAuth(g.handleGeminiNotFound))
		}
		mux.HandleFunc("POST /v1/search", g.dataPlaneAuth(g.withHeaderBilling(g.handleSearch)))
		mux.HandleFunc("POST /v1/images/generations", g.dataPlaneAuth(g.experimentalCapabilityHubGuard(g.withHeaderBilling(g.handleImages))))
		for _, m := range []string{"POST", "GET", "DELETE"} {
			mux.HandleFunc(m+" /mcp", g.dataPlaneAuth(g.mcpOriginCheck(g.experimentalCapabilityHubGuard(g.mcpServer.ServeHTTP))))
			mux.HandleFunc(m+" /mcp/", g.dataPlaneAuth(g.mcpOriginCheck(g.experimentalCapabilityHubGuard(http.NotFound))))
		}

	}
	if !g.servesControlPlane() {
		return g.logRequests(g.withExtSnapshot(g.recordSource(limitRequestBodies(g.rejectGeminiQueryKeyHandler(mux)))))
	}
	mux.HandleFunc("GET /setup.html", setupNotFound)
	mux.HandleFunc("GET /setup", g.handleSetup)
	mux.HandleFunc("POST /setup", g.handleSetup)
	mux.HandleFunc("POST /setup/backup", g.handleSetupBackup)
	mux.HandleFunc("GET /invite.html", setupNotFound)
	mux.HandleFunc("GET /invite/{flow}", g.handleAccountPage)
	mux.HandleFunc("POST /admin/api/invites", g.channelAdmin(g.issueAccountLink("invite")))
	mux.HandleFunc("POST /admin/api/people/{user}/password-reset", g.channelAdmin(g.issueAccountLink("reset")))
	mux.HandleFunc("POST /auth/invite/accept", g.redeemAccountLink("invite"))
	mux.HandleFunc("POST /auth/password/reset", g.redeemAccountLink("reset"))
	mux.HandleFunc("POST /auth/account-link/status", g.accountLinkStatus)
	mux.HandleFunc("GET /auth/info", g.setupAuthInfo)
	mux.HandleFunc("GET /auth/login", g.oidcOnly(g.handleLogin))
	mux.HandleFunc("GET /auth/callback", g.oidcOnly(g.handleCallback))
	mux.HandleFunc("POST /auth/password/login", g.handlePasswordLogin)
	mux.HandleFunc("POST /auth/logout", g.handleLogout)
	if g.Auth != nil && g.Auth.IsMock() {
		idp := http.StripPrefix("/mock-idp", g.Auth.Mock.Handler())
		mux.Handle("GET /mock-idp/", idp)
		mux.Handle("POST /mock-idp/", idp)
	}
	mux.HandleFunc("POST /portal/api/connect-codes", g.handleIssueConnectCode)
	mux.HandleFunc("POST /connect/exchange", g.handleConnectExchange)
	mux.HandleFunc("POST /connect/login", g.handleCLILoginStart)
	mux.HandleFunc("POST /connect/login/poll", g.handleCLILoginPoll)
	mux.HandleFunc("POST /connect/login/cancel", g.handleCLILoginCancel)
	mux.HandleFunc("POST /portal/api/cli-login/lookup", g.cliLoginSession(g.handleCLILoginLookup))
	mux.HandleFunc("POST /portal/api/cli-login/allow", g.cliLoginSession(g.handleCLILoginDecision(true)))
	mux.HandleFunc("POST /portal/api/cli-login/deny", g.cliLoginSession(g.handleCLILoginDecision(false)))
	mux.HandleFunc("GET /connect.sh", g.handleConnectScript)
	mux.HandleFunc("GET /connect.ps1", g.handleConnectScript)
	mux.HandleFunc("GET /install.sh", g.handleConnectScript)
	mux.HandleFunc("GET /install.ps1", g.handleConnectScript)
	mux.HandleFunc("GET /connect/agent.md", g.handleConnectAgentGuide)
	mux.HandleFunc("GET /connect/bin/manifest.json", g.handleConnectBinManifest)
	mux.HandleFunc("GET /connect/bin/SHA256SUMS", g.handleConnectBinChecksums)
	mux.HandleFunc("GET /connect/bin/{os}/{arch}", g.handleConnectBinDownload)
	mux.HandleFunc("GET /portal/api/keys", noStore(g.keyManagement(g.handleListKeys)))
	mux.HandleFunc("POST /portal/api/keys", g.keyManagement(g.handleCreateKey))
	mux.HandleFunc("POST /portal/api/keys/{id}/replace", g.portalSessionOnly(g.handleReplaceKey))
	mux.HandleFunc("DELETE /portal/api/keys/{id}", g.keyManagement(g.handleRevokeKey))
	mux.HandleFunc("POST /portal/api/session/sign-out-others", g.portalSessionOnly(g.handleSignOutOthers))
	mux.HandleFunc("GET /portal/api/sign-ins", g.portalSessionOnly(g.handleMySignIns))
	mux.HandleFunc("POST /portal/api/sign-ins/{id}/end", g.portalSessionOnly(g.handleEndMySignIn))
	mux.HandleFunc("GET /portal/api/session", g.memberReadAuth(false, g.handleSessionVerify))
	mux.HandleFunc("GET /portal/api/me", g.memberReadAuth(false, g.handleMe))
	mux.HandleFunc("GET /portal/api/me/limits", g.memberReadAuth(true, g.handlePortalLimits))
	mux.HandleFunc("GET /portal/api/slots", g.memberReadAuth(true, g.handleMemberSlots))
	for _, path := range []string{"/sessions", "/sessions/{id}", "/sessions/live"} {
		mux.HandleFunc("GET /admin/api"+path, g.memberKeysAdmin(g.taskView(true, path == "/sessions/live")))
		mux.HandleFunc("GET /portal/api"+path, g.portalSessionOnly(g.taskView(false, path == "/sessions/live")))
	}
	for _, method := range []string{"POST", "DELETE"} {
		mux.HandleFunc(method+" /admin/api/sessions/{id}/pause", g.memberKeysAdmin(g.changePause(true)))
		mux.HandleFunc(method+" /portal/api/sessions/{id}/pause", g.portalSessionOnly(g.changePause(false)))
	}
	mux.HandleFunc("POST /admin/api/slots/review", g.memberKeysAdmin(g.handleAdminSlots))
	mux.HandleFunc("GET /admin/api/slots", g.memberKeysAdmin(g.handleAdminSlots))
	mux.HandleFunc("PUT /admin/api/slots", g.memberKeysAdmin(g.handleAdminSlots))
	mux.HandleFunc("DELETE /admin/api/slots", g.memberKeysAdmin(g.handleAdminSlots))
	mux.HandleFunc("GET /portal/api/models", g.memberReadAuth(false, g.handlePortalModels))
	mux.HandleFunc("POST /portal/api/try", trial(g.portalAuth(g.handlePortalTry)))
	mux.HandleFunc("GET /portal/api/usage", g.memberReadAuth(false, g.handleMyUsage))
	mux.HandleFunc("PUT /portal/api/vault/{plugin}", g.portalAuth(g.experimentalCapabilityHubGuard(g.handleSetVault)))
	mux.HandleFunc("DELETE /portal/api/vault/{plugin}", g.portalAuth(g.experimentalCapabilityHubGuard(g.handleSetVault)))

	mux.HandleFunc("POST /admin/api/provider-models/{id}", g.channelAdmin(g.handleProviderModels))
	mux.HandleFunc("GET /admin/api/model-catalog", g.channelAdmin(g.handleModelCatalog))
	mux.HandleFunc("GET /admin/api/catalog", g.channelAdmin(g.handleGetCatalogStatus))
	mux.HandleFunc("POST /admin/api/catalog/sync", g.channelAdmin(g.handlePostCatalogSync))
	mux.HandleFunc("GET /admin/api/model-access/{model}", g.channelAdmin(g.handleModelAccess))
	mux.HandleFunc("PUT /admin/api/model-access/{model}", g.channelAdmin(g.handleModelAccess))
	mux.HandleFunc("PUT /admin/api/groups/{group}/models", g.channelAdmin(g.handleGroupModels))
	mux.HandleFunc("GET /admin/api/channels", g.channelAdmin(g.handleListChannels))
	mux.HandleFunc("GET /admin/api/proxies", g.channelAdmin(g.listProxies))
	mux.HandleFunc("POST /admin/api/proxies", g.channelAdmin(g.handleSaveProxy))
	mux.HandleFunc("PUT /admin/api/proxies/{id}", g.channelAdmin(g.handleSaveProxy))
	mux.HandleFunc("DELETE /admin/api/proxies/{id}", g.channelAdmin(g.handleDeleteProxy))
	mux.HandleFunc("POST /admin/api/proxies/{id}/probe", g.channelAdmin(g.handleProxyProbe))
	mux.HandleFunc("POST /admin/api/proxies/{id}/ip", g.channelAdmin(g.handleProxyIP(false)))
	mux.HandleFunc("POST /admin/api/proxies/{id}/compare", g.channelAdmin(g.handleProxyIP(true)))
	mux.HandleFunc("GET /portal/api/service-accounts", g.portalSessionOnly(g.handleManagedServices))
	mux.HandleFunc("POST /portal/api/service-accounts", g.portalSessionOnly(g.handleManagedServiceWrite))
	mux.HandleFunc("POST /portal/api/service-accounts/{id}/keys", g.portalSessionOnly(g.handleManagedServiceWrite))
	mux.HandleFunc("DELETE /portal/api/service-accounts/{id}/keys/{key}", g.portalSessionOnly(g.handleManagedRevoke))
	mux.HandleFunc("POST /admin/api/service-account-requests/{id}/approve", g.serviceAccountAdmin(g.handleServiceDecision(true)))
	mux.HandleFunc("POST /admin/api/service-account-requests/{id}/reject", g.serviceAccountAdmin(g.handleServiceDecision(false)))
	mux.HandleFunc("POST /admin/api/service-accounts/{id}/transfer", g.serviceAccountAdmin(g.handleServiceTransfer))
	mux.HandleFunc("GET /admin/api/service-accounts", g.serviceAccountAdmin(g.handleServiceAccounts))
	mux.HandleFunc("POST /admin/api/service-accounts", g.serviceAccountAdmin(g.handleServiceAccountWrite("create")))
	mux.HandleFunc("PUT /admin/api/service-accounts/{id}", g.serviceAccountAdmin(g.handleServiceAccountWrite("update")))
	mux.HandleFunc("POST /admin/api/service-accounts/{id}/keys", g.serviceAccountAdmin(g.handleServiceAccountWrite("issue")))
	mux.HandleFunc("DELETE /admin/api/service-accounts/{id}/keys/{key}", g.serviceAccountAdmin(g.handleServiceAccountWrite("revoke")))
	mux.HandleFunc("POST /admin/api/service-accounts/{id}/disable", g.serviceAccountAdmin(g.handleServiceAccountWrite("disable")))
	mux.HandleFunc("POST /admin/api/service-accounts/{id}/enable", g.serviceAccountAdmin(g.handleServiceAccountWrite("enable")))
	mux.HandleFunc("GET /admin/api/extensions", g.memberKeysAdmin(g.handleExtensions))
	mux.HandleFunc("PUT /admin/api/extensions", g.memberKeysAdmin(g.handleExtensions))
	mux.HandleFunc("GET /admin/api/subscription-controls", g.memberKeysAdmin(g.handleSubscriptionControls))
	mux.HandleFunc("PUT /admin/api/subscription-controls", g.memberKeysAdmin(g.handleSubscriptionControls))
	mux.HandleFunc("GET /admin/api/subscription-providers", g.memberKeysAdmin(g.handleSubscriptionProviders))
	mux.HandleFunc("PUT /admin/api/subscription-providers", g.memberKeysAdmin(g.handleSubscriptionProviders))
	mux.HandleFunc("GET /admin/api/account-pools", g.memberKeysAdmin(g.handleAccountPools))
	mux.HandleFunc("POST /admin/api/account-pools", g.memberKeysAdmin(g.handleAccountPools))
	mux.HandleFunc("PUT /admin/api/account-pools/{id}", g.memberKeysAdmin(g.handleAccountPools))
	mux.HandleFunc("DELETE /admin/api/account-pools/{id}", g.memberKeysAdmin(g.handleAccountPools))
	mux.HandleFunc("GET /admin/api/connections", g.channelAdmin(g.handleListConnections))
	mux.HandleFunc("POST /admin/api/connections", g.channelAdmin(g.handleSaveConnection))
	mux.HandleFunc("PUT /admin/api/connections/{id}", g.channelAdmin(g.handleSaveConnection))
	mux.HandleFunc("GET /admin/api/connections/{id}/subscription-operations/{operation}", g.channelAdmin(g.handleSubscriptionOperation))
	mux.HandleFunc("POST /admin/api/connections/{id}/subscription-preview", g.memberKeysAdmin(g.handleSubscriptionPreview))
	mux.HandleFunc("POST /admin/api/connections/{id}/official-pricing/preview", g.channelAdmin(g.handlePreviewOfficialPricing))
	mux.HandleFunc("POST /admin/api/connections/{id}/sync", g.channelAdmin(g.handleConnectionSync))
	mux.HandleFunc("POST /admin/api/connections/{id}/publish", g.channelAdmin(g.handleConnectionPublish))
	mux.HandleFunc("POST /admin/api/channels", g.channelAdmin(g.handleSaveChannel))
	mux.HandleFunc("PUT /admin/api/channels/{id}", g.channelAdmin(g.handleSaveChannel))
	mux.HandleFunc("POST /admin/api/channels/archive", g.channelAdmin(g.handleArchiveRoutes))
	mux.HandleFunc("POST /admin/api/channels/order", g.channelAdmin(g.handleOrderRoutes))
	mux.HandleFunc("POST /admin/api/models/rename", g.channelAdmin(g.handleRenameModel))
	mux.HandleFunc("PUT /admin/api/suppliers", g.channelAdmin(g.handleSaveSupplier))
	mux.HandleFunc("PUT /admin/api/suppliers/official-prices", g.channelAdmin(g.handleChooseOfficialPrices))
	mux.HandleFunc("POST /admin/api/suppliers/test", g.channelAdmin(g.handleTestSupplier))
	mux.HandleFunc("POST /admin/api/channels/{id}/probe", g.channelAdmin(g.handleProbeChannel))
	mux.HandleFunc("GET /admin/api/channels/{id}/feature-probes", g.channelAdmin(g.handleFeatureProbes))
	mux.HandleFunc("POST /admin/api/channels/{id}/feature-probes", g.channelAdmin(g.handleFeatureProbes))
	mux.HandleFunc("POST /admin/api/channels/{id}/balance", g.channelAdmin(g.handleChannelBalance))
	mux.HandleFunc("GET /admin/api/plugins", g.admin(g.handleAdminPlugins))
	mux.HandleFunc("GET /admin/api/usage", g.admin(g.handleAdminUsage))
	mux.HandleFunc("GET /admin/api/hooks", g.admin(g.handleAdminHooks))
	mux.HandleFunc("GET /portal/api/usage/daily", g.memberReadAuth(false, g.handleMyDaily))
	mux.HandleFunc("GET /portal/api/requests", g.portalAuth(g.handleMyRequests))
	mux.HandleFunc("POST /portal/api/requests", g.portalAuth(g.handleCreateRequest))
	mux.HandleFunc("POST /portal/api/try/chat/completions", trial(g.portalAuth(g.modelHandler(chatAPI))))
	mux.HandleFunc("POST /portal/api/try/responses", trial(g.portalAuth(g.modelHandler(responsesAPI))))
	mux.HandleFunc("POST /portal/api/try/messages", trial(g.portalAuthWith(writeAnthropicErr, g.modelHandler(messagesAPI))))
	mux.HandleFunc("POST /portal/api/try/decisions", trial(g.portalAuth(g.handleDecisions)))
	mux.HandleFunc("POST /portal/api/try/search", trial(g.portalAuth(g.withHeaderBilling(g.handleSearch))))
	mux.HandleFunc("POST /portal/api/try/images/generations", trial(g.portalAuth(g.experimentalCapabilityHubGuard(g.withHeaderBilling(g.handleImages)))))
	mux.HandleFunc("GET /portal/api/skills/{id}", g.portalAuth(g.withHeaderBilling(g.handleSkill)))
	mux.HandleFunc("GET /portal/api/skills/{id}/files/{path...}", g.portalAuth(g.withHeaderBilling(g.handleSkillFile)))
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		mux.HandleFunc(m+" /portal/api/", g.portalAuth(http.NotFound))
	}

	mux.HandleFunc("GET /admin/api/overview", g.admin(g.handleOverview))
	mux.HandleFunc("GET /admin/api/overview/status", g.channelAdmin(g.handleOverviewStatus))
	mux.HandleFunc("GET /admin/api/provider-changes", g.channelAdmin(g.handleProviderChanges))
	mux.HandleFunc("PUT /admin/api/provider-changes", g.channelAdmin(g.handleProviderReview))
	mux.HandleFunc("GET /admin/api/pending", g.channelAdmin(g.handlePending))
	mux.HandleFunc("GET /admin/api/requests", g.admin(g.handleAdminRequests))
	mux.HandleFunc("POST /admin/api/requests/{id}", g.admin(g.handleDecideRequest))
	mux.HandleFunc("GET /admin/api/entitlements", g.admin(g.handleEntitlements))
	mux.HandleFunc("DELETE /admin/api/grants/{user}/{cap...}", g.admin(g.handleRevokeGrant))
	mux.HandleFunc("GET /admin/api/first-request", noStore(g.admin(g.handleFirstRequest)))
	mux.HandleFunc("GET /admin/api/audit", noStore(g.admin(g.handleAudit)))
	mux.HandleFunc("GET /admin/api/audit.csv", noStore(g.admin(g.handleAuditCSV)))
	mux.HandleFunc("GET /admin/api/usage/export.csv", noStore(g.channelAdmin(g.handleUsageExportFOCUS)))
	mux.HandleFunc("GET /admin/api/usage/billing", noStore(g.channelAdmin(g.handleBillingReconciliation)))
	mux.HandleFunc("GET /admin/api/billing-groups/{id}", noStore(g.channelAdmin(g.handleBillingGroup)))
	mux.HandleFunc("PUT /admin/api/billing-groups/{id}", noStore(g.channelAdmin(g.handleBillingGroup)))
	mux.HandleFunc("GET /admin/api/stats/model", g.statsAdmin(g.handleModelActivity))
	mux.HandleFunc("GET /admin/api/stats/upstreams", g.statsAdmin(g.handleUpstreamStats))
	mux.HandleFunc("GET /admin/api/stats/routing", g.statsAdmin(g.handleRoutingStats))
	mux.HandleFunc("GET /admin/api/stats/flows", g.statsAdmin(g.handleFlowStats))
	mux.HandleFunc("GET /admin/api/stats/events", g.statsAdmin(g.handleRequestEvents))
	mux.HandleFunc("GET /admin/api/stats/health-history", g.statsAdmin(g.handleHealthHistory))
	mux.HandleFunc("GET /admin/api/people", g.admin(g.handlePeople))
	mux.HandleFunc("GET /admin/api/directory/names", noStore(g.admin(g.handleDirectoryNames)))
	for _, method := range []string{"GET", "PUT"} {
		mux.HandleFunc(method+" /admin/api/limits/settings", g.quotaAdmin(quotaGateway))
		mux.HandleFunc(method+" /admin/api/limits/everyone", g.quotaAdmin(quotaEveryone))
		mux.HandleFunc(method+" /admin/api/limits/groups/{target}", g.quotaAdmin(quotaGroup))
		mux.HandleFunc(method+" /admin/api/limits/members/{target}", g.quotaAdmin(quotaMember))
		mux.HandleFunc(method+" /admin/api/limits/models/{target...}", g.quotaAdmin(quotaModel))
	}
	mux.HandleFunc("PUT /admin/api/limits/groups/{target}/pause", g.limitsAdmin(g.handleQuotaPause(quotaGroup)))
	mux.HandleFunc("PUT /admin/api/limits/members/{target}/pause", g.limitsAdmin(g.handleQuotaPause(quotaMember)))
	mux.HandleFunc("GET /admin/api/limits/members/{target}/policy", g.limitsAdmin(g.handleMemberPolicy))
	mux.HandleFunc("GET /admin/api/limits/everyone/preview", g.limitsAdmin(g.handleEveryonePreview))
	mux.HandleFunc("GET /admin/api/limits/groups/{target}/preview", g.limitsAdmin(g.handleGroupPreview))
	mux.HandleFunc("GET /admin/api/limits/members/{target}/holds", g.limitsAdmin(g.handleQuotaHolds))
	mux.HandleFunc("DELETE /admin/api/limits/members/{target}/holds/{request}", g.limitsAdmin(g.handleQuotaHolds))
	mux.HandleFunc("GET /admin/api/settings/member-visibility", g.memberVisibilityAdmin(g.handleGetMemberVisibility))
	mux.HandleFunc("PUT /admin/api/settings/member-visibility", g.memberVisibilityAdmin(g.handlePutMemberVisibility))
	mux.HandleFunc("GET /admin/api/guardrails", g.guardrailAdmin(g.handleGetGuardrails))
	mux.HandleFunc("PUT /admin/api/guardrails", g.guardrailAdmin(g.handlePutGuardrails))
	mux.HandleFunc("POST /admin/api/guardrails/dry-run", g.guardrailAdmin(g.handleDryRunGuardrails))
	mux.HandleFunc("GET /admin/api/budget-pools", g.guardrailAdmin(g.handleListBudgetPools))
	mux.HandleFunc("GET /admin/api/budget-pools/{group}", g.guardrailAdmin(g.handleGetBudgetPool))
	mux.HandleFunc("GET /admin/api/budget-pools/{group}/preview", g.guardrailAdmin(g.handleBudgetPoolPreview))
	mux.HandleFunc("GET /admin/api/budget-pools/{group}/use", g.guardrailAdmin(g.handleSharedLimitUse))
	mux.HandleFunc("PUT /admin/api/budget-pools/{group}", g.guardrailAdmin(g.handlePutBudgetPool))
	mux.HandleFunc("PUT /admin/api/groups/{group}/members", g.guardrailAdmin(g.handlePutGroupMembers))
	mux.HandleFunc("GET /admin/api/people/{user}/models", g.memberKeysAdmin(g.handleMemberModels))
	mux.HandleFunc("GET /admin/api/people/{user}/keys", g.memberKeysAdmin(g.handleAdminPersonKeys))
	mux.HandleFunc("POST /admin/api/people/{user}/keys/{id}/revoke", g.memberKeysAdmin(g.handleAdminRevokePersonKey))
	mux.HandleFunc("POST /admin/api/people/{user}/sign-out", g.memberKeysAdmin(g.handleAdminSignOutPerson))
	mux.HandleFunc("GET /admin/api/people/{user}/sign-ins", g.memberKeysAdmin(g.handleAdminSignIns))
	mux.HandleFunc("POST /admin/api/people/{user}/sign-ins/{id}/end", g.memberKeysAdmin(g.handleAdminEndSignIn))
	mux.HandleFunc("POST /admin/api/people/{user}/offboard", g.admin(g.handleOffboard))
	mux.HandleFunc("POST /admin/api/people/{user}/restore", g.admin(g.handleRestore))
	mux.HandleFunc("GET /admin/api/drift", g.admin(g.handleDrift))
	mux.HandleFunc("POST /admin/api/drift/{plugin}/{tool}", g.admin(g.handleApproveDrift))
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		mux.HandleFunc(m+" /admin/api/", g.admin(http.NotFound))
	}

	g.registerMgmtV1Routes(mux)

	if g.servesDataPlane() {
		mux.HandleFunc("GET /v1/skills", g.dataPlaneAuth(g.handleSkills))
		mux.HandleFunc("GET /v1/skills.tar.gz", g.dataPlaneAuth(g.withHeaderBilling(g.handleSkillsArchive)))
		pull := g.handlePullScript
		if g.PublicDemo != nil {
			pull = g.dataPlaneAuth(pull)
		}
		mux.HandleFunc("GET /v1/skills/pull.sh", pull)
		mux.HandleFunc("GET /v1/skills/{id}", g.dataPlaneAuth(g.withHeaderBilling(g.handleSkill)))
		mux.HandleFunc("GET /v1/skills/{id}/files/{path...}", g.dataPlaneAuth(g.withHeaderBilling(g.handleSkillFile)))
		for _, m := range []string{"GET", "POST"} {
			mux.HandleFunc(m+" /v1/", g.dataPlaneAuth(http.NotFound))
		}
	}

	mux.Handle("GET /", portalHandler())
	if g.PublicDemo != nil {
		return g.withExtSnapshot(g.publicHandler(mux))
	}
	return g.logRequests(g.withExtSnapshot(g.recordSource(limitRequestBodies(g.setupGate(g.rejectGeminiQueryKeyHandler(mux))))))
}

func isModelPath(path string) bool { return strings.HasPrefix(path, "/v1/") || isGeminiPath(path) }

func logRequests(h http.Handler) http.Handler {
	return (*Gateway)(nil).logRequests(h)
}

func (g *Gateway) logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ctx, binding := withResponseBinding(r.Context(), w.Header())
		binding.locale = negotiateServerLocale(r.Header.Get("Accept-Language"))
		sw := &statusWriter{ResponseWriter: w, status: 200, errorLang: binding.locale, modelAPI: isModelPath(r.URL.Path), binding: binding}
		r = g.measureUpload(sw, r.WithContext(ctx))
		h.ServeHTTP(sw, r)
		binding.markWritten()
		if r.URL.Path != "/healthz" && r.URL.Path != "/readyz" {
			path := r.URL.Path
			if _, public := w.(*demoWriter); public {
				// The shared log needs only the route, never visitor-supplied path values.
				_, path, _ = strings.Cut(r.Pattern, " ")
			} else if isGeminiPath(path) && secretInText(path) != nil {
				path = "/v1beta/models/{model}"
			}
			attrs := []any{"method", r.Method, "path", path, "status", sw.status, "ms", time.Since(start).Milliseconds(),
				"request_id", sw.Header().Get("X-Tollarch-Request-Id")}
			if u := meter.UploadFrom(r.Context()); u != nil {
				attrs = append(attrs, "body_bytes", u.Bytes, "upload_ms", u.MS)
			}
			slog.Info("http", attrs...)
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	status    int
	errorLang string
	modelAPI  bool
	binding   *responseBinding
}

func (s *statusWriter) WriteHeader(code int) {
	if s.modelAPI {
		completeRetryAdvice(s.Header(), code)
	}
	s.binding.markWritten()
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(p []byte) (int, error) {
	s.binding.markWritten()
	return s.ResponseWriter.Write(p)
}
func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// --- capability listing (shared by portal, /v1/models and MCP) ---

// Capability is one thing the caller can see in the catalog.
type Capability struct {
	ID          string         `json:"id"`
	Kind        string         `json:"kind"`
	Name        string         `json:"name"`
	Plugin      string         `json:"plugin"`
	Available   bool           `json:"available"`
	Missing     []string       `json:"missing_secrets,omitempty"`
	Entitled    bool           `json:"entitled"`
	Limits      []access.Limit `json:"limits,omitempty"`
	Credential  string         `json:"credential,omitempty"`
	Connected   *bool          `json:"connected,omitempty"`
	Description string         `json:"description,omitempty"`

	// Details shown in the portal.
	Provider         string              `json:"provider,omitempty"` // models: who serves it
	Model            string              `json:"model,omitempty"`    // models: name without the provider
	ClaudeCode       bool                `json:"claude_code,omitempty"`
	CodexWebSearch   bool                `json:"codex_web_search,omitempty"`
	ClientProtocols  []string            `json:"client_protocols,omitempty"`
	ModelProfile     *memberModelProfile `json:"model_profile,omitempty"`
	Priority         int                 `json:"priority,omitempty"`
	Context          int                 `json:"context,omitempty"`
	Prices           []PriceLine         `json:"prices,omitempty"`
	Vendors          []Vendor            `json:"vendors,omitempty"` // tool categories, in the order Tollarch tries them
	Tools            []ToolInfo          `json:"tools,omitempty"`   // MCP servers
	DataLeavesRegion *bool               `json:"data_leaves_region,omitempty"`
	Egress           string              `json:"egress,omitempty"`
	Request          *access.Request     `json:"request,omitempty"` // the caller's latest access request

	fixedName bool // a name that the administrator points at a model
}

// PriceLine is one list price: per million tokens or per unit.
type PriceLine struct {
	Dim      string          `json:"dim"`
	Amount   float64         `json:"amount"`
	Per      string          `json:"per"` // mtok | unit
	Currency string          `json:"currency"`
	Tiers    []manifest.Tier `json:"tiers,omitempty"`
}

// Vendor is one plugin behind a capability category.
type Vendor struct {
	ID               string      `json:"id"`
	Name             string      `json:"name"`
	Available        bool        `json:"available"`
	Prices           []PriceLine `json:"prices,omitempty"`
	DataLeavesRegion *bool       `json:"data_leaves_region,omitempty"`
	Egress           string      `json:"egress,omitempty"`
}

// ToolInfo is one upstream MCP tool and whether the caller may use it.
type ToolInfo struct {
	Name    string `json:"name"`
	Group   string `json:"group"` // read | write | ...
	Allowed bool   `json:"allowed"`
	Held    bool   `json:"held,omitempty"` // changed upstream, hidden until reviewed; also while that cannot be read
}

func leaves(m *manifest.Manifest) *bool {
	if v, ok := m.Supply["data_leaves_region"].(bool); ok {
		return &v
	}
	return nil
}

func credentialOf(m *manifest.Manifest) string {
	if m.Credential == "" {
		return "org"
	}
	return m.Credential
}

// unitPrices lists the per-unit prices a non-model plugin declares.
func unitPrices(m *manifest.Manifest) []PriceLine {
	var out []PriceLine
	for _, md := range m.Meter {
		if md.Price.Currency == "" {
			continue
		}
		pl := PriceLine{Dim: md.Dim, Amount: md.Price.PerUnit, Per: "unit", Currency: md.Price.Currency, Tiers: md.Price.Tiers}
		if len(pl.Tiers) > 0 {
			pl.Amount = pl.Tiers[0].PerUnit
		}
		out = append(out, pl)
	}
	return out
}

func (g *Gateway) modelPrices(m *manifest.Manifest, model string) ([]PriceLine, int) {
	rates, currency, contextSize := pricing.ModelRates(m, g.Catalog, model)
	var lines []PriceLine
	for _, dim := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"} {
		if rate, known := rates[dim]; known {
			lines = append(lines, PriceLine{Dim: dim, Amount: rate, Per: "mtok", Currency: currency})
		}
	}
	return lines, contextSize
}

func (g *Gateway) modelIDs(m *manifest.Manifest) []string {
	ids := m.ModelList()
	if ids == nil && m.Catalog != nil && m.Catalog.Source == "models.dev" {
		ids = g.Catalog.Models(m.Provider())
	}
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = m.Provider() + "/" + id
	}
	return out
}

// Capabilities lists what exists, marking what p may use.
func (g *Gateway) Capabilities(ctx context.Context, p *access.Principal) []Capability {
	out := []Capability{}
	seenCat := map[string]bool{}
	latest := map[string]access.Request{}
	for _, r := range g.Access.Requests(p.User, "") {
		if _, ok := latest[r.Capability]; !ok {
			latest[r.Capability] = r
		}
	}
	unsaved := map[string]bool{} // read before the saved changes, as in toolHeld
	for _, t := range g.unsaved.of("") {
		unsaved[t.key] = true
	}
	drifted, driftErr := g.Access.Drifted(ctx)
	for _, m := range g.Plugins() {
		miss := m.MissingSecrets()
		switch m.Kind {
		case manifest.KindModel:
			for _, id := range g.modelIDs(m) {
				cid := "model:" + id
				name := strings.TrimPrefix(id, m.Provider()+"/")
				prices, contextSize := g.modelPrices(m, name)
				protocols := modelClientProtocols(m.Upstream.Protocol, len(miss) == 0 && model.CheckProxyProfile(m.ProxyProfile) == nil)
				entitled := g.Access.Entitled(p, cid)
				var profile *memberModelProfile
				if entitled && len(protocols) > 0 && g.Catalog != nil && m.Catalog != nil && m.Catalog.Source == "models.dev" {
					if record, ok := g.Catalog.Lookup(m.Provider(), name); ok {
						profile = memberProfile(&record, nil)
					}
				}
				out = append(out, Capability{ID: cid, Kind: "model", Name: id, Plugin: m.ID, Available: len(protocols) > 0, ClientProtocols: protocols, ClaudeCode: len(protocols) > 0 && m.Upstream.Protocol == "anthropic", CodexWebSearch: len(protocols) > 0 && g.routeSupportsCodexWebSearch(candidate{id: cid, m: m, upstream: name, providerID: m.Provider()}), Missing: miss,
					Entitled: entitled, ModelProfile: profile, Limits: g.Access.Limits(p, cid), Credential: credentialOf(m),
					Provider: m.Provider(), Model: name, Priority: m.Priority, Context: contextSize, Prices: prices,
					DataLeavesRegion: leaves(m), Egress: m.SupplyString("egress")})
			}
		case manifest.KindTool:
			cat := m.CategoryName()
			cid := "tool:" + cat
			if seenCat[cid] {
				continue
			}
			seenCat[cid] = true
			vendors := g.Router.Vendors(g.Plugins(), cat)
			var names []string
			for _, v := range vendors {
				names = append(names, v.ID)
			}
			c := Capability{ID: cid, Kind: "tool", Name: cat, Plugin: strings.Join(names, ", "), Available: len(vendors) > 0,
				Entitled: g.Access.Entitled(p, cid), Limits: g.Access.Limits(p, cid), Description: "Vendors in order: " + strings.Join(names, " → "), Credential: "org"}
			var all []*manifest.Manifest
			for _, x := range g.Plugins() {
				if x.Kind == manifest.KindTool && x.CategoryName() == cat {
					all = append(all, x)
				}
			}
			sort.SliceStable(all, func(i, j int) bool { return all[i].Priority > all[j].Priority })
			for _, x := range all {
				v := Vendor{ID: x.ID, Name: x.Name, Available: len(x.MissingSecrets()) == 0, Prices: unitPrices(x), DataLeavesRegion: leaves(x), Egress: x.SupplyString("egress")}
				c.Vendors = append(c.Vendors, v)
				if v.Available && v.DataLeavesRegion != nil && *v.DataLeavesRegion {
					c.DataLeavesRegion = v.DataLeavesRegion
				}
			}
			sort.SliceStable(c.Vendors, func(i, j int) bool { return c.Vendors[i].Available && !c.Vendors[j].Available })
			out = append(out, c)
		case manifest.KindMCP:
			cid := "mcp:" + m.ID
			c := Capability{ID: cid, Kind: "mcp", Name: m.Name, Plugin: m.ID, Available: len(miss) == 0, Missing: miss,
				Entitled: g.Access.Entitled(p, cid), Limits: g.Access.Limits(p, cid), Credential: credentialOf(m),
				Prices: unitPrices(m), DataLeavesRegion: leaves(m), Egress: m.SupplyString("egress")}
			if m.Credential == "per_user_oauth" {
				ok := g.Access.VaultToken(m.ID, p.User) != ""
				c.Connected = &ok
			}
			held := g.Access.ToolGroups(p, m.ID)
			for group, names := range m.Tools {
				for _, n := range names {
					key := pinKey(m.ID, n)
					_, h := drifted[key]
					if !h && unsaved[key] {
						_, h = g.toolHeld(ctx, key)
					}
					c.Tools = append(c.Tools, ToolInfo{Name: n, Group: group, Allowed: c.Entitled && held[group], Held: h || driftErr != nil})
				}
			}
			sort.Slice(c.Tools, func(i, j int) bool {
				if c.Tools[i].Group != c.Tools[j].Group {
					return c.Tools[i].Group < c.Tools[j].Group
				}
				return c.Tools[i].Name < c.Tools[j].Name
			})
			out = append(out, c)
		case manifest.KindSkill:
			cid := "skill:" + m.ID
			c := Capability{ID: cid, Kind: "skill", Name: m.Name, Plugin: m.ID, Entitled: g.Access.Entitled(p, cid)}
			if sk := g.skill(m.ID); sk != nil {
				c.Available, c.Description = true, sk.Description
			} else {
				c.Missing = []string{"path: " + m.Path}
			}
			out = append(out, c)
		default:
			out = append(out, Capability{ID: m.Kind + ":" + m.ID, Kind: m.Kind, Name: m.Name, Plugin: m.ID, Description: "not implemented in this demo"})
		}
	}
	out = append(out, g.channelCapabilities(p)...)
	for i := range out {
		if r, ok := latest[out[i].ID]; ok && !(out[i].Entitled && r.Status == "approved") {
			r := r
			out[i].Request = &r
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// checkBudget fails when a caller has no headroom under any effective limit.
func (g *Gateway) checkBudget(ctx context.Context, p *access.Principal) error {
	return g.withQuotaPolicy(ctx, p, func(tx access.QuotaTx, policy quotaPolicy) error {
		now := g.router().nowTime()
		if len(policy.limits) > 0 {
			if tx == nil || !g.Ledger.HasStore() {
				return errLedgerUnavailable
			}
			err := quota.CheckAvailableInTx(ctx, tx, p.User, now, policy.calendar, policy.limits, policy.rates)
			if err != nil && !errors.Is(err, access.ErrBudget) && !errors.Is(err, quota.ErrMissingExchangeRate) {
				return errLedgerUnavailable
			}
			if err != nil {
				return err
			}
		}
		_, err := g.checkScopedKeyAndSharedPoolsTx(ctx, tx, &Call{Principal: p, Started: now}, "USD", func() (int64, error) { return 0, nil }, policy)
		if err != nil && !errors.Is(err, access.ErrBudget) && !errors.Is(err, quota.ErrMissingExchangeRate) {
			return errLedgerUnavailable
		}
		return err
	})
}

// Budget is one monthly cap and what has been spent against it.
type Budget struct {
	Currency        string  `json:"currency"`
	Limit           float64 `json:"limit"`
	Spent           float64 `json:"spent"`
	PendingCostRows int     `json:"pending_cost_rows"`
}

func (g *Gateway) budgets(ctx context.Context, p *access.Principal) ([]Budget, error) {
	spend, err := g.memberSpend(ctx, p.User, g.spendMonthAt(ctx, g.router().nowTime()))
	if err != nil {
		return nil, err
	}
	spent := spend.Summary()
	var rates map[string]float64
	if settings, sErr := g.currentQuotaSettings(ctx); sErr == nil {
		rates = settings.ExchangeRates
	}
	var out []Budget
	for cur, lim := range g.Access.Budgets(p) {
		out = append(out, Budget{Currency: cur, Limit: lim, Spent: convertCostMapToCurrency(spent.Cost, cur, rates), PendingCostRows: spent.PendingCostRows})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Currency < out[j].Currency })
	return out, nil
}
