// Package access answers who is calling, what they may use, and how much is left.
package access

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

// Principal is the authenticated caller.
type Principal struct {
	User      string   `json:"user"`
	Name      string   `json:"name"`
	Email     string   `json:"email,omitempty"`
	Groups    []string `json:"groups"`
	KeyID     string   `json:"key_id,omitempty"`
	KeyName   string   `json:"key_name,omitempty"`
	KeyPrefix string   `json:"-"`
	Admin     bool     `json:"admin"`
	Kind      string   `json:"kind,omitempty"`

	KeyAllowedModels     []string `json:"-"`
	KeySubBudgetMicros   *int64   `json:"-"`
	KeySubBudgetCurrency string   `json:"-"`

	adminCredential           bool
	primaryBillingGroup       string
	primaryBillingGroupLoaded bool
	oidcAdminChecked          bool
	oidcAdmin                 bool
}

// CachedPrimaryBillingGroup reports the principal's primary billing group when
// it was already loaded alongside authentication.
func (p *Principal) CachedPrimaryBillingGroup() (string, bool) {
	if p == nil || !p.primaryBillingGroupLoaded {
		return "", false
	}
	return p.primaryBillingGroup, true
}

// CanAdminister requires both the admin role and a session or configured
// credential. Personal keys retain their owner's role for data-plane access.
func (p *Principal) CanAdminister() bool {
	return p.Admin && p.adminCredential
}

const (
	PrincipalKindService = "service"

	// 16 个纯辅音字符表，用于静态 key 稳定编号编码，避免数字与元音触发敏感词或子串误命中。
	configuredKeyIDAlphabet = "bcdfghjklmnpqrst"
)

// configuredKeyID 为配置中的静态 key 派生跨重启稳定、带域分隔且不可逆的标识编号。
func configuredKeyID(user, rawKey string) string {
	mac := hmac.New(sha256.New, []byte("tollarch/configured-key-id/v1"))
	_, _ = mac.Write([]byte(user))
	_, _ = mac.Write([]byte{0})
	_, _ = mac.Write([]byte(rawKey))
	sum := mac.Sum(nil)
	var out [4 + 16]byte
	copy(out[:4], "cfg_")
	for i := 0; i < 8; i++ {
		out[4+2*i] = configuredKeyIDAlphabet[sum[i]>>4]
		out[4+2*i+1] = configuredKeyIDAlphabet[sum[i]&0x0f]
	}
	return string(out[:])
}

// maskConfiguredKeyPrefix 为配置静态 key 构造仅含前导掩码字符的安全显示前缀，绝不暴露明文后缀。
func maskConfiguredKeyPrefix(raw string) string {
	n := len(raw)
	switch {
	case n <= 4:
		return "…"
	case n <= 10:
		return raw[:2] + "…"
	case HasPersonalKeyPrefix(raw) && n > 12:
		return raw[:12] + "…"
	default:
		return raw[:min(8, n/2)] + "…"
	}
}

// LedgerKind leaves historical human and configured-key attribution unchanged.
func (p *Principal) LedgerKind() *string {
	if p.Kind == "" {
		return nil
	}
	return &p.Kind
}

// Errors returned by checks; the HTTP layer maps them to status codes.
var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrNotEntitled     = errors.New("not entitled")
	ErrQuota           = errors.New("quota exhausted")
	ErrBudget          = errors.New("budget exhausted")

	// ErrStoreUnreadable says that saved accounts or keys could not be read. The
	// request is refused, but nothing is known against the caller: the same key may
	// be good a moment later. Only an answer of the store is ErrUnauthenticated.
	ErrStoreUnreadable = errors.New("saved accounts and keys cannot be read")
)

// unreadable logs why a lookup failed. The error it returns ends up in answers and
// request records, so it carries no detail of the database.
func unreadable(lookup string, err error) error {
	if !errors.Is(err, context.Canceled) {
		slog.Error("saved accounts and keys cannot be read", "lookup", lookup, "error", err)
	}
	return ErrStoreUnreadable
}

// Service holds identity, entitlements and quota state.
type Service struct {
	mu     sync.RWMutex
	cfg    *config.Config
	keys   map[string]config.Key
	usage  map[string]float64 // day|user|pattern|dim -> used
	now    func() time.Time
	globRe sync.Map
	store  *store
}

// New builds the service from configuration.
func New(cfg *config.Config) *Service {
	s := &Service{cfg: cfg, usage: map[string]float64{}, now: time.Now}
	s.keys = map[string]config.Key{}
	for _, k := range cfg.Keys {
		if k.Key != "" {
			s.keys[k.Key] = k
		}
	}
	return s
}

// BearerKey 按顺序从 Authorization、x-api-key 或 x-goog-api-key 请求头提取网关密钥。
func BearerKey(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(h), "bearer ") {
		if k := strings.TrimSpace(h[7:]); k != "" {
			return k
		}
	}
	if k := strings.TrimSpace(r.Header.Get("x-api-key")); k != "" {
		return k
	}
	// 仅从请求头读取 Gemini 密钥，严禁解析 URL 查询参数 ?key=（INV-07 / S1）。
	if k := strings.TrimSpace(r.Header.Get("x-goog-api-key")); k != "" {
		return k
	}
	return ""
}

// Authenticate resolves a gateway key to a principal.
func (s *Service) Authenticate(key string) (*Principal, error) {
	p, _, err := s.authenticateKey(key, nil, true, false, "")
	return p, err
}

// AuthenticateRequest validates the request key and records its use.
func (s *Service) AuthenticateRequest(r *http.Request) (*Principal, error) {
	if r == nil {
		return nil, ErrUnauthenticated
	}
	p, _, err := s.authenticateKey(BearerKey(r), r, true, false, "")
	return p, err
}

// AuthenticateRequestWithBilling validates the request key, records its use,
// and opportunistically loads the principal's primary billing group in the same query.
func (s *Service) AuthenticateRequestWithBilling(r *http.Request) (*Principal, error) {
	if r == nil {
		return nil, ErrUnauthenticated
	}
	p, _, err := s.authenticateKey(BearerKey(r), r, true, true, "")
	return p, err
}

// RevalidateRequest checks the request key against current access and IP
// restrictions without recording another use.
func (s *Service) RevalidateRequest(r *http.Request) (*Principal, error) {
	if r == nil {
		return nil, ErrUnauthenticated
	}
	p, _, err := s.authenticateKey(BearerKey(r), r, false, false, "")
	return p, err
}

// RevalidateRequestForCapability revalidates the request key and evaluates
// BaseEntitled for capability in the same database read without recording key use.
func (s *Service) RevalidateRequestForCapability(r *http.Request, capability string) (*Principal, bool, error) {
	if r == nil {
		return nil, false, ErrUnauthenticated
	}
	return s.authenticateKey(BearerKey(r), r, false, false, capability)
}

// AuthenticatePersonalRead authenticates a stored personal member key (tla_...)
// for read-only member status, usage, and model queries without elevating to
// admin rights or overwriting the key's last_client telemetry.
func (s *Service) AuthenticatePersonalRead(r *http.Request) (*Principal, error) {
	if r == nil {
		return nil, ErrUnauthenticated
	}
	key := BearerKey(r)
	if key == "" {
		return nil, ErrUnauthenticated
	}
	if !HasPersonalKeyPrefix(key) {
		return nil, ErrNotEntitled
	}
	if !ValidateKeyFormat(key) {
		return nil, ErrUnauthenticated
	}
	sk, row, err := s.loadStoredKeyAndPrincipal(key, false, "")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(sk.IPAllowlistCIDR) != "" && !sk.AllowsIP(s.ClientIP(r)) {
		return nil, ErrUnauthenticated
	}
	if sk.kind == PrincipalKindService {
		return nil, ErrNotEntitled
	}
	p, err := s.principalFromJoinedRow(sk.User, sk.Name, false, false, row)
	if err != nil {
		return nil, err
	}
	s.recordStoredKeyUse(sk.ID, "", "", false)
	p.adminCredential = false
	attachStoredKeyScope(p, sk)
	return p, nil
}

func attachStoredKeyScope(p *Principal, sk StoredKey) {
	if p == nil {
		return
	}
	p.KeyID = sk.ID
	p.KeyPrefix = sk.Prefix
	if len(sk.AllowedModels) > 0 {
		p.KeyAllowedModels = slices.Clone(sk.AllowedModels)
	}
	if sk.SubBudgetMicros != nil {
		v := *sk.SubBudgetMicros
		p.KeySubBudgetMicros = &v
		cur := strings.ToUpper(strings.TrimSpace(sk.SubBudgetCurrency))
		if cur == "" {
			cur = "USD"
		}
		p.KeySubBudgetCurrency = cur
	}
}

func (s *Service) authenticateKey(key string, r *http.Request, recordUse, includeBillingGroup bool, capability string) (*Principal, bool, error) {
	if key == "" {
		return nil, false, ErrUnauthenticated
	}
	if HasPersonalKeyPrefix(key) && !ValidateKeyFormat(key) {
		return nil, false, ErrUnauthenticated
	}
	if HasIntegrationTokenPrefix(key) {
		return nil, false, ErrUnauthenticated
	}
	s.mu.RLock()
	for k, v := range s.keys {
		if subtle.ConstantTimeCompare([]byte(k), []byte(key)) == 1 {
			s.mu.RUnlock()
			row, err := s.loadActivePrincipalRow(v.User, includeBillingGroup, capability)
			if err != nil {
				return nil, false, err
			}
			p, err := s.principalFromJoinedRow(v.User, v.Name, false, false, row)
			if err != nil {
				return nil, false, err
			}
			p.adminCredential = true
			p.KeyID = configuredKeyID(v.User, k)
			p.KeyPrefix = maskConfiguredKeyPrefix(k)
			allowed := false
			if capability != "" {
				allowed = s.evalCapabilityFromRow(p, capability, row)
			}
			return p, allowed, nil
		}
	}
	s.mu.RUnlock()
	sk, row, err := s.loadStoredKeyAndPrincipal(key, includeBillingGroup, capability)
	if err != nil {
		return nil, false, err
	}
	var clientIP string
	if r != nil && (recordUse || strings.TrimSpace(sk.IPAllowlistCIDR) != "") {
		clientIP = s.ClientIP(r)
		if !sk.AllowsIP(clientIP) {
			return nil, false, ErrUnauthenticated
		}
	}
	p, err := s.principalFromJoinedRow(sk.User, sk.Name, sk.kind == PrincipalKindService, false, row)
	if err != nil {
		return nil, false, err
	}
	if recordUse {
		var userAgent string
		if r != nil {
			userAgent = r.UserAgent()
		}
		s.recordStoredKeyUse(sk.ID, clientIP, userAgent, r != nil)
	}
	attachStoredKeyScope(p, sk)
	allowed := false
	if capability != "" {
		allowed = s.evalCapabilityFromRow(p, capability, row)
	}
	return p, allowed, nil
}

// RecordedKeyPrincipal rechecks a recorded personal key's current data-plane
// permissions for inspection. It cannot authenticate a caller, confer console
// access, or update last use. Missing evidence (including a required IP) fails closed.
func (s *Service) RecordedKeyPrincipal(user, keyID, clientIP string) (*Principal, error) {
	if keyID == "" {
		return nil, ErrUnauthenticated
	}
	p, err := s.keyPrincipal(user, "")
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(keyID, "cfg_") {
		s.mu.RLock()
		defer s.mu.RUnlock()
		for raw, k := range s.keys {
			if k.User == user && configuredKeyID(user, raw) == keyID {
				p.KeyID = keyID
				return p, nil
			}
		}
	} else if k, ok := s.recordedPersonalKey(user, keyID); ok && k.AllowsIP(clientIP) {
		attachStoredKeyScope(p, k)
		return p, nil
	}
	return nil, ErrUnauthenticated
}

// PortalKeyName identifies a browser session in the ledger.
const PortalKeyName = "portal"

// PrincipalFor builds a principal for a known user (used after OIDC sign-in).
func (s *Service) PrincipalFor(user string) (*Principal, error) {
	p, _, err := s.principalFor(user, false, "")
	return p, err
}

// PrincipalForWithBilling builds a session principal and opportunistically
// loads the primary billing group in the same query.
func (s *Service) PrincipalForWithBilling(user string) (*Principal, error) {
	p, _, err := s.principalFor(user, true, "")
	return p, err
}

// PrincipalForCapability builds a session principal and evaluates BaseEntitled
// for capability in the same database read.
func (s *Service) PrincipalForCapability(user, capability string) (*Principal, bool, error) {
	return s.principalFor(user, false, capability)
}

func (s *Service) principalFor(user string, includeBillingGroup bool, capability string) (*Principal, bool, error) {
	row, err := s.loadActivePrincipalRow(user, includeBillingGroup, capability)
	if err != nil {
		return nil, false, err
	}
	p, err := s.principalFromJoinedRow(user, PortalKeyName, false, true, row)
	if err != nil {
		return nil, false, err
	}
	p.adminCredential = true
	if oidc := s.cfg.OIDC; oidc != nil && oidc.UserClaim == "sub" && user != "" && user == oidc.AdminSubject {
		p.Admin = true
	}
	allowed := false
	if capability != "" {
		allowed = s.evalCapabilityFromRow(p, capability, row)
	}
	return p, allowed, nil
}

// keyPrincipal is the person a personal or configured key belongs to.
func (s *Service) keyPrincipal(user, keyName string) (*Principal, error) {
	return s.activePrincipal(user, keyName, false)
}

// activePrincipal reads a person and the rights they have now. It is the one place
// that tells an unknown or disabled account from a store that cannot be read.
func (s *Service) activePrincipal(user, keyName string, session bool) (*Principal, error) {
	row, err := s.loadActivePrincipalRow(user, false, "")
	if err != nil {
		return nil, err
	}
	return s.principalFromJoinedRow(user, keyName, false, session, row)
}

func (s *Service) basePrincipal(user, keyName string, u config.User) *Principal {
	p := &Principal{User: user, Name: cmp.Or(personName(u, s.cfg.Users[user]), user), Email: u.Email, Groups: u.Groups, KeyName: keyName}
	for _, g := range u.Groups {
		if s.cfg.Groups[g].Admin {
			p.Admin = true
		}
	}
	return p
}

func (s *Service) glob(pattern string) *regexp.Regexp {
	if re, ok := s.globRe.Load(pattern); ok {
		return re.(*regexp.Regexp)
	}
	re := regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$")
	s.globRe.Store(pattern, re)
	return re
}

func (s *Service) isAdminPrincipal(p *Principal) bool {
	if p == nil || p.Kind == PrincipalKindService {
		return false
	}
	if p.Admin {
		return true
	}
	for _, g := range p.Groups {
		if s.cfg.Groups[g].Admin {
			return true
		}
	}
	if oidc := s.cfg.OIDC; oidc != nil {
		if oidc.UserClaim == "sub" && p.User != "" && p.User == oidc.AdminSubject {
			return true
		}
		if oidc.GroupsClaim != "" && len(oidc.AdminGroups) > 0 {
			if p.oidcAdminChecked {
				return p.oidcAdmin
			}
			if st := s.activeStore(); st != nil {
				claims, err := readOIDCGroupClaims(context.Background(), st.sql.readDB(), p.User)
				if err == nil {
					_, admin, _ := s.mapOIDCGroups(claims)
					if admin {
						return true
					}
				}
			}
		}
	}
	return false
}

// BaseEntitled reports whether the principal's groups or personal grants allow
// capability, independent of per-key model narrowing.
func (s *Service) BaseEntitled(p *Principal, capability string) bool {
	if p == nil {
		return false
	}
	if strings.HasPrefix(capability, "model:managed/") && s.isAdminPrincipal(p) {
		return true
	}
	for _, g := range p.Groups {
		if s.configAllows(g, capability) {
			return true
		}
	}
	return s.storedGrantApplies(p, capability)
}

// Entitled reports whether any of the principal's groups, or a grant to the
// person, allows the capability, narrowed by any scoped API key model allowlist.
// Capability IDs look like "model:deepseek/deepseek-chat", "tool:web-search", "mcp:mcp-feishu-docs".
func (s *Service) Entitled(p *Principal, capability string) bool {
	if !s.BaseEntitled(p, capability) {
		return false
	}
	if strings.HasPrefix(capability, "model:") && !p.AllowsModel(capability) {
		return false
	}
	return true
}

// ToolGroups returns the MCP tool groups (read, write) a principal holds for a plugin.
func (s *Service) ToolGroups(p *Principal, plugin string) map[string]bool {
	out := map[string]bool{}
	for _, g := range p.Groups {
		for _, tg := range s.cfg.Groups[g].Tools[plugin] {
			out[tg] = true
		}
	}
	return out
}

// Limit is one quota applying to a capability.
type Limit struct {
	Pattern string  `json:"pattern"`
	Dim     string  `json:"dim"`
	PerDay  float64 `json:"per_day"`
	Used    float64 `json:"used"`
}

// dailyLimits retains equal winners with different counter keys as an
// ambiguity for callers that need to prove continuity between capabilities.
func (s *Service) dailyLimits(p *Principal, capability string) (map[string]Limit, map[string]bool) {
	best := map[string]Limit{}
	var tied map[string]bool
	for _, g := range p.Groups {
		for pat, dims := range s.cfg.Groups[g].Quota {
			if !s.glob(pat).MatchString(capability) {
				continue
			}
			for dim, lim := range dims {
				if cur, ok := best[dim]; !ok || lim > cur.PerDay {
					best[dim] = Limit{Pattern: pat, Dim: dim, PerDay: lim}
					delete(tied, dim)
				} else if lim == cur.PerDay && pat != cur.Pattern {
					if tied == nil {
						tied = map[string]bool{}
					}
					tied[dim] = true
				}
			}
		}
	}
	return best, tied
}

// KeepsDailyQuotas checks counter identity, not a snapshot of today's
// usage. A proxy may have consumed its local allowance while the reviewing
// server has seen no requests. New dimensions can only restrict access.
func (s *Service) KeepsDailyQuotas(p *Principal, old, next string) bool {
	if old == next {
		return true
	}
	before, oldTies := s.dailyLimits(p, old)
	after, newTies := s.dailyLimits(p, next)
	for dim, existing := range before {
		updated, ok := after[dim]
		if !ok || oldTies[dim] || newTies[dim] ||
			updated.Pattern != existing.Pattern || updated.PerDay > existing.PerDay {
			return false
		}
	}
	return true
}

// Limits lists quotas that apply to a capability for a principal. When several
// groups limit the same dimension, the most generous limit wins.
func (s *Service) Limits(p *Principal, capability string) []Limit {
	best, _ := s.dailyLimits(p, capability)
	day := s.now().UTC().Format("2006-01-02")
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Limit, 0, len(best))
	for _, l := range best {
		l.Used = s.usage[day+"|"+p.User+"|"+l.Pattern+"|"+l.Dim]
		out = append(out, l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dim < out[j].Dim })
	return out
}

// Budgets returns the monthly spend caps per currency. When several groups set
// one for the same currency, the most generous wins.
func (s *Service) Budgets(p *Principal) map[string]float64 {
	out := map[string]float64{}
	for _, g := range p.Groups {
		for cur, lim := range s.cfg.Groups[g].Budget {
			if lim > out[cur] {
				out[cur] = lim
			}
		}
	}
	return out
}

// Check fails when any applicable quota is already used up.
func (s *Service) Check(p *Principal, capability string) error {
	for _, l := range s.Limits(p, capability) {
		if l.Used >= l.PerDay {
			return fmt.Errorf("%w: %s %.0f/%.0f per day", ErrQuota, l.Dim, l.Used, l.PerDay)
		}
	}
	return nil
}

// Consume records actual usage against every applicable quota.
func (s *Service) Consume(p *Principal, capability string, dims map[string]float64) {
	limits := s.Limits(p, capability)
	day := s.now().UTC().Format("2006-01-02")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range limits {
		if q, ok := dims[l.Dim]; ok {
			s.usage[day+"|"+p.User+"|"+l.Pattern+"|"+l.Dim] += q
		}
	}
}

// VaultToken returns a user's stored token for a plugin (demo vault).
func (s *Service) VaultToken(plugin, user string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Vault[plugin][user]
}

// SetVaultToken stores a user's token for a plugin in memory.
func (s *Service) SetVaultToken(plugin, user, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.Vault == nil {
		s.cfg.Vault = map[string]map[string]string{}
	}
	if s.cfg.Vault[plugin] == nil {
		s.cfg.Vault[plugin] = map[string]string{}
	}
	if token == "" {
		delete(s.cfg.Vault[plugin], user)
		return
	}
	s.cfg.Vault[plugin][user] = token
}

// InsertAttemptIntent forwards pre-egress attempt intent logging to the attached Store.
func (s *Service) InsertAttemptIntent(ctx context.Context, intent AttemptIntent) (string, error) {
	st := s.Store()
	if st == nil {
		return "", ErrNoStore
	}
	return st.InsertAttemptIntent(ctx, intent)
}

// SettleAttempt forwards synchronous attempt settlement to the attached Store.
func (s *Service) SettleAttempt(ctx context.Context, settlement AttemptSettlement) error {
	st := s.Store()
	if st == nil {
		return ErrNoStore
	}
	return st.SettleAttempt(ctx, settlement)
}

// QueryUsageHistory forwards ledger event queries to the attached Store.
func (s *Service) QueryUsageHistory(ctx context.Context, filter UsageFilter) ([]LedgerEvent, error) {
	st := s.Store()
	if st == nil {
		return nil, ErrNoStore
	}
	return st.QueryUsageHistory(ctx, filter)
}

// InsertAuditEvent forwards audit event persistence to the attached Store.
func (s *Service) InsertAuditEvent(ctx context.Context, ev AuditEvent) (string, error) {
	st := s.Store()
	if st == nil {
		return "", ErrNoStore
	}
	return st.InsertAuditEvent(ctx, ev)
}

// QueryAuditEvents forwards audit log queries to the attached Store.
func (s *Service) QueryAuditEvents(ctx context.Context, query AuditQuery) ([]AuditEvent, error) {
	st := s.Store()
	if st == nil {
		return nil, ErrNoStore
	}
	return st.QueryAuditEvents(ctx, query)
}

// EachAuditEvent visits the audit events matching query, newest first.
func (s *Service) EachAuditEvent(ctx context.Context, query AuditQuery, visit func(AuditEvent)) error {
	st := s.activeStore()
	if st == nil || st.sql == nil {
		return ErrNoStore
	}
	return st.sql.EachAuditEvent(ctx, query, visit)
}

// CountAuditEvents returns the total number of audit events matching query.
func (s *Service) CountAuditEvents(ctx context.Context, query AuditQuery) (int, error) {
	st := s.activeStore()
	if st == nil || st.sql == nil {
		return 0, ErrNoStore
	}
	return st.sql.CountAuditEvents(ctx, query)
}
