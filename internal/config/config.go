// Package config loads the gateway configuration file.
package config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/caoergou/tollarch/internal/envyaml"
)

// Config is the whole gateway configuration.
type Config struct {
	Profile             string   `yaml:"profile"`
	Listen              string   `yaml:"listen"`
	PublicURL           string   `yaml:"public_url"`
	PublicURLConfigured bool     `yaml:"-"`
	PluginDirs          []string `yaml:"plugin_dirs"`
	OptionalPluginDirs  []struct {
		Path       string   `yaml:"path"`
		WhenAnyEnv []string `yaml:"when_any_env"`
	} `yaml:"optional_plugin_dirs"`
	Database   string `yaml:"database"`    // SQLite file path or database URL (sqlite://, postgres://, postgresql://)
	CatalogURL string `yaml:"catalog_url"` // models.dev api.json; "off" to disable
	Timezone   string `yaml:"timezone"`
	// ExchangeRates gives USD per unit of a foreign currency, e.g. {CNY: 0.14}.
	ExchangeRates map[string]float64           `yaml:"exchange_rates"`
	Users         map[string]User              `yaml:"users"`
	Keys          []Key                        `yaml:"keys"`
	Groups        map[string]Group             `yaml:"groups"`
	Vault         map[string]map[string]string `yaml:"vault"` // plugin -> user -> token (demo vault)
	OIDC          *OIDC                        `yaml:"oidc"`
	// ModelAliases maps model names without a provider (what Claude Code or an
	// OpenAI SDK sends, e.g. "claude-sonnet-4-5") to provider/model IDs. Keys may use *.
	ModelAliases map[string]string `yaml:"model_aliases"`
	// TrustedProxies 声明允许读取转发头的可信反向代理 IP 或 CIDR 列表。
	TrustedProxies []string `yaml:"trusted_proxies"`
	// IPRetentionDays is how long the source IPs of requests, and sign-ins with theirs, are kept. Read it with IPRetention.
	IPRetentionDays *int `yaml:"ip_retention_days"`
	// Archive controls the opt-in ARC0 request/response archive plugin (strictly disabled by default; INV-08).
	Archive *ArchiveConfig `yaml:"archive"`
	// Upload configures progress-based request body read timeouts for slow links.
	Upload *UploadConfig `yaml:"upload"`
	// HostedSearch configures bounded pessimistic spend holds for provider-hosted web search tools.
	HostedSearch       *HostedSearchConfig `yaml:"hosted_search"`
	publicURLDefaulted bool
}

// Defaults and bounds for progress-based request body upload timeouts.
const (
	DefaultUploadMinBytesPerSec = 4096
	MinUploadMinBytesPerSec     = 1024
	MaxUploadMinBytesPerSec     = 100 << 20
	DefaultUploadMaxDuration    = 15 * time.Minute
	MinUploadMaxDuration        = 5 * time.Second
	MaxUploadMaxDuration        = time.Hour
)

// Defaults and bounds for bounded pessimistic hosted web search holds.
const (
	DefaultHostedSearchCap           = 8
	DefaultHostedSearchUnboundedCap  = 10
	MinHostedSearchCap               = 1
	MaxHostedSearchCap               = 100
	DefaultHostedSearchMaxCap        = 20
	DefaultHostedSearchContextBuffer = 8192
	MinHostedSearchContextBuffer     = 0
	MaxHostedSearchContextBuffer     = 262144
)

// HostedSearchConfig configures pessimistic reservation caps and context buffers
// for recognized priced provider-hosted web search tools under spending limits.
type HostedSearchConfig struct {
	DefaultCap                   *int   `yaml:"default_cap"`
	MaxCap                       *int   `yaml:"max_cap"`
	ContextBufferTokensPerSearch *int   `yaml:"context_buffer_tokens_per_search"`
	StrictZeroOverdraft          bool   `yaml:"strict_zero_overdraft"`
	strictZeroOverdraftRaw       string `yaml:"-"`
}

// UploadConfig configures progress-based deadlines for inbound model/upload bodies.
type UploadConfig struct {
	MinBytesPerSec *int   `yaml:"min_bytes_per_sec"`
	MaxDuration    string `yaml:"max_duration"`
}

// ArchiveScopeRule configures an opt-in archive tier for a group or key ID.
type ArchiveScopeRule struct {
	Group string `yaml:"group"`
	KeyID string `yaml:"key_id"`
	Tier  string `yaml:"tier"`
}

// ArchiveConfig configures opt-in ARC0 archiving onto a dedicated volume separate from database/keys.
type ArchiveConfig struct {
	Enabled           bool               `yaml:"enabled"`
	Dir               string             `yaml:"dir"`
	DefaultTier       string             `yaml:"default_tier"`
	RequiredBufferCap int                `yaml:"required_buffer_cap"`
	Rules             []ArchiveScopeRule `yaml:"rules"`
}

// User is a person known to Tollarch.
type User struct {
	Name   string   `yaml:"name"`
	Email  string   `yaml:"email"`
	Groups []string `yaml:"groups"`
}

// Key is a gateway key that belongs to a user.
type Key struct {
	Key  string `yaml:"key"`
	User string `yaml:"user"`
	Name string `yaml:"name"`
}

// Group grants capabilities, tool groups and daily quotas.
type Group struct {
	Admin bool                          `yaml:"admin"`
	Allow []string                      `yaml:"allow"` // capability patterns, e.g. "model:*", "tool:web-search", "mcp:mcp-feishu-docs"
	Tools map[string][]string           `yaml:"tools"` // mcp plugin -> tool groups (read, write)
	Quota map[string]map[string]float64 `yaml:"quota"` // capability pattern -> dim -> per-day limit
	// Budget caps what one person in the group may spend per calendar month
	// (UTC), per currency, e.g. {USD: 20, CNY: 100}. Exceeding it returns 402.
	Budget map[string]float64 `yaml:"budget"`
}

// OIDC enables sign-in to the portal with an identity provider. Optional in the demo.
type OIDC struct {
	Issuer        string            `yaml:"issuer"`
	ClientID      string            `yaml:"client_id"`
	ClientSecret  string            `yaml:"client_secret"`
	UserClaim     string            `yaml:"user_claim"`
	AdminSubject  string            `yaml:"admin_subject"`  // exact OIDC subject, granted administration in browser sessions
	DefaultGroups []string          `yaml:"default_groups"` // groups for people signing in for the first time
	SessionSecret string            `yaml:"session_secret"`
	Scopes        []string          `yaml:"scopes"`
	GroupsClaim   string            `yaml:"groups_claim"`
	GroupMap      map[string]string `yaml:"group_map"`
	AdminGroups   []string          `yaml:"admin_groups"`
}

// IsExactOIDCGroup 拒绝空名称和通配符；匹配时保留原有大小写与空白。
func IsExactOIDCGroup(name string) bool {
	return name != "" && !strings.ContainsAny(name, "*?[]")
}

// Builtin returns the configuration used when no file was selected.
func Builtin() (*Config, error) {
	data := os.Getenv("TOLLARCH_DATA_DIR")
	if data == "" {
		data = "/data"
	}
	database := filepath.Join(data, "tollarch.db")
	if os.Getenv("TOLLARCH_DATABASE_URL") == "" && os.Getenv("DATABASE_URL") == "" && os.Getenv("TOLLARCH_DATABASE") == "" {
		// A reused data volume must not silently start a second, empty ledger.
		legacy := filepath.Join(data, "portico.db")
		if _, err := os.Lstat(legacy); err == nil {
			if _, err := os.Lstat(database); err == nil {
				return nil, errors.New("both portico.db and tollarch.db exist: select the database explicitly")
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			database = legacy
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	c := Config{Profile: "selfhost", Listen: os.Getenv("TOLLARCH_LISTEN"), PublicURL: os.Getenv("TOLLARCH_PUBLIC_URL"), Database: database, CatalogURL: os.Getenv("TOLLARCH_CATALOG_URL"), OIDC: &OIDC{Issuer: os.Getenv("TOLLARCH_OIDC_ISSUER"), ClientID: os.Getenv("TOLLARCH_OIDC_CLIENT_ID"), ClientSecret: os.Getenv("TOLLARCH_OIDC_CLIENT_SECRET"), AdminSubject: os.Getenv("TOLLARCH_ADMIN_SUB"), SessionSecret: os.Getenv("TOLLARCH_SESSION_SECRET"), UserClaim: "sub", DefaultGroups: []string{"selfhost"}}, Groups: map[string]Group{"selfhost": {Allow: []string{"model:upstream/*"}}}}
	c.PublicURLConfigured = c.PublicURL != ""
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if c.PublicURL == "" {
		_, port, err := net.SplitHostPort(c.Listen)
		if err != nil {
			return nil, err
		}
		c.PublicURL = "http://localhost:" + port
	}
	if c.CatalogURL == "" {
		c.CatalogURL = "off"
	}
	c.OptionalPluginDirs = append(c.OptionalPluginDirs, struct {
		Path       string   `yaml:"path"`
		WhenAnyEnv []string `yaml:"when_any_env"`
	}{"/etc/tollarch/selfhost/plugins", []string{"TOLLARCH_UPSTREAM_MODEL", "TOLLARCH_UPSTREAM_BASE_URL", "TOLLARCH_SECRET_MODEL_UPSTREAM_API_KEY"}})
	c.defaults()
	return &c, c.validate()
}

// Load reads a YAML file with ${ENV} expansion.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := envyaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.PublicURLConfigured = c.PublicURL != ""
	c.defaults()
	return &c, c.validate()
}

func (c *Config) defaults() {
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if c.Listen == "" {
		c.Listen = ":8080"
	}
	if len(c.PluginDirs) == 0 && len(c.OptionalPluginDirs) == 0 {
		c.PluginDirs = []string{"plugins"}
	}
	for _, dir := range c.OptionalPluginDirs {
		for _, key := range dir.WhenAnyEnv {
			if os.Getenv(key) != "" {
				c.PluginDirs = append(c.PluginDirs, dir.Path)
				break
			}
		}
	}
	if c.CatalogURL == "" {
		c.CatalogURL = "https://models.dev/api.json"
	}
	if c.PublicURL == "" {
		c.publicURLDefaulted = true
		c.PublicURL = "http://localhost" + c.Listen
		if strings.HasPrefix(c.Listen, ":") {
			c.PublicURL = "http://localhost" + c.Listen
		}
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	for _, envKey := range []string{"TOLLARCH_DATABASE_URL", "DATABASE_URL", "TOLLARCH_DATABASE"} {
		if raw := strings.TrimSpace(os.Getenv(envKey)); raw != "" {
			c.Database = raw
			break
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_IP_RETENTION_DAYS")); raw != "" {
		days, _ := strconv.Atoi(raw) // validate refuses the 0 of a malformed value
		c.IPRetentionDays = &days
	}
	// 规范化 YAML 配置中的可信代理列表；若设置了非空环境变量则覆盖 YAML 列表并剔除空白项。
	for i, item := range c.TrustedProxies {
		c.TrustedProxies[i] = strings.TrimSpace(item)
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_TRUSTED_PROXIES")); raw != "" {
		var proxies []string
		for _, item := range strings.Split(raw, ",") {
			if tok := strings.TrimSpace(item); tok != "" {
				proxies = append(proxies, tok)
			}
		}
		if len(proxies) == 0 {
			c.TrustedProxies = []string{raw}
		} else {
			c.TrustedProxies = proxies
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_UPLOAD_MIN_BYTES_PER_SEC")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			v = -1 // validateUpload refuses malformed values
		}
		if c.Upload == nil {
			c.Upload = &UploadConfig{}
		}
		c.Upload.MinBytesPerSec = &v
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_UPLOAD_MAX_DURATION")); raw != "" {
		if c.Upload == nil {
			c.Upload = &UploadConfig{}
		}
		c.Upload.MaxDuration = raw
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_HOSTED_SEARCH_DEFAULT_CAP")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			v = -1 // validateHostedSearch refuses malformed values
		}
		if c.HostedSearch == nil {
			c.HostedSearch = &HostedSearchConfig{}
		}
		c.HostedSearch.DefaultCap = &v
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_HOSTED_SEARCH_MAX_CAP")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			v = -1 // validateHostedSearch refuses malformed values
		}
		if c.HostedSearch == nil {
			c.HostedSearch = &HostedSearchConfig{}
		}
		c.HostedSearch.MaxCap = &v
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_HOSTED_SEARCH_CONTEXT_BUFFER_TOKENS")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			v = -1 // validateHostedSearch refuses malformed values
		}
		if c.HostedSearch == nil {
			c.HostedSearch = &HostedSearchConfig{}
		}
		c.HostedSearch.ContextBufferTokensPerSearch = &v
	}
	if raw := strings.TrimSpace(os.Getenv("TOLLARCH_HOSTED_SEARCH_STRICT_ZERO_OVERDRAFT")); raw != "" {
		if c.HostedSearch == nil {
			c.HostedSearch = &HostedSearchConfig{}
		}
		b, err := strconv.ParseBool(raw)
		if err != nil {
			c.HostedSearch.strictZeroOverdraftRaw = raw
		} else {
			c.HostedSearch.StrictZeroOverdraft = b
			c.HostedSearch.strictZeroOverdraftRaw = ""
		}
	}
}

// parseTrustedProxyPrefix 校验并将单个 IP 或 CIDR 转为掩码对齐的前缀，IPv4-mapped IPv6 先做 Unmap。
func parseTrustedProxyPrefix(raw string) (netip.Prefix, error) {
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return netip.Prefix{}, fmt.Errorf("trusted_proxies entry must not be empty")
	}
	if strings.Contains(tok, "/") {
		p, err := netip.ParsePrefix(tok)
		if err != nil || !p.IsValid() {
			return netip.Prefix{}, fmt.Errorf("invalid trusted_proxies CIDR %q: %w", raw, err)
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			ip := p.Addr().Unmap()
			return netip.PrefixFrom(ip, p.Bits()-96).Masked(), nil
		}
		return p.Masked(), nil
	}
	ip, err := netip.ParseAddr(tok)
	if err != nil || !ip.IsValid() || ip.Zone() != "" {
		if err != nil {
			return netip.Prefix{}, fmt.Errorf("invalid trusted_proxies IP %q: %w", raw, err)
		}
		return netip.Prefix{}, fmt.Errorf("invalid trusted_proxies IP %q: zone is not allowed", raw)
	}
	ip = ip.Unmap()
	return netip.PrefixFrom(ip, ip.BitLen()), nil
}

// TrustedProxyPrefixes 返回已解析并归一化的可信代理网段前缀列表。
func (c *Config) TrustedProxyPrefixes() []netip.Prefix {
	if c == nil || len(c.TrustedProxies) == 0 {
		return nil
	}
	out := make([]netip.Prefix, 0, len(c.TrustedProxies))
	for _, entry := range c.TrustedProxies {
		if p, err := parseTrustedProxyPrefix(entry); err == nil {
			out = append(out, p)
		}
	}
	return out
}

const defaultIPRetentionDays = 90

// IPRetention is the number of days source IPs are kept.
func (c *Config) IPRetention() int {
	if c == nil || c.IPRetentionDays == nil {
		return defaultIPRetentionDays
	}
	return *c.IPRetentionDays
}

// ExplicitPublicURL 返回管理员显式配置的地址。
func (c *Config) ExplicitPublicURL() string {
	if c.publicURLDefaulted {
		return ""
	}
	return c.PublicURL
}

func (c *Config) BudgetLocation() (*time.Location, error) {
	return BudgetLocation(c.Timezone)
}

func BudgetLocation(zone string) (*time.Location, error) {
	if zone == "" {
		return time.UTC, nil
	}
	if zone == "Local" {
		return nil, fmt.Errorf("timezone requires an IANA name")
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", zone, err)
	}
	return loc, nil
}

func ValidateExchangeRates(rates map[string]float64) error {
	for currency, rate := range rates {
		if len(currency) != 3 || strings.Trim(currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || currency == "USD" || !(rate > 0) || math.IsInf(rate, 0) {
			return fmt.Errorf("exchange_rates requires uppercase non-USD currency codes and positive finite USD rates")
		}
	}
	return nil
}

func (c *Config) validate() error {
	for _, entry := range c.TrustedProxies {
		if _, err := parseTrustedProxyPrefix(entry); err != nil {
			return err
		}
	}
	if days := c.IPRetention(); days < 1 || days > 3650 {
		return fmt.Errorf("ip_retention_days requires a whole number of days from 1 to 3650")
	}
	if err := ValidateExchangeRates(c.ExchangeRates); err != nil {
		return err
	}
	if _, err := c.BudgetLocation(); err != nil {
		return err
	}
	if err := c.validateArchive(); err != nil {
		return err
	}
	if err := c.validateUpload(); err != nil {
		return err
	}
	if err := c.validateHostedSearch(); err != nil {
		return err
	}
	groupAdmin := false
	if oidc := c.OIDC; oidc != nil {
		if len(oidc.Scopes) > 0 && !slices.Contains(oidc.Scopes, "openid") {
			return fmt.Errorf("oidc.scopes requires openid")
		}
		groupAdmin = len(oidc.AdminGroups) > 0
		if oidc.GroupsClaim == "" && (groupAdmin || len(oidc.GroupMap) > 0) {
			return fmt.Errorf("oidc.group_map and oidc.admin_groups require oidc.groups_claim")
		}
		for name, group := range oidc.GroupMap {
			if !IsExactOIDCGroup(name) || !IsExactOIDCGroup(group) {
				return fmt.Errorf("oidc.group_map requires nonempty names without wildcards")
			}
			if _, ok := c.Groups[group]; !ok {
				return fmt.Errorf("oidc.group_map refers to an unknown Tollarch group")
			}
		}
		for _, name := range oidc.AdminGroups {
			if !IsExactOIDCGroup(name) {
				return fmt.Errorf("oidc.admin_groups requires nonempty names without wildcards")
			}
		}
		if oidc.AdminSubject != "" && oidc.UserClaim != "sub" {
			return fmt.Errorf("oidc.admin_subject requires user_claim: sub")
		}
	}
	if c.Profile != "" && c.Profile != "selfhost" {
		return fmt.Errorf("unknown configuration profile %q", c.Profile)
	}
	if c.Profile == "selfhost" {
		if err := validateSelfhostURL(c.PublicURL); err != nil {
			return err
		}
		if oidc := c.OIDC; oidc != nil {
			if oidc.SessionSecret != "" && len(oidc.SessionSecret) < 32 {
				return fmt.Errorf("selfhost requires a session secret of at least 32 bytes")
			}
			if oidc.Issuer != "" || oidc.ClientID != "" || oidc.ClientSecret != "" || oidc.AdminSubject != "" {
				if oidc.Issuer == "" || oidc.ClientID == "" || oidc.ClientSecret == "" || (oidc.UserClaim != "sub" && !groupAdmin) {
					return fmt.Errorf("selfhost requires a complete OIDC client and subject claim")
				}
				if err := validateSelfhostURL(oidc.Issuer); err != nil {
					return err
				}
			}
		}
		if strings.TrimSpace(c.Database) == "" {
			return fmt.Errorf("selfhost requires a persistent database path or URL")
		}
	}
	seen := map[string]bool{}
	for _, k := range c.Keys {
		if k.Key == "" {
			continue
		}
		if seen[k.Key] {
			return fmt.Errorf("duplicate gateway key for user %s", k.User)
		}
		seen[k.Key] = true
		if _, ok := c.Users[k.User]; !ok {
			return fmt.Errorf("key %q belongs to unknown user %q", k.Name, k.User)
		}
	}
	for name, u := range c.Users {
		for _, g := range u.Groups {
			if _, ok := c.Groups[g]; !ok {
				return fmt.Errorf("user %s is in unknown group %s", name, g)
			}
		}
	}
	return nil
}

func (c *Config) validateArchive() error {
	if c.Archive == nil || !c.Archive.Enabled {
		return nil
	}
	if strings.TrimSpace(c.Archive.Dir) == "" {
		return fmt.Errorf("archive.dir is required when archive.enabled is true")
	}
	validTier := func(t string) bool {
		return t == "" || t == "off" || t == "best_effort" || t == "required"
	}
	if !validTier(c.Archive.DefaultTier) {
		return fmt.Errorf("invalid archive.default_tier %q", c.Archive.DefaultTier)
	}
	for _, r := range c.Archive.Rules {
		if !validTier(r.Tier) || r.Tier == "" {
			return fmt.Errorf("invalid archive rule tier %q", r.Tier)
		}
	}
	protected := []string{}
	if dbPath := LocalDatabasePath(c.Database); dbPath != "" {
		protected = append(protected, filepath.Dir(dbPath))
	}
	if envData := strings.TrimSpace(os.Getenv("TOLLARCH_DATA_DIR")); envData != "" {
		protected = append(protected, envData)
	}
	if envKeys := strings.TrimSpace(os.Getenv("TOLLARCH_KEYS_DIR")); envKeys != "" {
		protected = append(protected, envKeys)
	}
	arcAbs, err := filepath.Abs(c.Archive.Dir)
	if err != nil {
		return err
	}
	sep := string(filepath.Separator)
	for _, dir := range protected {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		pAbs, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		if arcAbs == pAbs || strings.HasPrefix(arcAbs, pAbs+sep) || strings.HasPrefix(pAbs, arcAbs+sep) {
			return fmt.Errorf("archive.dir must be separate from gateway data and keys directories")
		}
	}
	return nil
}

func (c *Config) validateUpload() error {
	if c.Upload == nil {
		return nil
	}
	if c.Upload.MinBytesPerSec != nil {
		if rate := *c.Upload.MinBytesPerSec; rate < MinUploadMinBytesPerSec || rate > MaxUploadMinBytesPerSec {
			return fmt.Errorf("upload.min_bytes_per_sec requires a whole number between %d and %d bytes/sec", MinUploadMinBytesPerSec, MaxUploadMinBytesPerSec)
		}
	}
	if raw := strings.TrimSpace(c.Upload.MaxDuration); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < MinUploadMaxDuration || d > MaxUploadMaxDuration {
			return fmt.Errorf("upload.max_duration requires a duration between %s and %s", MinUploadMaxDuration, MaxUploadMaxDuration)
		}
	}
	return nil
}

// UploadMinBytesPerSec returns the minimum sustained upload rate in bytes per second.
func (c *Config) UploadMinBytesPerSec() int {
	if c == nil || c.Upload == nil || c.Upload.MinBytesPerSec == nil || *c.Upload.MinBytesPerSec <= 0 {
		return DefaultUploadMinBytesPerSec
	}
	return *c.Upload.MinBytesPerSec
}

// UploadMaxDuration returns the maximum wall-clock duration allowed for one upload body.
func (c *Config) UploadMaxDuration() time.Duration {
	if c == nil || c.Upload == nil {
		return DefaultUploadMaxDuration
	}
	raw := strings.TrimSpace(c.Upload.MaxDuration)
	if raw == "" {
		return DefaultUploadMaxDuration
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return DefaultUploadMaxDuration
	}
	return d
}

// HasExplicitUploadPolicy reports whether the operator explicitly configured upload progress bounds.
func (c *Config) HasExplicitUploadPolicy() bool {
	return c != nil && c.Upload != nil && (c.Upload.MinBytesPerSec != nil || strings.TrimSpace(c.Upload.MaxDuration) != "")
}

func (c *Config) validateHostedSearch() error {
	if c.HostedSearch == nil {
		return nil
	}
	if raw := strings.TrimSpace(c.HostedSearch.strictZeroOverdraftRaw); raw != "" {
		return fmt.Errorf("hosted_search.strict_zero_overdraft requires a boolean value")
	}
	maxCap := DefaultHostedSearchMaxCap
	if c.HostedSearch.MaxCap != nil {
		if *c.HostedSearch.MaxCap < MinHostedSearchCap || *c.HostedSearch.MaxCap > MaxHostedSearchCap {
			return fmt.Errorf("hosted_search.max_cap requires a whole number between %d and %d", MinHostedSearchCap, MaxHostedSearchCap)
		}
		maxCap = *c.HostedSearch.MaxCap
	}
	if c.HostedSearch.DefaultCap != nil {
		if *c.HostedSearch.DefaultCap < MinHostedSearchCap || *c.HostedSearch.DefaultCap > maxCap {
			return fmt.Errorf("hosted_search.default_cap requires a whole number between %d and %d", MinHostedSearchCap, maxCap)
		}
	}
	if c.HostedSearch.ContextBufferTokensPerSearch != nil {
		if buf := *c.HostedSearch.ContextBufferTokensPerSearch; buf < MinHostedSearchContextBuffer || buf > MaxHostedSearchContextBuffer {
			return fmt.Errorf("hosted_search.context_buffer_tokens_per_search requires a whole number between %d and %d", MinHostedSearchContextBuffer, MaxHostedSearchContextBuffer)
		}
	}
	return nil
}

// HostedSearchMaxCap returns the maximum allowed hosted web search cap per request.
func (c *Config) HostedSearchMaxCap() int64 {
	if c == nil || c.HostedSearch == nil || c.HostedSearch.MaxCap == nil || *c.HostedSearch.MaxCap < MinHostedSearchCap {
		return DefaultHostedSearchMaxCap
	}
	return int64(*c.HostedSearch.MaxCap)
}

// HostedSearchDefaultCap returns the default pessimistic search cap clamped to HostedSearchMaxCap.
func (c *Config) HostedSearchDefaultCap(ruleDefault int64, wireCapped bool) int64 {
	maxCap := c.HostedSearchMaxCap()
	if c != nil && c.HostedSearch != nil && c.HostedSearch.DefaultCap != nil && *c.HostedSearch.DefaultCap >= MinHostedSearchCap {
		return min(int64(*c.HostedSearch.DefaultCap), maxCap)
	}
	if ruleDefault >= MinHostedSearchCap {
		return min(ruleDefault, maxCap)
	}
	if wireCapped {
		return min(int64(DefaultHostedSearchCap), maxCap)
	}
	return min(int64(DefaultHostedSearchUnboundedCap), maxCap)
}

// HostedSearchContextBufferTokens returns the pessimistic extra input tokens reserved per search call.
func (c *Config) HostedSearchContextBufferTokens() int64 {
	if c == nil || c.HostedSearch == nil || c.HostedSearch.ContextBufferTokensPerSearch == nil || *c.HostedSearch.ContextBufferTokensPerSearch < MinHostedSearchContextBuffer {
		return DefaultHostedSearchContextBuffer
	}
	return int64(*c.HostedSearch.ContextBufferTokensPerSearch)
}

// HostedSearchStrictZeroOverdraft reports whether non-wire-capped hosted search tools must be refused under spending limits.
func (c *Config) HostedSearchStrictZeroOverdraft() bool {
	return c != nil && c.HostedSearch != nil && c.HostedSearch.StrictZeroOverdraft
}

// LocalDatabasePath returns the local filesystem path when raw configures a SQLite
// file or sqlite:// URL, or "" when raw is empty or configures a remote database URL.
func LocalDatabasePath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		return ""
	}
	if strings.HasPrefix(lower, "sqlite://") {
		return trimmed[len("sqlite://"):]
	}
	if strings.Contains(lower, "://") {
		return ""
	}
	return trimmed
}
