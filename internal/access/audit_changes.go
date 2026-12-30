package access

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/caoergou/tollarch/internal/config"
)

// AuditChange is one field a write changed. A secret is recorded as replaced,
// never with a value.
type AuditChange struct {
	Subject  string `json:"subject,omitempty"` // the route changed inside an account write
	Field    string `json:"field"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Replaced bool   `json:"replaced,omitempty"`
	// Named: From and To hold the names of members at that time. Earlier
	// versions recorded their IDs in the same fields.
	Named bool `json:"named,omitempty"`
}

// maxAuditChanges bounds one event. An account can hold hundreds of routes.
const maxAuditChanges = 50

// AuditChanges collects the fields that differ between two states.
type AuditChanges struct {
	List []AuditChange
	More int
}

// Add records a field only when its value changed.
func (c *AuditChanges) Add(subject, field, from, to string) {
	if from != to {
		c.append(AuditChange{Subject: subject, Field: field, From: from, To: to})
	}
}

// AddNames records members by name. Two members can have the same name, so the
// caller decides whether something changed.
func (c *AuditChanges) AddNames(field, from, to string) {
	c.append(AuditChange{Field: field, From: from, To: to, Named: true})
}

// Replace records a changed secret or opaque value without storing it.
func (c *AuditChanges) Replace(field string) {
	c.append(AuditChange{Field: field, Replaced: true})
}

func (c *AuditChanges) append(change AuditChange) {
	if len(c.List) == maxAuditChanges {
		c.More++
		return
	}
	c.List = append(c.List, change)
}

// Fields lists the changed field names once each, in order.
func (c *AuditChanges) Fields() []string {
	out := []string{}
	seen := map[string]bool{}
	for _, change := range c.List {
		if !seen[change.Field] {
			seen[change.Field] = true
			out = append(out, change.Field)
		}
	}
	return out
}

// SafeKeyLabel formats a key's human-readable name and safe prefix for audit
// logs. It never accepts or includes a secret key value.
func SafeKeyLabel(name, prefix string) string {
	name = strings.TrimSpace(name)
	prefix = strings.TrimSpace(prefix)
	if prefix != "" && !strings.HasSuffix(prefix, "…") && !strings.HasSuffix(prefix, "...") {
		prefix += "…"
	}
	switch {
	case name != "" && prefix != "":
		return name + " (" + prefix + ")"
	case name != "":
		return name
	case prefix != "":
		return prefix
	default:
		return ""
	}
}

// CleanCapabilityLabel strips internal capability prefixes (e.g. "model:managed/")
// so audit target names and changes stay human-readable.
func CleanCapabilityLabel(capName string) string {
	s := strings.TrimSpace(capName)
	s = strings.TrimPrefix(s, "model:")
	s = strings.TrimPrefix(s, "managed/")
	return s
}

const principalNameQuery = `SELECT name, email FROM principals WHERE id = ?`

// principalNameTx reads the name the change history records for user. It returns
// the error: PostgreSQL has already aborted the transaction by then.
func (s *Service) principalNameTx(ctx context.Context, tx *sql.Tx, rebind func(string) string, user string) (string, error) {
	return s.principalName(user, tx.QueryRowContext(ctx, rebind(principalNameQuery), user))
}

// memberLabelTx names a member in a change, by ID when no name is known.
func (s *Service) memberLabelTx(ctx context.Context, st *SQLiteStore, tx *sql.Tx, user string) (string, error) {
	if user == "" {
		return "", nil
	}
	name, err := s.principalNameTx(ctx, tx, st.rebind, user)
	return cmp.Or(name, user), err
}

// PrincipalName returns the name or email of user, or "" when neither is recorded.
func (s *Service) PrincipalName(ctx context.Context, user string) (string, error) {
	st := s.activeStore()
	if st == nil || st.sql == nil {
		return "", nil
	}
	return s.principalName(user, st.sql.readDB().QueryRowContext(ctx, st.sql.rebind(principalNameQuery), user))
}

func (s *Service) principalName(user string, row *sql.Row) (string, error) {
	var stored config.User
	if err := row.Scan(&stored.Name, &stored.Email); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return personName(stored, s.cfg.Users[user]), nil
}

// personName is the one rule for what a person is called: the name, else the
// email, each from the store before the configuration file. It is "" without
// either; where something must stand, that is the ID.
func personName(stored, configured config.User) string {
	for _, candidate := range []string{stored.Name, configured.Name, stored.Email, configured.Email} {
		if candidate = strings.TrimSpace(candidate); candidate != "" {
			return candidate
		}
	}
	return ""
}

// auditDetailPrefix marks a summary that carries structured detail. Older rows
// and older binaries treat the column as plain text, so no schema change is needed.
const auditDetailPrefix = "tollarch-audit/1 "

type auditDetail struct {
	Summary      string                       `json:"summary,omitempty"`
	TargetName   string                       `json:"target_name,omitempty"`
	Failure      string                       `json:"failure,omitempty"`
	Changes      []AuditChange                `json:"changes,omitempty"`
	MoreChanges  int                          `json:"more_changes,omitempty"`
	RetiredSlots map[string]retiredSlotGrants `json:"retired_slots,omitempty"`
}

func encodeAuditSummary(ev AuditEvent) (string, error) {
	if ev.TargetName == "" && ev.Failure == "" && len(ev.Changes) == 0 && len(ev.retiredSlots) == 0 {
		return ev.Summary, nil
	}
	raw, err := json.Marshal(auditDetail{ev.Summary, ev.TargetName, ev.Failure, ev.Changes, ev.MoreChanges, ev.retiredSlots})
	return auditDetailPrefix + string(raw), err
}

func decodeAuditSummary(ev *AuditEvent) {
	raw, ok := strings.CutPrefix(ev.Summary, auditDetailPrefix)
	if !ok {
		raw, ok = strings.CutPrefix(ev.Summary, "portico-audit/1 ")
	}
	var d auditDetail
	if !ok || json.Unmarshal([]byte(raw), &d) != nil {
		return
	}
	ev.Summary, ev.TargetName, ev.Failure, ev.Changes, ev.MoreChanges = d.Summary, d.TargetName, d.Failure, d.Changes, d.MoreChanges
	ev.retiredSlots = d.RetiredSlots
}
