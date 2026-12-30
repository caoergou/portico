package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"

	"github.com/caoergou/tollarch/internal/config"
)

// SyncOIDCIdentity 更新 OIDC 声明授权，保留原有的手工组和默认组。
func (s *Service) SyncOIDCIdentity(ctx context.Context, user, name, email string, defaults, claims []string, requestID string) (bool, error) {
	oidc := s.cfg.OIDC
	if oidc == nil || oidc.GroupsClaim == "" {
		return s.EnsureUser(user, name, email, defaults)
	}
	groups, admin, ignored := s.mapOIDCGroups(claims)
	if ignored > 0 {
		slog.Warn("ignored OIDC group claims", "count", ignored, "request_id", requestID)
	}
	if claims != nil {
		claims = append([]string{}, claims...)
		slices.Sort(claims)
		claims = slices.Compact(claims)
	}
	st := s.activeStore()
	if st == nil {
		return false, ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	permitted := false
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var kind, source string
		var provisioned, disabled bool
		err := tx.QueryRowContext(ctx, `SELECT principal_kind, source, provisioned, disabled_at IS NOT NULL FROM principals WHERE id = ?`, user).
			Scan(&kind, &source, &provisioned, &disabled)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if disabled || kind == PrincipalKindService || source == "local" {
			return nil
		}
		_, configured := s.cfg.Users[user]
		var changed []string
		if !configured && !provisioned {
			if len(defaults) == 0 && len(groups) == 0 && !admin {
				return nil
			}
			base, err := json.Marshal(append([]string{}, defaults...))
			if err != nil {
				return err
			}
			stamp := formatTimeRFC3339Nano(s.now())
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO principals (id, name, email, groups_json, source, provisioned, created_at, updated_at)
				VALUES (?, ?, ?, ?, 'sign-in', 1, ?, ?)
				ON CONFLICT(id) DO UPDATE SET name = excluded.name, email = excluded.email,
					groups_json = excluded.groups_json, source = 'sign-in', provisioned = 1, updated_at = excluded.updated_at
			`, user, name, email, string(base), stamp, stamp); err != nil {
				return err
			}
			changed = append(changed, "principal")
		}
		if claims != nil {
			previous, err := readOIDCGroupClaims(ctx, tx, user)
			if err != nil {
				return err
			}
			if !slices.Equal(previous, claims) {
				encoded, err := json.Marshal(claims)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO oidc_group_claims (user_id, claims_json) VALUES (?, ?)
					ON CONFLICT(user_id) DO UPDATE SET claims_json = excluded.claims_json`, user, string(encoded)); err != nil {
					return err
				}
				changed = append(changed, "oidc_groups")
			}
		}
		permitted = true
		if len(changed) == 0 {
			return nil
		}
		if _, err := st.sql.InsertAuditEventTx(ctx, tx, AuditEvent{RequestID: requestID, Actor: user, AuthMethod: "oidc",
			Action: "oidc.sign_in", TargetKind: "person", TargetID: user, ChangedFields: changed}); err != nil {
			return err
		}
		if !configured && !provisioned {
			return nil
		}
		return nil
	})
	return permitted && err == nil, err
}

func (s *Service) mapOIDCGroups(claims []string) (groups []string, admin bool, ignored int) {
	oidc := s.cfg.OIDC
	groups = []string{}
	for _, claim := range claims {
		if !config.IsExactOIDCGroup(claim) {
			ignored++
			continue
		}
		adminGroup := slices.Contains(oidc.AdminGroups, claim)
		admin = admin || adminGroup
		group := oidc.GroupMap[claim]
		if _, ok := s.cfg.Groups[group]; ok && config.IsExactOIDCGroup(group) {
			groups = append(groups, group)
		} else if !adminGroup {
			ignored++
		}
	}
	slices.Sort(groups)
	return slices.Compact(groups), admin, ignored
}

type oidcClaimReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readOIDCGroupClaims(ctx context.Context, q oidcClaimReader, user string) ([]string, error) {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT claims_json FROM oidc_group_claims WHERE user_id = ?`, user).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var claims []string
	if err := json.Unmarshal([]byte(raw), &claims); err != nil {
		return nil, err
	}
	return claims, nil
}

func (s *Service) applyOIDCClaims(p *Principal, claims []string, session bool) {
	m := s.resolveMembership(p.Groups, claims)
	p.Groups = m.groups()
	for _, g := range m.synced {
		// 声明授予的管理权限仅用于浏览器会话。
		if session && s.cfg.Groups[g].Admin {
			p.Admin = true
		}
	}
	p.Admin = p.Admin || (session && m.admin)
	p.oidcAdminChecked = true
	p.oidcAdmin = m.admin
}

func (s *Service) applyOIDCAssignment(p *Principal, session bool) error {
	oidc := s.cfg.OIDC
	if oidc == nil || oidc.GroupsClaim == "" {
		return nil
	}
	st := s.activeStore()
	if st == nil {
		return nil
	}
	claims, err := readOIDCGroupClaims(context.Background(), st.sql.readDB(), p.User)
	if err != nil {
		return unreadable("groups from sign-in", err)
	}
	s.applyOIDCClaims(p, claims, session)
	return nil
}
