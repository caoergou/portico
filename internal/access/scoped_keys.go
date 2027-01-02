package access

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ScopedKeyOptions specifies optional Day-2 blast-radius constraints on a personal API key.
// Zero/nil fields inherit the owning member's full entitlements and budget caps.
type ScopedKeyOptions struct {
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	AllowedModels     []string   `json:"allowed_models,omitempty"`
	SubBudgetMicros   *int64     `json:"sub_budget_micros,omitempty"`
	SubBudgetCurrency string     `json:"sub_budget_currency,omitempty"`
	IPAllowlistCIDR   string     `json:"ip_allowlist_cidr,omitempty"`
}

// ErrKeyOptions says that the limits asked for a key are not valid.
var ErrKeyOptions = errors.New("invalid limits of the key")

func (o ScopedKeyOptions) normalized() (ScopedKeyOptions, error) {
	var out ScopedKeyOptions
	if o.ExpiresAt != nil && !o.ExpiresAt.IsZero() {
		t := o.ExpiresAt.UTC()
		out.ExpiresAt = &t
	}
	if o.SubBudgetMicros != nil {
		if *o.SubBudgetMicros < 0 {
			return ScopedKeyOptions{}, errors.New("scoped key sub_budget_micros must be >= 0")
		}
		v := *o.SubBudgetMicros
		out.SubBudgetMicros = &v
		cur := strings.ToUpper(strings.TrimSpace(o.SubBudgetCurrency))
		if cur == "" {
			cur = "USD"
		}
		if !isISO3Currency(cur) {
			return ScopedKeyOptions{}, errors.New("scoped key sub_budget_currency must be a 3-letter ISO currency code")
		}
		out.SubBudgetCurrency = cur
	}
	if len(o.AllowedModels) > 0 {
		seen := make(map[string]bool, len(o.AllowedModels))
		for _, raw := range o.AllowedModels {
			m := normalizeScopedModelTarget(raw)
			if m == "" {
				return ScopedKeyOptions{}, errors.New("scoped key allowed_models entry cannot be empty")
			}
			if !seen[m] {
				seen[m] = true
				out.AllowedModels = append(out.AllowedModels, m)
			}
		}
	}
	if rawCIDR := strings.TrimSpace(o.IPAllowlistCIDR); rawCIDR != "" {
		prefixes, err := parseIPAllowlistPrefixes(rawCIDR)
		if err != nil {
			return ScopedKeyOptions{}, err
		}
		parts := make([]string, len(prefixes))
		for i, p := range prefixes {
			parts[i] = p.String()
		}
		// Preserve single-IP or CIDR formatting cleanly while guaranteeing syntactic validity.
		_ = parts
		out.IPAllowlistCIDR = rawCIDR
	}
	return out, nil
}

// savedKeyLimits are the columns of api_keys that restrict a key. The budget is
// read as text, because SQLite keeps whatever was written to the column.
type savedKeyLimits struct {
	expires, models, budget, currency, addresses sql.NullString
}

const savedKeyLimitColumns = `expires_at, allowed_models_json, sub_budget_micros, sub_budget_currency, ip_allowlist_cidr`
const savedKeyLimitColumnsAliased = `k.expires_at, k.allowed_models_json, k.sub_budget_micros, k.sub_budget_currency, k.ip_allowlist_cidr`

func (l *savedKeyLimits) dest() []any {
	return []any{&l.expires, &l.models, &l.budget, &l.currency, &l.addresses}
}

// setLimits is the only place that turns the saved columns into limits. No limit
// is NULL. Anything else that is not a valid limit is an error: what the key may
// do is unknown then, and an empty value would mean "everything".
func (k *StoredKey) setLimits(l savedKeyLimits) error {
	k.ExpiresAt, k.AllowedModels, k.SubBudgetMicros, k.SubBudgetCurrency, k.IPAllowlistCIDR = nil, nil, nil, "", ""
	expires, err := parseNullTime(l.expires)
	if err != nil || l.expires.Valid && (expires == nil || expires.IsZero()) {
		return errors.New("expiry is not a time")
	}
	var o ScopedKeyOptions
	if l.models.Valid {
		if json.Unmarshal([]byte(l.models.String), &o.AllowedModels) != nil || len(o.AllowedModels) == 0 {
			return errors.New("models are not a list of names")
		}
	}
	if l.budget.Valid {
		budget, err := strconv.ParseInt(l.budget.String, 10, 64)
		if err != nil {
			return errors.New("budget is not a number")
		}
		o.SubBudgetMicros, o.SubBudgetCurrency = &budget, l.currency.String
	}
	if o.IPAllowlistCIDR = l.addresses.String; l.addresses.Valid && strings.TrimSpace(o.IPAllowlistCIDR) == "" {
		return errors.New("addresses are empty")
	}
	if o, err = o.normalized(); err != nil {
		return err
	}
	k.ExpiresAt, k.AllowedModels, k.SubBudgetMicros, k.SubBudgetCurrency, k.IPAllowlistCIDR = expires, o.AllowedModels, o.SubBudgetMicros, o.SubBudgetCurrency, o.IPAllowlistCIDR
	return nil
}

func normalizeScopedModelTarget(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimSpace(strings.TrimPrefix(s, "model:"))
	s = strings.TrimSpace(strings.TrimPrefix(s, "managed/"))
	return s
}

// IsExpired reports whether the key has reached or passed its optional ExpiresAt timestamp.
// A key with a nil or zero ExpiresAt never expires automatically.
func (k StoredKey) IsExpired(now time.Time) bool {
	if k.ExpiresAt == nil || k.ExpiresAt.IsZero() {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return !k.ExpiresAt.After(now)
}

// AllowsModel reports whether the key is permitted to invoke model (or capability "model:<id>").
// An empty AllowedModels slice inherits the member's full model entitlements.
// Entries in AllowedModels support exact matches ("tollarch/coding") and trailing wildcard
// prefixes ("claude-*", "tollarch/*").
func (k StoredKey) AllowsModel(model string) bool {
	if len(k.AllowedModels) == 0 {
		return true
	}
	target := normalizeScopedModelTarget(model)
	if target == "" {
		return false
	}
	for _, pat := range k.AllowedModels {
		p := normalizeScopedModelTarget(pat)
		if p == "" {
			continue
		}
		if p == "*" || p == target {
			return true
		}
		if strings.HasSuffix(p, "*") {
			prefix := strings.TrimSuffix(p, "*")
			if strings.HasPrefix(target, prefix) {
				return true
			}
		}
	}
	return false
}

// AllowsModel reports whether the authenticated key on Principal permits model (or "model:<id>").
// Session principals and unscoped keys allow every model the member is base-entitled to.
func (p *Principal) AllowsModel(model string) bool {
	if p == nil || len(p.KeyAllowedModels) == 0 {
		return true
	}
	return (StoredKey{AllowedModels: p.KeyAllowedModels}).AllowsModel(model)
}

// AllowsIP reports whether clientIP (plain IP or host:port) is permitted by IPAllowlistCIDR.
// An empty IPAllowlistCIDR allows requests from any IP address. When configured, any
// malformed client IP or malformed allowlist entry fails closed (returns false).
func (k StoredKey) AllowsIP(clientIP string) bool {
	rawAllowlist := strings.TrimSpace(k.IPAllowlistCIDR)
	if rawAllowlist == "" {
		return true
	}
	addr, ok := parseClientAddr(clientIP)
	if !ok {
		return false
	}
	prefixes, err := parseIPAllowlistPrefixes(rawAllowlist)
	if err != nil || len(prefixes) == 0 {
		return false
	}
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func parseClientAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	} else {
		s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !ip.IsValid() {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

func parseIPAllowlistPrefixes(raw string) ([]netip.Prefix, error) {
	parts := strings.Split(raw, ",")
	out := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		if strings.Contains(tok, "/") {
			p, err := netip.ParsePrefix(tok)
			if err != nil || !p.IsValid() {
				return nil, fmt.Errorf("invalid ip_allowlist_cidr entry %q", tok)
			}
			if p.Addr().Is4In6() && p.Bits() >= 96 {
				out = append(out, netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Masked())
			} else {
				out = append(out, p.Masked())
			}
			continue
		}
		ip, err := netip.ParseAddr(tok)
		if err != nil || !ip.IsValid() || ip.Zone() != "" {
			return nil, fmt.Errorf("invalid ip_allowlist_cidr IP %q", tok)
		}
		ip = ip.Unmap()
		out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
	}
	if len(out) == 0 {
		return nil, errors.New("ip_allowlist_cidr contains no valid IP or CIDR entries")
	}
	return out, nil
}

func sanitizeKeyTelemetryUA(userAgent string) string {
	if strings.TrimSpace(userAgent) == "" {
		return ""
	}
	// Store strictly the classified enum label so raw User-Agent strings never reach disk.
	return ClassifyKeyClient(userAgent)
}

// CreateScopedKey issues a personal tla_ key constrained by optional expiration,
// allowed model patterns, sub-budget microdollar cap, and CIDR allowlist. by says
// who asked, as in recordKeyTx.
func (s *Service) CreateScopedKey(ctx context.Context, user, name string, opts ScopedKeyOptions, by ...AuditEvent) (string, StoredKey, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	st := s.activeStore()
	if st == nil {
		return "", StoredKey{}, ErrKeysDisabled
	}
	norm, err := opts.normalized()
	if err != nil {
		return "", StoredKey{}, fmt.Errorf("%w: %w", ErrKeyOptions, err)
	}
	plain, prefix, err := GeneratePersonalKey()
	if err != nil {
		return "", StoredKey{}, err
	}
	now := time.Now().UTC()
	k := StoredKey{
		ID:                newID(),
		User:              user,
		Name:              name,
		Prefix:            prefix,
		Hash:              hashKey(plain),
		Created:           now,
		ExpiresAt:         norm.ExpiresAt,
		AllowedModels:     norm.AllowedModels,
		SubBudgetMicros:   norm.SubBudgetMicros,
		SubBudgetCurrency: norm.SubBudgetCurrency,
		IPAllowlistCIDR:   norm.IPAllowlistCIDR,
	}

	st.mu.Lock()
	defer st.mu.Unlock()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var disabled sql.NullString
		var kind string
		qErr := tx.QueryRowContext(ctx, st.sql.rebind(`SELECT disabled_at, principal_kind FROM principals WHERE id = ?`), k.User).Scan(&disabled, &kind)
		if qErr != nil && !errors.Is(qErr, sql.ErrNoRows) {
			return qErr
		}
		if kind == PrincipalKindService || (disabled.Valid && disabled.String != "") {
			return ErrUnauthenticated
		}
		var allowedModelsArg any
		if len(k.AllowedModels) > 0 {
			b, mErr := json.Marshal(k.AllowedModels)
			if mErr != nil {
				return mErr
			}
			allowedModelsArg = string(b)
		}
		var subBudgetArg any
		subBudgetCur := "USD"
		if k.SubBudgetMicros != nil {
			subBudgetArg = *k.SubBudgetMicros
			if k.SubBudgetCurrency != "" {
				subBudgetCur = k.SubBudgetCurrency
			}
		}
		var cidrArg any
		if k.IPAllowlistCIDR != "" {
			cidrArg = k.IPAllowlistCIDR
		}
		if _, execErr := tx.ExecContext(ctx, st.sql.rebind(`
			INSERT INTO api_keys (
				id, user_id, name, prefix, key_hash, crc32_valid,
				scopes_json, principal_kind, billing_group_id, created_at,
				expires_at, allowed_models_json, sub_budget_micros, sub_budget_currency, ip_allowlist_cidr
			) VALUES (?, ?, ?, ?, ?, 1, '[]', 'human', NULL, ?, ?, ?, ?, ?, ?)
		`), k.ID, k.User, k.Name, k.Prefix, k.Hash, formatTimeRFC3339Nano(k.Created),
			formatNullTime(k.ExpiresAt), allowedModelsArg, subBudgetArg, subBudgetCur, cidrArg); execErr != nil {
			return execErr
		}
		return s.recordKeyTx(ctx, tx, k, "person.key.create", "key_created", by)
	})
	if err != nil {
		return "", StoredKey{}, err
	}
	return plain, k, nil
}

// KeyAmountCurrencies returns the currencies of the amounts that keys in use have.
func (s *Service) KeyAmountCurrencies(ctx context.Context, now time.Time) ([]string, error) {
	st := s.activeStore()
	if st == nil {
		return nil, nil
	}
	if st.sql == nil || st.sql.closed.Load() || st.sql.readDB() == nil {
		return nil, errors.New("sqlite store is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := st.sql.readDB().QueryContext(ctx, `
		SELECT COALESCE(k.sub_budget_currency, ''), k.expires_at
		FROM api_keys k LEFT JOIN principals p ON p.id = k.user_id
		WHERE k.revoked_at IS NULL AND k.sub_budget_micros > 0 AND COALESCE(p.disabled_at, '') = ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var currency string
		var expires sql.NullString
		if err := rows.Scan(&currency, &expires); err != nil {
			return nil, err
		}
		if at, _ := parseNullTime(expires); at == nil || at.After(now) {
			out = append(out, cmp.Or(strings.ToUpper(strings.TrimSpace(currency)), "USD"))
		}
	}
	slices.Sort(out)
	return slices.Compact(out), rows.Err()
}
