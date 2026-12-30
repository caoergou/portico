package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/caoergou/tollarch/internal/config"
)

// Where a group membership comes from. A person can have both for one group.
const (
	MembershipSignIn = "sign_in" // mapped from the identity provider's claims
	MembershipManual = "manual"  // configuration file, defaults or the console
)

// ErrSignInMembership refuses to remove a membership the identity provider grants.
var ErrSignInMembership = errors.New("membership comes from organization sign-in")

// membership is the single answer to "which groups is this person in".
// Requests, member lists, counts, limits and shared limits all resolve it here.
type membership struct {
	manual []string
	synced []string
	admin  bool  // an admin claim, valid for browser sessions
	err    error // stored groups or claims exist but cannot be read
}

func (s *Service) resolveMembership(manual, claims []string) membership {
	m := membership{manual: manual}
	if oidc := s.cfg.OIDC; oidc != nil && oidc.GroupsClaim != "" {
		m.synced, m.admin, _ = s.mapOIDCGroups(claims)
	}
	return m
}

// groups lists each group once, manual ones first.
func (m membership) groups() []string {
	out := slices.Clip(m.manual)
	for _, g := range m.synced {
		if !slices.Contains(out, g) {
			out = append(out, g)
		}
	}
	return out
}

func (m membership) sources() map[string][]string {
	out := make(map[string][]string, len(m.manual)+len(m.synced))
	for _, g := range m.synced {
		out[g] = []string{MembershipSignIn}
	}
	for _, g := range m.manual {
		if !slices.Contains(out[g], MembershipManual) {
			out[g] = append(out[g], MembershipManual)
		}
	}
	return out
}

type rowsReader interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// memberships resolves every person in one pass. A record that cannot be read
// carries err and keeps the groups that are known.
func (s *Service) memberships(ctx context.Context, q rowsReader) (map[string]membership, error) {
	manual, broken := map[string][]string{}, map[string]error{}
	for user, u := range s.cfg.Users {
		manual[user] = u.Groups
	}
	rows, err := q.QueryContext(ctx, `SELECT id, groups_json, provisioned FROM principals WHERE principal_kind != 'service'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, raw string
		var provisioned int
		if err := rows.Scan(&id, &raw, &provisioned); err != nil {
			return nil, err
		}
		if _, configured := s.cfg.Users[id]; configured && provisioned == 0 {
			continue // the row only records state such as offboarding
		}
		var groups []string
		if err := json.Unmarshal([]byte(raw), &groups); err != nil {
			broken[id] = fmt.Errorf("read groups of %s: %w", id, err)
		}
		manual[id] = groups
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}

	claims := map[string][]string{}
	if oidc := s.cfg.OIDC; oidc != nil && oidc.GroupsClaim != "" {
		rows, err := q.QueryContext(ctx, `SELECT user_id, claims_json FROM oidc_group_claims`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				return nil, err
			}
			var values []string
			if err := json.Unmarshal([]byte(raw), &values); err != nil {
				broken[id] = fmt.Errorf("read sign-in groups of %s: %w", id, err)
			}
			claims[id] = values
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
	}

	out := make(map[string]membership, len(manual))
	for id, groups := range manual {
		m := s.resolveMembership(groups, claims[id])
		m.err = broken[id]
		out[id] = m
	}
	return out, nil
}

// serviceMemberships resolves every service account, disabled ones included: what
// they spent stays part of a shared limit.
func serviceMemberships(ctx context.Context, q rowsReader) (map[string]membership, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, groups_json FROM principals WHERE principal_kind = 'service'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]membership{}
	for rows.Next() {
		var id, raw string
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		var m membership
		if err := json.Unmarshal([]byte(raw), &m.manual); err != nil {
			m.err = fmt.Errorf("read groups of service account %s: %w", id, err)
		}
		out[id] = m
	}
	return out, rows.Err()
}

// claimsForGroup lists the identity-provider groups whose members join group.
func (s *Service) claimsForGroup(group string) []string {
	oidc := s.cfg.OIDC
	if oidc == nil || oidc.GroupsClaim == "" || !config.IsExactOIDCGroup(group) {
		return nil
	}
	var out []string
	for claim, target := range oidc.GroupMap {
		if target == group && config.IsExactOIDCGroup(claim) {
			out = append(out, claim)
		}
	}
	slices.Sort(out)
	return out
}
