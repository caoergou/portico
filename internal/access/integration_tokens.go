package access

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// IntegrationTokenPrefix identifies scoped management API v1 integration tokens.
	IntegrationTokenPrefix = "pti_"

	integrationTokenBodyLen     = 32
	integrationTokenChecksumLen = 8

	// DefaultIntegrationGraceSeconds keeps the previous secret valid for 24h after rotation.
	DefaultIntegrationGraceSeconds = 86400
	// MaxIntegrationGraceSeconds caps the rotation overlap window at 7 days.
	MaxIntegrationGraceSeconds = 7 * 86400
)

var (
	ErrInvalidIntegrationToken = errors.New("invalid integration token request")
	ErrIntegrationScopeDenied  = errors.New("integration token scope denied")
	ErrIntegrationRevision     = errors.New("integration token revision mismatch")

	knownIntegrationScopes = map[string]struct{}{
		"service-principals:read":  {},
		"service-principals:write": {},
		"principals:read":          {},
		"keys:read":                {},
		"keys:write":               {},
		"usage:read":               {},
		"requests:read":            {},
	}
)

// IntegrationToken is the non-secret view of a scoped management API token.
// Plaintext secrets are returned only at creation or rotation and never stored.
type IntegrationToken struct {
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Prefix          string     `json:"prefix"`
	PrevPrefix      *string    `json:"prev_prefix,omitempty"`
	PrevExpiresAt   *time.Time `json:"prev_expires_at,omitempty"`
	Scopes          []string   `json:"scopes"`
	Principals      []string   `json:"principals"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	RevokedAt       *time.Time `json:"revoked_at,omitempty"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
	Revision        uint64     `json:"revision"`
	RotationOverlap bool       `json:"rotation_overlap"`
}

// CreateIntegrationTokenInput defines parameters for minting a new integration token.
type CreateIntegrationTokenInput struct {
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes"`
	Principals []string   `json:"principals"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// ReadDB exposes the dedicated read-only pool (or writer fallback) for read-only ledger queries.
func (s *SQLiteStore) ReadDB() *sql.DB {
	return s.readDB()
}

// HasIntegrationTokenPrefix reports whether raw carries the pti_ integration token prefix.
func HasIntegrationTokenPrefix(raw string) bool {
	return strings.HasPrefix(raw, IntegrationTokenPrefix)
}

// GenerateIntegrationToken issues a new pti_<32-char base62><8-hex CRC32> token
// along with its masked display prefix.
func GenerateIntegrationToken() (plain string, displayPrefix string, err error) {
	body, err := randomBase62(integrationTokenBodyLen)
	if err != nil {
		return "", "", fmt.Errorf("generate integration token: %w", err)
	}
	payload := IntegrationTokenPrefix + body
	sum := crc32.ChecksumIEEE([]byte(payload))
	plain = fmt.Sprintf("%s%08x", payload, sum)
	return plain, plain[:12] + "…", nil
}

// ValidateIntegrationTokenFormat performs an offline check on pti_ tokens.
func ValidateIntegrationTokenFormat(raw string) bool {
	if !HasIntegrationTokenPrefix(raw) {
		return false
	}
	rest := raw[len(IntegrationTokenPrefix):]
	if len(rest) != integrationTokenBodyLen+integrationTokenChecksumLen {
		return false
	}
	body := rest[:integrationTokenBodyLen]
	crcHex := rest[integrationTokenBodyLen:]
	for i := 0; i < len(body); i++ {
		if !isBase62(body[i]) {
			return false
		}
	}
	for i := 0; i < len(crcHex); i++ {
		if !isLowerHex(crcHex[i]) {
			return false
		}
	}
	want, err := strconv.ParseUint(crcHex, 16, 32)
	if err != nil {
		return false
	}
	return uint32(want) == crc32.ChecksumIEEE([]byte(IntegrationTokenPrefix+body))
}

func hashIntegrationToken(raw string) string {
	sum := sha256.Sum256([]byte("tollarch/integration-token/v1\x00" + raw))
	return hex.EncodeToString(sum[:])
}

// HasScope reports whether the token grants the specified operation scope.
func (t *IntegrationToken) HasScope(scope string) bool {
	if t == nil {
		return false
	}
	return slices.Contains(t.Scopes, scope)
}

// AllowsAllPrincipals reports whether the token grants wildcard access across all principals.
func (t *IntegrationToken) AllowsAllPrincipals() bool {
	if t == nil {
		return false
	}
	return slices.Contains(t.Principals, "*")
}

// AllowsPrincipal reports whether the token grants access to the specified principal ID.
func (t *IntegrationToken) AllowsPrincipal(principalID string) bool {
	if t == nil {
		return false
	}
	if slices.Contains(t.Principals, "*") {
		return true
	}
	return slices.Contains(t.Principals, principalID)
}

func normalizeIntegrationScopes(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, ErrInvalidIntegrationToken
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		s := strings.TrimSpace(raw)
		if _, ok := knownIntegrationScopes[s]; !ok {
			return nil, ErrInvalidIntegrationToken
		}
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out, nil
}

func normalizeIntegrationPrincipals(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, ErrInvalidIntegrationToken
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		p := strings.TrimSpace(raw)
		if p == "" || len(p) > 128 {
			return nil, ErrInvalidIntegrationToken
		}
		if _, dup := seen[p]; !dup {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

const integrationTokenSelectCols = `id, name, prefix, prev_prefix, prev_expires_at,
	scopes_json, principals_json, expires_at, revoked_at,
	created_by, created_at, updated_at, last_used_at, revision`

func scanIntegrationToken(now time.Time, scan func(...any) error) (IntegrationToken, error) {
	var (
		t                                                      IntegrationToken
		prevPrefix, prevExpires, expiresAt, revokedAt, lastUse sql.NullString
		scopesRaw, principalsRaw, createdAt, updatedAt         string
	)
	if err := scan(
		&t.ID, &t.Name, &t.Prefix, &prevPrefix, &prevExpires,
		&scopesRaw, &principalsRaw, &expiresAt, &revokedAt,
		&t.CreatedBy, &createdAt, &updatedAt, &lastUse, &t.Revision,
	); err != nil {
		return IntegrationToken{}, err
	}
	if err := json.Unmarshal([]byte(scopesRaw), &t.Scopes); err != nil {
		return IntegrationToken{}, err
	}
	if err := json.Unmarshal([]byte(principalsRaw), &t.Principals); err != nil {
		return IntegrationToken{}, err
	}
	created, err := parseTimeFlexible(createdAt)
	if err != nil {
		return IntegrationToken{}, fmt.Errorf("corrupt integration_tokens.created_at: %w", err)
	}
	t.CreatedAt = created
	updated, err := parseTimeFlexible(updatedAt)
	if err != nil {
		return IntegrationToken{}, fmt.Errorf("corrupt integration_tokens.updated_at: %w", err)
	}
	t.UpdatedAt = updated
	if prevPrefix.Valid && prevPrefix.String != "" {
		v := prevPrefix.String
		t.PrevPrefix = &v
	}
	if revokedAt.Valid && revokedAt.String != "" {
		ts, err := parseTimeFlexible(revokedAt.String)
		if err != nil {
			return IntegrationToken{}, fmt.Errorf("corrupt integration_tokens.revoked_at: %w", err)
		}
		t.RevokedAt = &ts
	}
	if prevExpires.Valid && prevExpires.String != "" {
		ts, err := parseTimeFlexible(prevExpires.String)
		if err != nil {
			return IntegrationToken{}, fmt.Errorf("corrupt integration_tokens.prev_expires_at: %w", err)
		}
		t.PrevExpiresAt = &ts
		if t.RevokedAt == nil && ts.After(now) {
			t.RotationOverlap = true
		}
	}
	if expiresAt.Valid && expiresAt.String != "" {
		ts, err := parseTimeFlexible(expiresAt.String)
		if err != nil {
			return IntegrationToken{}, fmt.Errorf("corrupt integration_tokens.expires_at: %w", err)
		}
		t.ExpiresAt = &ts
	}
	if lastUse.Valid && lastUse.String != "" {
		ts, err := parseTimeFlexible(lastUse.String)
		if err != nil {
			return IntegrationToken{}, fmt.Errorf("corrupt integration_tokens.last_used_at: %w", err)
		}
		t.LastUsedAt = &ts
	}
	return t, nil
}

// CreateIntegrationToken creates a new hashed integration token and writes its audit event atomically.
func (s *Service) CreateIntegrationToken(ctx context.Context, in CreateIntegrationTokenInput, ev AuditEvent) (IntegrationToken, string, error) {
	st := s.SQLiteStore()
	if st == nil {
		return IntegrationToken{}, "", ErrNoStore
	}
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 128 {
		return IntegrationToken{}, "", ErrInvalidIntegrationToken
	}
	scopes, err := normalizeIntegrationScopes(in.Scopes)
	if err != nil {
		return IntegrationToken{}, "", err
	}
	principals, err := normalizeIntegrationPrincipals(in.Principals)
	if err != nil {
		return IntegrationToken{}, "", err
	}
	now := s.now().UTC()
	var expiresStr any
	if in.ExpiresAt != nil {
		exp := in.ExpiresAt.UTC()
		if !exp.After(now) {
			return IntegrationToken{}, "", ErrInvalidIntegrationToken
		}
		expiresStr = formatTimeRFC3339Nano(exp)
	}
	plain, prefix, err := GenerateIntegrationToken()
	if err != nil {
		return IntegrationToken{}, "", err
	}
	id := "itk_" + randomHexID(16)
	hash := hashIntegrationToken(plain)
	scopesJSON, err := json.Marshal(scopes)
	if err != nil {
		return IntegrationToken{}, "", err
	}
	principalsJSON, err := json.Marshal(principals)
	if err != nil {
		return IntegrationToken{}, "", err
	}
	nowStr := formatTimeRFC3339Nano(now)
	ev.Action = "integration_token.create"
	ev.TargetKind = "integration_token"
	ev.TargetID = id
	ev.TargetName = name
	ev.ChangedFields = []string{"name", "scopes", "principals", "expires_at", "prefix"}
	ev.Summary = fmt.Sprintf("created %s (prefix=%s, scopes=%s)", id, prefix, strings.Join(scopes, ","))

	var out IntegrationToken
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, st.rebind(`INSERT INTO integration_tokens (
			id, name, prefix, secret_hash, scopes_json, principals_json,
			expires_at, created_by, created_at, updated_at, revision
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)`),
			id, name, prefix, hash, string(scopesJSON), string(principalsJSON),
			expiresStr, ev.Actor, nowStr, nowStr,
		); err != nil {
			return err
		}
		out, err = scanIntegrationToken(now, tx.QueryRowContext(ctx,
			st.rebind(`SELECT `+integrationTokenSelectCols+` FROM integration_tokens WHERE id = ?`), id).Scan)
		if err != nil {
			return err
		}
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return IntegrationToken{}, "", err
	}
	return out, plain, nil
}

// ListIntegrationTokens returns all integration tokens without secrets.
func (s *Service) ListIntegrationTokens(ctx context.Context) ([]IntegrationToken, error) {
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrNoStore
	}
	now := s.now().UTC()
	rows, err := st.readDB().QueryContext(ctx, `SELECT `+integrationTokenSelectCols+` FROM integration_tokens ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []IntegrationToken{}
	for rows.Next() {
		tok, err := scanIntegrationToken(now, rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, tok)
	}
	return out, rows.Err()
}

// GetIntegrationToken returns a single integration token by ID without secrets.
func (s *Service) GetIntegrationToken(ctx context.Context, id string) (IntegrationToken, error) {
	st := s.SQLiteStore()
	if st == nil {
		return IntegrationToken{}, ErrNoStore
	}
	now := s.now().UTC()
	tok, err := scanIntegrationToken(now, st.readDB().QueryRowContext(ctx,
		st.rebind(`SELECT `+integrationTokenSelectCols+` FROM integration_tokens WHERE id = ?`), id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return IntegrationToken{}, ErrNotFound
	}
	return tok, err
}

// RotateIntegrationToken generates a new secret while keeping the previous secret
// valid for graceSeconds (default 24h) so rotation has zero downtime.
func (s *Service) RotateIntegrationToken(ctx context.Context, id string, graceSeconds int, ev AuditEvent) (IntegrationToken, string, error) {
	return s.RotateIntegrationTokenWithRevision(ctx, id, graceSeconds, nil, ev)
}

// RotateIntegrationTokenWithRevision rotates an integration token with optional
// optimistic-concurrency revision validation (CAS).
func (s *Service) RotateIntegrationTokenWithRevision(ctx context.Context, id string, graceSeconds int, expectedRevision *uint64, ev AuditEvent) (IntegrationToken, string, error) {
	st := s.SQLiteStore()
	if st == nil {
		return IntegrationToken{}, "", ErrNoStore
	}
	if graceSeconds == 0 {
		graceSeconds = DefaultIntegrationGraceSeconds
	}
	if graceSeconds < 0 || graceSeconds > MaxIntegrationGraceSeconds {
		return IntegrationToken{}, "", ErrInvalidIntegrationToken
	}
	plain, newPrefix, err := GenerateIntegrationToken()
	if err != nil {
		return IntegrationToken{}, "", err
	}
	newHash := hashIntegrationToken(plain)
	now := s.now().UTC()
	nowStr := formatTimeRFC3339Nano(now)
	prevExpiresStr := formatTimeRFC3339Nano(now.Add(time.Duration(graceSeconds) * time.Second))

	ev.Action = "integration_token.rotate"
	ev.TargetKind = "integration_token"
	ev.TargetID = id
	ev.ChangedFields = []string{"prefix", "prev_prefix", "prev_expires_at", "revision"}

	var out IntegrationToken
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		var name, oldPrefix, oldHash string
		var revoked sql.NullString
		var curRevision uint64
		if err := tx.QueryRowContext(ctx,
			st.rebind(`SELECT name, prefix, secret_hash, revoked_at, revision FROM integration_tokens WHERE id = ?`), id).
			Scan(&name, &oldPrefix, &oldHash, &revoked, &curRevision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if revoked.Valid && revoked.String != "" {
			return ErrNotFound
		}
		if expectedRevision != nil && *expectedRevision != curRevision {
			return ErrIntegrationRevision
		}
		res, err := tx.ExecContext(ctx, st.rebind(`UPDATE integration_tokens
			SET prev_prefix = ?, prev_secret_hash = ?, prev_expires_at = ?,
			    prefix = ?, secret_hash = ?, updated_at = ?, revision = revision + 1
			WHERE id = ? AND revoked_at IS NULL AND revision = ?`),
			oldPrefix, oldHash, prevExpiresStr,
			newPrefix, newHash, nowStr, id, curRevision,
		)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrIntegrationRevision
		}
		out, err = scanIntegrationToken(now, tx.QueryRowContext(ctx,
			st.rebind(`SELECT `+integrationTokenSelectCols+` FROM integration_tokens WHERE id = ?`), id).Scan)
		if err != nil {
			return err
		}
		ev.TargetName = name
		ev.Summary = fmt.Sprintf("rotated %s (new_prefix=%s, grace_seconds=%d)", id, newPrefix, graceSeconds)
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return IntegrationToken{}, "", err
	}
	return out, plain, nil
}

// RevokeIntegrationToken immediately invalidates both the current and any overlapping previous secret.
func (s *Service) RevokeIntegrationToken(ctx context.Context, id string, ev AuditEvent) (IntegrationToken, error) {
	st := s.SQLiteStore()
	if st == nil {
		return IntegrationToken{}, ErrNoStore
	}
	now := s.now().UTC()
	nowStr := formatTimeRFC3339Nano(now)
	ev.Action = "integration_token.revoke"
	ev.TargetKind = "integration_token"
	ev.TargetID = id
	ev.ChangedFields = []string{"revoked_at", "prev_prefix", "prev_expires_at", "revision"}

	var out IntegrationToken
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, st.rebind(`UPDATE integration_tokens
			SET revoked_at = ?, prev_prefix = NULL, prev_expires_at = NULL, prev_secret_hash = NULL, updated_at = ?, revision = revision + 1
			WHERE id = ? AND revoked_at IS NULL`), nowStr, nowStr, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrNotFound
		}
		out, err = scanIntegrationToken(now, tx.QueryRowContext(ctx,
			st.rebind(`SELECT `+integrationTokenSelectCols+` FROM integration_tokens WHERE id = ?`), id).Scan)
		if err != nil {
			return err
		}
		ev.TargetName = out.Name
		ev.Summary = fmt.Sprintf("revoked %s (prefix=%s)", id, out.Prefix)
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return IntegrationToken{}, err
	}
	return out, nil
}

// AuthenticateIntegrationToken verifies a raw pti_ token against both active and
// grace-window previous hashes. It updates last_used_at best-effort on match.
func (s *Service) AuthenticateIntegrationToken(ctx context.Context, raw string) (*IntegrationToken, error) {
	if !ValidateIntegrationTokenFormat(raw) {
		return nil, ErrUnauthenticated
	}
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrUnauthenticated
	}
	hash := hashIntegrationToken(raw)
	now := s.now().UTC()
	nowStr := formatTimeRFC3339Nano(now)
	tok, err := scanIntegrationToken(now, st.readDB().QueryRowContext(ctx,
		st.rebind(`SELECT `+integrationTokenSelectCols+` FROM integration_tokens
		WHERE (secret_hash = ? OR (prev_secret_hash = ? AND prev_expires_at IS NOT NULL AND prev_expires_at > ?))
		  AND revoked_at IS NULL
		  AND (expires_at IS NULL OR expires_at > ?)`),
		hash, hash, nowStr, nowStr,
	).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrUnauthenticated
	}
	if err != nil {
		return nil, unreadable("integration token", err)
	}
	_, _ = st.db.ExecContext(ctx, st.rebind(`UPDATE integration_tokens SET last_used_at = ? WHERE id = ?`), nowStr, tok.ID)
	return &tok, nil
}

// GetServiceAccount returns a single service principal and its active key metadata.
func (s *Service) GetServiceAccount(ctx context.Context, id string) (ServiceAccount, error) {
	st := s.SQLiteStore()
	if st == nil {
		return ServiceAccount{}, ErrNoStore
	}
	var a ServiceAccount
	a, err := scanServiceAccount(st.readDB().QueryRowContext(ctx, st.rebind(serviceAccountSelect+` WHERE p.id = ?`), id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ServiceAccount{}, ErrNotFound
	}
	if err != nil {
		return ServiceAccount{}, err
	}
	rows, err := st.readDB().QueryContext(ctx, st.rebind(`SELECT id, name, prefix FROM api_keys WHERE user_id = ? AND principal_kind = 'service' AND revoked_at IS NULL ORDER BY created_at, id`), id)
	if err != nil {
		return ServiceAccount{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var k ServiceKey
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix); err != nil {
			return ServiceAccount{}, err
		}
		a.Keys = append(a.Keys, k)
	}
	if err := rows.Err(); err != nil {
		return ServiceAccount{}, err
	}
	return a, nil
}

// CreateServiceAccountForIntegration creates a service principal on behalf of a wildcard-scoped
// integration token, requiring an active admin owner principal ID.
func (s *Service) CreateServiceAccountForIntegration(ctx context.Context, in ServiceAccountChange, ev AuditEvent) (ServiceAccount, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 128 || in.Owner == "" {
		return ServiceAccount{}, ErrInvalidServiceAccount
	}
	if p, err := s.PrincipalFor(in.Owner); errors.Is(err, ErrStoreUnreadable) {
		return ServiceAccount{}, err
	} else if err != nil || !p.Admin {
		return ServiceAccount{}, ErrInvalidServiceAccount
	}
	zero := uint64(0)
	ev.Action, ev.ChangedFields = "service_account.create", []string{"name", "groups", "owner", "revision"}
	return s.changeServiceAccount(ctx, "", &zero, ev, nil, func(st *SQLiteStore, tx *sql.Tx, id, now string) error {
		var disabled bool
		if err := tx.QueryRowContext(ctx, st.rebind(`SELECT EXISTS(SELECT 1 FROM principals WHERE id = ? AND disabled_at IS NOT NULL)`), in.Owner).Scan(&disabled); err != nil {
			return err
		}
		if disabled {
			return ErrInvalidServiceAccount
		}
		groups, err := s.validateServiceGroupsTx(ctx, st, tx, in.Groups)
		if err != nil {
			return err
		}
		return insertServiceAccountTx(ctx, tx, id, in.Name, in.Owner, string(groups), now)
	})
}
