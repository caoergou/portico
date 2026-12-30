package access

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

var (
	ErrGroupPolicyConflict = errors.New("group permissions changed; reload them before saving")
	ErrUnknownGroup        = errors.New("unknown organization group")
	ErrAdminGroup          = errors.New("members of an administrator group may use every model")
	ErrConfiguredModel     = errors.New("the configuration file decides this model for the group")
	ErrUnknownModel        = errors.New("unknown model")
)

// ModelGroupPolicy stores the group grants issued in the portal for a public model.
type ModelGroupPolicy struct {
	Groups   []string `json:"groups"`
	Revision uint64   `json:"revision"`
}

func (s *Service) configAllows(group, capability string) bool {
	for _, pattern := range s.cfg.Groups[group].Allow {
		if s.glob(pattern).MatchString(capability) {
			return true
		}
	}
	return false
}

// InheritedGroups lists the read-only grants supplied by the operator's configuration.
func (s *Service) InheritedGroups(capability string) []string {
	groups := []string{}
	for group := range s.cfg.Groups {
		if s.configAllows(group, capability) {
			groups = append(groups, group)
		}
	}
	slices.Sort(groups)
	return groups
}

func (s *Service) groupGrantApplies(groups []string, capability string) bool {
	st := s.activeStore()
	if st == nil {
		return false
	}
	var groupsRaw string
	err := st.sql.readDB().QueryRow(st.sql.rebind(`SELECT groups_json FROM model_group_policies WHERE capability = ?`), capability).Scan(&groupsRaw)
	if err != nil {
		return false
	}
	var allowed []string
	_ = json.Unmarshal([]byte(groupsRaw), &allowed)
	for _, group := range allowed {
		if s.IsKnownGroup(group) && slices.Contains(groups, group) {
			return true
		}
	}
	return false
}

const groupLookupChunkSize = 200

func (s *Service) hasAnyPersistedGroup(groups []string) bool {
	st := s.activeStore()
	if st == nil {
		return false
	}
	var unique []string
	seen := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		trimmed := strings.TrimSpace(g)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		unique = append(unique, trimmed)
	}
	for start := 0; start < len(unique); start += groupLookupChunkSize {
		chunk := unique[start:min(start+groupLookupChunkSize, len(unique))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		var exists bool
		query := `SELECT EXISTS(SELECT 1 FROM groups WHERE id IN (` + strings.Repeat("?,", len(chunk)-1) + `?))`
		if err := st.sql.readDB().QueryRow(st.sql.rebind(query), args...).Scan(&exists); err != nil {
			return false
		}
		if exists {
			return true
		}
	}
	return false
}

func (s *Service) storedGrantApplies(p *Principal, capability string) bool {
	st := s.activeStore()
	if st == nil {
		return false
	}
	var nonConfigGroups []string
	seen := map[string]struct{}{}
	for _, g := range p.Groups {
		if _, inCfg := s.cfg.Groups[g]; inCfg {
			continue
		}
		trimmed := strings.TrimSpace(g)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		nonConfigGroups = append(nonConfigGroups, trimmed)
	}
	if len(nonConfigGroups) > groupLookupChunkSize {
		return s.groupGrantApplies(p.Groups, capability) || (p.Kind != PrincipalKindService && s.grantedTo(p.User, capability))
	}
	var parts []string
	var args []any
	parts = append(parts, `SELECT 1, groups_json FROM model_group_policies WHERE capability = ?`)
	args = append(args, capability)
	if p.Kind != PrincipalKindService {
		parts = append(parts, `SELECT 2, capability FROM capability_grants WHERE user_id = ?`)
		args = append(args, p.User)
	}
	if len(nonConfigGroups) > 0 {
		parts = append(parts, `SELECT 3, id FROM groups WHERE id IN (`+strings.Repeat("?,", len(nonConfigGroups)-1)+`?)`)
		for _, g := range nonConfigGroups {
			args = append(args, g)
		}
	}
	rows, err := st.sql.readDB().Query(st.sql.rebind(strings.Join(parts, ` UNION ALL `)), args...)
	if err != nil {
		return false
	}
	defer rows.Close()
	var (
		allowedGroups  []string
		personalGrants []string
		knownPersisted = map[string]bool{}
	)
	for rows.Next() {
		var kind int
		var val string
		if err := rows.Scan(&kind, &val); err != nil {
			return false
		}
		switch kind {
		case 1:
			_ = json.Unmarshal([]byte(val), &allowedGroups)
		case 2:
			personalGrants = append(personalGrants, val)
		case 3:
			knownPersisted[val] = true
		}
	}
	if err := rows.Err(); err != nil {
		return false
	}
	for _, group := range allowedGroups {
		if !slices.Contains(p.Groups, group) {
			continue
		}
		if _, inCfg := s.cfg.Groups[group]; inCfg || knownPersisted[strings.TrimSpace(group)] {
			return true
		}
	}
	if p.Kind != PrincipalKindService {
		return slices.ContainsFunc(personalGrants, func(pat string) bool { return s.glob(pat).MatchString(capability) })
	}
	return false
}

// GroupReach tells what membership of one group allows, by the rules of
// BaseEntitled, from a single read of the grants issued in the portal.
type GroupReach struct {
	service *Service
	granted map[string]ModelGroupPolicy // by capability
}

// GroupReach fails when the grants cannot be read: what a group may use is then unknown.
func (s *Service) GroupReach() (*GroupReach, error) {
	granted, err := s.modelGrants()
	return &GroupReach{s, granted}, err
}

// Allows reports whether the members of a listed group may use capability because of that group.
func (r *GroupReach) Allows(group, capability string) bool {
	return r.service.cfg.Groups[group].Admin && strings.HasPrefix(capability, "model:managed/") ||
		r.service.configAllows(group, capability) || slices.Contains(r.granted[capability].Groups, group)
}

// Configured reports whether the configuration file allows it, which the portal cannot change.
func (r *GroupReach) Configured(group, capability string) bool {
	return r.service.configAllows(group, capability)
}

// Revision identifies the grants that the portal issued to the group.
func (r *GroupReach) Revision(group string) string { return groupRevision(r.granted, group) }

// groupRevision changes with the grants of this group, so a stale write is
// refused and an edit of another group is no conflict. It also changes when any
// model gives up its name: the same name can stand for another model afterwards.
func groupRevision(granted map[string]ModelGroupPolicy, group string) string {
	own := []string{fmt.Sprint(granted[retiredModels].Revision)}
	for capability, policy := range granted {
		if slices.Contains(policy.Groups, group) {
			own = append(own, capability)
		}
	}
	slices.Sort(own)
	sum := sha256.Sum256([]byte(strings.Join(own, "\n")))
	return hex.EncodeToString(sum[:16])
}

// MemberReach tells what gives one member a capability, by the rules of
// BaseEntitled, from a single read of the grants.
type MemberReach struct {
	groups   *GroupReach
	member   []string // the known groups of the member
	admin    bool     // an administrator without an administrators group
	personal []string // granted capabilities, which can be patterns
}

// Reach is what gives a member a capability. Nothing does when it is empty.
type Reach struct {
	Groups        []string `json:"groups"`
	Grant         bool     `json:"grant"`
	Administrator bool     `json:"administrator"` // by the sign-in settings, not by a group
}

func (r Reach) Any() bool { return len(r.Groups) > 0 || r.Grant || r.Administrator }

// MemberReach fails when the grants cannot be read: what the member may use is then unknown.
func (s *Service) MemberReach(p Person) (*MemberReach, error) {
	groups, err := s.GroupReach()
	if err != nil {
		return nil, err
	}
	out := &MemberReach{groups: groups, admin: s.isAdminPrincipal(&Principal{User: p.User, Groups: p.Groups})}
	for _, group := range p.Groups {
		if s.IsKnownGroup(group) {
			out.member = append(out.member, group)
			out.admin = out.admin && !s.cfg.Groups[group].Admin
		}
	}
	out.personal, err = s.personalGrants(p.User)
	return out, err
}

// Of names every source of capability.
func (r *MemberReach) Of(capability string) Reach {
	out := Reach{Groups: []string{}, Administrator: r.admin && strings.HasPrefix(capability, "model:managed/")}
	for _, group := range r.member {
		if r.groups.Allows(group, capability) {
			out.Groups = append(out.Groups, group)
		}
	}
	out.Grant = slices.ContainsFunc(r.personal, func(pattern string) bool {
		return r.groups.service.glob(pattern).MatchString(capability)
	})
	return out
}

// modelGrants reads the grants issued in the portal. With an error it holds what could be read.
func (s *Service) modelGrants() (map[string]ModelGroupPolicy, error) {
	st := s.activeStore()
	if st == nil {
		return map[string]ModelGroupPolicy{}, nil
	}
	return readModelGrants(context.Background(), st.sql.readDB())
}

// readModelGrants reads every grant issued in the portal. With an error it holds what could be read.
func readModelGrants(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) (map[string]ModelGroupPolicy, error) {
	out := map[string]ModelGroupPolicy{}
	rows, err := db.QueryContext(ctx, `SELECT capability, groups_json, revision FROM model_group_policies`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var failed error
	for rows.Next() {
		var capability, groupsRaw string
		var policy ModelGroupPolicy
		if err := rows.Scan(&capability, &groupsRaw, &policy.Revision); err != nil {
			return out, err
		}
		if err := json.Unmarshal([]byte(groupsRaw), &policy.Groups); err != nil {
			failed = errors.Join(failed, fmt.Errorf("grants of %s: %w", capability, err))
		}
		out[capability] = policy
	}
	return out, errors.Join(failed, rows.Err())
}

func (s *Service) groupAllowList() map[string][]string {
	granted, _ := s.modelGrants()
	out := map[string][]string{}
	for capability, policy := range granted {
		for _, group := range policy.Groups {
			out[group] = append(out[group], capability)
		}
	}
	for _, capabilities := range out {
		slices.Sort(capabilities)
	}
	return out
}

func (s *Service) ModelGroups(capability string) ModelGroupPolicy {
	st := s.activeStore()
	if st == nil {
		return ModelGroupPolicy{Groups: []string{}}
	}
	var groupsRaw string
	var rev int64
	err := st.sql.readDB().QueryRow(st.sql.rebind(`SELECT groups_json, revision FROM model_group_policies WHERE capability = ?`), capability).Scan(&groupsRaw, &rev)
	if err != nil {
		return ModelGroupPolicy{Groups: []string{}}
	}
	var groups []string
	_ = json.Unmarshal([]byte(groupsRaw), &groups)
	if groups == nil {
		groups = []string{}
	}
	return ModelGroupPolicy{Groups: groups, Revision: uint64(rev)}
}

// SetModelGroups replaces the portal grants atomically. Personal and file-based grants remain independent.
func (s *Service) SetModelGroups(capability string, expected uint64, groups []string) (ModelGroupPolicy, error) {
	return s.SetModelGroupsWithAudit(capability, expected, groups, AuditEvent{Actor: "system", AuthMethod: "internal"})
}

func (s *Service) SetModelGroupsWithAudit(capability string, expected uint64, groups []string, event AuditEvent) (ModelGroupPolicy, error) {
	event.Action, event.TargetKind, event.TargetID = "model.groups.update", "model", capability
	event.ChangedFields = []string{"groups"}
	st := s.activeStore()
	if st == nil {
		return ModelGroupPolicy{}, errors.New("group permission store unavailable")
	}
	groups = append([]string{}, groups...)
	slices.Sort(groups)
	groups = slices.Compact(groups)
	for _, group := range groups {
		if !s.IsKnownGroup(group) {
			return ModelGroupPolicy{}, fmt.Errorf("%w: %s", ErrUnknownGroup, group)
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	ctx := context.Background()
	var out ModelGroupPolicy
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var oldGroupsRaw string
		var oldRev int64
		err := tx.QueryRowContext(ctx, `SELECT groups_json, revision FROM model_group_policies WHERE capability = ?`, capability).Scan(&oldGroupsRaw, &oldRev)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var oldGroups []string
		if oldGroupsRaw != "" {
			_ = json.Unmarshal([]byte(oldGroupsRaw), &oldGroups)
		}
		if uint64(oldRev) != expected {
			return ErrGroupPolicyConflict
		}
		if slices.Equal(oldGroups, groups) {
			out = ModelGroupPolicy{Groups: append([]string{}, oldGroups...), Revision: uint64(oldRev)}
			return nil
		}
		nextRev := uint64(oldRev) + 1
		groupsJSON, err := putModelGrantTx(ctx, tx, capability, groups, nextRev)
		if err != nil {
			return err
		}
		event.Summary = "groups=" + groupsJSON
		event.Changes = []AuditChange{{Field: "groups", From: strings.Join(oldGroups, ", "), To: strings.Join(groups, ", ")}}
		if _, err := st.sql.InsertAuditEventTx(ctx, tx, event); err != nil {
			return err
		}
		out = ModelGroupPolicy{Groups: append([]string{}, groups...), Revision: nextRev}
		return nil
	})
	if err != nil {
		return ModelGroupPolicy{}, err
	}
	return out, nil
}

// putModelGrantTx writes one grant and tells the other replicas that the configuration changed.
func putModelGrantTx(ctx context.Context, tx *sql.Tx, capability string, groups []string, revision uint64) (string, error) {
	groupsJSON, err := json.Marshal(groups)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO model_group_policies (capability, groups_json, revision)
		VALUES (?, ?, ?)
		ON CONFLICT(capability) DO UPDATE SET
			groups_json = excluded.groups_json,
			revision = excluded.revision
	`, capability, string(groupsJSON), int64(revision))
	if err != nil {
		return "", err
	}
	return string(groupsJSON), bumpConfigWatermarkTx(ctx, tx)
}

const WebSearch = "tool:web-search"

// SetGroupModelsWithAudit allows and takes away models of connected providers,
// by public name, for one group. It writes everything or nothing. expected is
// the GroupReach.Revision that the caller decided on; the new one is returned.
func (s *Service) SetGroupModelsWithAudit(ctx context.Context, group, expected string, add, remove []string, event AuditEvent) (string, error) {
	return s.SetGroupAccessWithAudit(ctx, group, expected, add, remove, nil, event)
}

// SetGroupAccessWithAudit saves models and the optional search grant in one revision.
func (s *Service) SetGroupAccessWithAudit(ctx context.Context, group, expected string, add, remove []string, search *bool, event AuditEvent) (string, error) {
	if !s.IsKnownGroup(group) {
		return "", fmt.Errorf("%w: %s", ErrUnknownGroup, group)
	}
	if s.cfg.Groups[group].Admin {
		return "", fmt.Errorf("%w: %s", ErrAdminGroup, group)
	}

	want := map[string]bool{}
	for _, name := range add {
		want[managedModelPrefix+name] = true
	}
	for _, name := range remove {
		want[managedModelPrefix+name] = false
	}
	if search != nil {
		want[WebSearch] = *search
	}
	names := slices.Sorted(maps.Keys(want))
	for _, name := range names {
		if s.configAllows(group, name) {
			return "", fmt.Errorf("%w: %s", ErrConfiguredModel, name)
		}
	}
	st := s.activeStore()
	if st == nil {
		return "", errors.New("group permission store unavailable")
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	revision := expected
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		granted, err := readModelGrants(ctx, tx)
		if err != nil {
			return err
		}
		if groupRevision(granted, group) != expected {
			return ErrGroupPolicyConflict
		}
		var added, removed []string
		var changes AuditChanges
		for _, capability := range names {
			name := strings.TrimPrefix(capability, managedModelPrefix)
			policy := granted[capability]
			allowed := slices.Contains(policy.Groups, group)
			// The table, not the memory of this replica: another one may have renamed or removed the model.
			known := capability == WebSearch
			if !known {
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM deployments WHERE public_model = ? AND archived_at IS NULL)`, name).Scan(&known); err != nil {
					return err
				}
			}
			if !known {
				return fmt.Errorf("%w: %s", ErrUnknownModel, name)
			}
			if allowed == want[capability] {
				continue
			}
			groups := slices.DeleteFunc(slices.Clone(policy.Groups), func(g string) bool { return g == group })
			if want[capability] {
				groups = append(groups, group)
				if capability != WebSearch {
					added = append(added, name)
				}
			} else {
				if capability != WebSearch {
					removed = append(removed, name)
				}
			}
			slices.Sort(groups)
			if groups == nil {
				groups = []string{}
			}
			if _, err := putModelGrantTx(ctx, tx, capability, groups, policy.Revision+1); err != nil {
				return err
			}
			granted[capability] = ModelGroupPolicy{Groups: groups}
			if capability == WebSearch {
				changes.Add("", "web_search", fmt.Sprint(allowed), fmt.Sprint(!allowed))
			}
		}
		if len(added)+len(removed)+len(changes.List) == 0 {
			return nil
		}
		// One change holds all names: a list of changes is cut after fifty.
		changes.Add("", "models_added", "", strings.Join(added, ", "))
		changes.Add("", "models_removed", "", strings.Join(removed, ", "))
		event.Action, event.TargetKind, event.TargetID = "group.models.update", "group", group
		event.ChangedFields, event.Changes = changes.Fields(), changes.List
		revision = groupRevision(granted, group)
		_, err = st.sql.InsertAuditEventTx(ctx, tx, event)
		return err
	})
	if err != nil {
		return "", err
	}
	return revision, nil
}
