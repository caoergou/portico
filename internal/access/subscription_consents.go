package access

// Distribution consent of subscription accounts (subscription_quota). A record
// is a settings document, so a write is revision-checked, audited in the same
// transaction, seen by other replicas and copied to PostgreSQL like any setting.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/subscription"
)

// The setting kind is also the audit kind, so decisions appear in the history
// of their connection.
const (
	subscriptionConsentKind = "connection"
	billingSubscription     = "subscription_quota"
	SubscriptionNone        = "none"
	SubscriptionApproved    = "approved"
	SubscriptionRevoked     = "revoked"
	subscriptionOnlyKind    = "subscription_only"
)

// SubscriptionPlan identifies what an approval was given for. CreatedAt tells an
// account from a later one with the same ID. Name only labels the plan and does
// not take part in comparisons.
type SubscriptionPlan struct {
	Provider  string    `json:"provider"`
	Name      string    `json:"plan,omitempty"`
	BaseURL   string    `json:"base_url"`
	CreatedAt time.Time `json:"account_created_at"`
	// Credential is a CredentialRef, so an approval ends with its credential.
	Credential string `json:"credential_ref"`
}

func (p SubscriptionPlan) SameAs(other SubscriptionPlan) bool {
	return p.Provider == other.Provider && p.BaseURL == other.BaseURL && p.CreatedAt.Equal(other.CreatedAt) && p.Credential == other.Credential
}

// CredentialRef tells one credential of an account from the next: the variable
// it comes from and when a key was saved. Nothing in it is taken from the key.
func CredentialRef(env string, saved *time.Time) string {
	if saved == nil {
		return env
	}
	return env + "@" + formatTimeRFC3339Nano(*saved)
}

// SubscriptionConsent approves a source for the organization's existing
// model grants. The eligible people and service accounts are never stored.
type SubscriptionConsent struct {
	Plugin       *subscription.ProviderPlugin `json:"provider_plugin,omitempty"`
	Simultaneous bool                         `json:"simultaneous,omitempty"`
	// The gateway seals the review against concurrent approval and pause changes.
	ReviewedAt   *ConfigRevisionWatermark  `json:"-"`
	RoutingRef   string                    `json:"routing_ref,omitempty"`
	Attribution  *subscription.Attribution `json:"attribution,omitempty"`
	AgreementRef string                    `json:"agreement_ref,omitempty"`
	PlanFee      *subscription.Fee         `json:"plan_fee,omitempty"`
	OperationID  string                    `json:"-"`
	// Written atomically under each public name, independently of the
	// connection's lifetime. Computed by the host, never supplied by a client.
	Boundaries     map[string]SpendingBoundary   `json:"-"`
	Scope          map[string]SubscriptionTarget `json:"scope,omitempty"`
	State          string                        `json:"state"`
	Revision       int64                         `json:"revision"`
	Automation     bool                          `json:"automation"`
	Authorized     bool                          `json:"provider_authorized"`
	HardStop       bool                          `json:"stops_at_limit"`
	ProtectedNames []string                      `json:"protected_names,omitempty"`
	Plan           SubscriptionPlan              `json:"plan"`
	TermsURL       string                        `json:"terms_url,omitempty"`
	NoticeSHA256   string                        `json:"notice_sha256,omitempty"`
	ApprovedBy     string                        `json:"approved_by,omitempty"`
	ApprovedAt     *time.Time                    `json:"approved_at,omitempty"`
}

func (c SubscriptionConsent) Active() bool { return c.State == SubscriptionApproved }

func ReadSubscriptionConsent(ctx context.Context, repo ConfigRepository, id string, plan SubscriptionPlan) (SubscriptionConsent, error) {
	return readSubscriptionConsent(func(target string, value any) (int64, error) {
		return repo.ReadSetting(ctx, subscriptionConsentKind, target, value)
	}, id, plan)
}

func readSubscriptionConsent(read func(string, any) (int64, error), id string, plan SubscriptionPlan) (SubscriptionConsent, error) {
	none := SubscriptionConsent{State: SubscriptionNone, Plan: plan}
	var saved SubscriptionConsent
	revision, err := read(id, &saved)
	if err != nil {
		return none, err
	}
	if revision == 0 {
		return none, nil
	}
	saved.Revision = revision
	if saved.State == SubscriptionApproved && (!saved.Plan.SameAs(plan) || !saved.Authorized || !saved.HardStop) {
		saved.State = SubscriptionNone
	}
	return saved, nil
}

// persistedAccount is what the store says about an account now, which another
// replica may have changed.
type persistedAccount struct {
	revision uint64
	billing  string
	plan     SubscriptionPlan
}

// stored sets what the store keeps as text.
func (p *SubscriptionPlan) stored(created, env string, saved sql.NullString) error {
	at, err := parseNullTime(saved)
	if err != nil {
		return err
	}
	p.Credential = CredentialRef(env, at)
	p.CreatedAt, err = parseTimeFlexible(created)
	return err
}

// StoredAccount is an account and the documents about its consent, read in one
// statement.
type StoredAccount struct {
	MeteredStandby     bool
	DeploymentRevision int64
	SlotRevision       int64
	Name               string
	Subscription       bool
	Free               bool
	Plan               SubscriptionPlan
	revision           int64
	document           string
	directRev          int64
	directDoc          string
	aliasRev           int64
	aliasDoc           string
}

// ReadStoredAccount returns the account as other replicas see it, or nil when it
// is gone. shared is false for a store with one writer, whose memory is current.
func ReadStoredAccount(ctx context.Context, repo ConfigRepository, id, deployment, asked string, previous []string) (a *StoredAccount, shared bool, err error) {
	s, ok := repo.(*SQLiteStore)
	if !ok || s.Dialect().IsSingleWriter() {
		return nil, false, nil
	}
	if s.closed.Load() {
		return nil, true, errors.New("the store is closed")
	}
	a = &StoredAccount{}
	var created, env, own string
	var saved sql.NullString
	// A new subscription can demote a paid route without touching that
	// route's revision. Include the other plans in the same database read.
	args := []any{billingSubscription, billingSubscription}
	condition := "(sub.public_model=d.public_model AND sub.priority>=d.priority)"
	if len(previous) > 0 {
		condition += " OR sub.public_model IN (" + strings.Repeat("?,", len(previous)-1) + "?)"
		for _, model := range previous {
			args = append(args, model)
		}
	}
	args = append(args, deployment, asked, subscriptionConsentKind, billingSubscription, subscriptionOnlyKind, subscriptionOnlyKind, asked, id)
	err = s.readDB().QueryRowContext(ctx, s.rebind(`SELECT c.name, c.base_url, c.created_at, c.credential_env, c.secret_updated_at,
		COALESCE(b.billing_mode, '') = ?, COALESCE(b.billing_mode, '') = 'free_pool', COALESCE(p.provider_id, ''), COALESCE(q.revision, 0), COALESCE(q.value, ''),
		COALESCE(d.revision, -1), COALESCE(m.revision, 0),
		EXISTS (SELECT 1 FROM channel_billing_policies bp
			JOIN deployments sub ON sub.channel_id=bp.channel_id
			JOIN channels owner ON owner.id=bp.channel_id
			WHERE bp.billing_mode=? AND sub.archived_at IS NULL AND owner.archived_at IS NULL AND (`+condition+`)),
		COALESCE(bd.revision, 0), COALESCE(bd.value, ''),
		COALESCE(ba.revision, 0), COALESCE(ba.value, '')
		FROM channels c
		LEFT JOIN deployments d ON d.channel_id=c.id AND d.id=? AND d.enabled=1 AND d.archived_at IS NULL
		LEFT JOIN model_slots m ON m.name=? AND m.primary_model<>''
		LEFT JOIN channel_billing_policies b ON b.channel_id = c.id
		LEFT JOIN channel_providers p ON p.channel_id = c.id
		LEFT JOIN quota_settings q ON q.kind = ? AND q.target = c.id AND b.billing_mode = ?
		LEFT JOIN quota_settings bd ON bd.kind = ? AND bd.target = d.public_model
		LEFT JOIN quota_settings ba ON ba.kind = ? AND ba.target = ?
		WHERE c.id = ? AND c.archived_at IS NULL`), args...).
		Scan(&a.Name, &a.Plan.BaseURL, &created, &env, &saved, &a.Subscription, &a.Free, &a.Plan.Provider, &a.revision, &own, &a.DeploymentRevision, &a.SlotRevision, &a.MeteredStandby, &a.directRev, &a.directDoc, &a.aliasRev, &a.aliasDoc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, true, nil
	}
	if err == nil {
		err = a.Plan.stored(created, env, saved)
	}
	a.document = own
	return a, true, err
}

// SpendingBoundaries decodes the subscription_only rows joined into ReadStoredAccount.
func (a *StoredAccount) SpendingBoundaries(publicModel, asked string) (direct, alias SpendingBoundary, err error) {
	if a == nil {
		return SpendingBoundary{}, SpendingBoundary{}, nil
	}
	if a.directRev != 0 {
		if err = decodeSpendingBoundary(a.directRev, a.directDoc, &direct); err != nil {
			return SpendingBoundary{}, SpendingBoundary{}, err
		}
	}
	if asked != "" && asked != publicModel && a.aliasRev != 0 {
		if err = decodeSpendingBoundary(a.aliasRev, a.aliasDoc, &alias); err != nil {
			return SpendingBoundary{}, SpendingBoundary{}, err
		}
	}
	return direct, alias, nil
}

// Consent is the decision that was stored with the account of this ID.
func (a *StoredAccount) Consent(id string) (SubscriptionConsent, error) {
	return readSubscriptionConsent(func(target string, value any) (int64, error) {
		if target == id && a.revision == 0 {
			return 0, nil
		}
		return a.revision, json.Unmarshal([]byte(a.document), value)
	}, id, a.Plan)
}

func (s *SQLiteStore) readAccountTx(ctx context.Context, tx *sql.Tx, id string) (a persistedAccount, found bool, err error) {
	var created, env string
	var saved sql.NullString
	err = tx.QueryRowContext(ctx, s.rebind(`SELECT c.revision, c.base_url, c.created_at, c.credential_env, c.secret_updated_at,
		COALESCE(b.billing_mode, ''), COALESCE(p.provider_id, '') FROM channels c
		LEFT JOIN channel_billing_policies b ON b.channel_id = c.id
		LEFT JOIN channel_providers p ON p.channel_id = c.id WHERE c.id = ?`), id).
		Scan(&a.revision, &a.plan.BaseURL, &created, &env, &saved, &a.billing, &a.plan.Provider)
	if errors.Is(err, sql.ErrNoRows) {
		return a, false, nil
	}
	if err != nil {
		return a, false, err
	}
	if err := a.plan.stored(created, env, saved); err != nil {
		return a, false, err
	}
	return a, true, nil
}

var ErrSubscriptionActive = errors.New("the subscription account is still distributed")

// guardSubscriptionsTx is the one rule of routing writes around subscriptions. It
// runs in the transaction of the write, against what the store holds then.
func (s *SQLiteStore) guardSubscriptionsTx(ctx context.Context, tx *sql.Tx, channels []ChannelRecord) error {
	for _, next := range channels {
		old, found, err := s.readAccountTx(ctx, tx, next.ID)
		if err != nil {
			return err
		}
		if !found || old.billing != billingSubscription {
			continue
		}
		// A row without a provider predates the column; the write fills it in.
		if old.plan.Provider == "" {
			old.plan.Provider = next.ProviderID
		}
		moved := next.BillingMode != billingSubscription || next.BaseURL != old.plan.BaseURL || next.ProviderID != old.plan.Provider
		if !moved {
			continue
		}
		consent, err := readSubscriptionConsent(func(target string, value any) (int64, error) {
			return readQuotaSetting(ctx, tx, s.rebind, subscriptionConsentKind, target, value)
		}, next.ID, old.plan)
		if err != nil {
			return err
		}
		if consent.Active() || (consent.State == SubscriptionRevoked && next.BillingMode == "") {
			return ErrSubscriptionActive
		}
	}
	return nil
}

// WriteSubscriptionConsent stores next at next.Revision, the revision the
// caller read, together with its one audit record. The account must still be the
// one the caller saw, at connectionRevision.
func WriteSubscriptionConsent(ctx context.Context, repo ConfigRepository, id string, connectionRevision uint64, next SubscriptionConsent, ev AuditEvent) error {
	st, ok := repo.(*SQLiteStore)
	if !ok {
		return errors.New("subscription consent needs the database store")
	}
	ev.TargetKind, ev.TargetID = subscriptionConsentKind, id
	return st.WithTx(ctx, func(tx *sql.Tx) error {
		now, found, err := st.readAccountTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if now.plan.Provider == "" {
			now.plan.Provider = next.Plan.Provider
		}
		if !found || now.revision != connectionRevision || now.billing != billingSubscription || !now.plan.SameAs(next.Plan) {
			return ErrQuotaSettingsConflict
		}
		if next.Active() && next.ReviewedAt != nil {
			current, err := scanConfigWatermark(tx.QueryRowContext(ctx, configWatermarkSelectSQL))
			if err != nil {
				return err
			}
			if current != *next.ReviewedAt {
				return ErrQuotaSettingsConflict
			}
		}
		// The name outlives its last account. Persist its fee boundary with
		// the decision, so a rename, removal or stale replica cannot enable
		// metered fallback. An independent paid model keeps its own name.
		if next.Active() {
			for name, boundary := range next.Boundaries {
				if name == "" || boundary.Owner != id {
					return ErrQuotaSettingsConflict
				}
				data, err := json.Marshal(boundary)
				if err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, st.rebind(`INSERT INTO quota_settings(kind,target,revision,value) VALUES(?,?,1,?)
					ON CONFLICT(kind,target) DO UPDATE SET revision=quota_settings.revision+1, value=excluded.value`), subscriptionOnlyKind, name, string(data)); err != nil {
					return err
				}
			}
		}
		if err = st.insertSubscriptionReceipt(ctx, tx, id, next); err != nil {
			return err
		}
		_, err = st.WriteQuotaSettingTx(ctx, tx, next.Revision, next, ev)
		return err
	})
}

// SpendingBoundary outlives the last subscription under this name. Only
// individually reviewed metered destinations can retain their existing role.
type SpendingBoundary struct {
	QualifiedModel string            `json:"qualified_model,omitempty"`
	Owner          string            `json:"owner"`
	Paid           map[string]string `json:"paid,omitempty"`
}

func decodeSpendingBoundary(rev int64, raw string, out *SpendingBoundary) error {
	if rev == 0 {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		return err
	}
	if out.Owner == "" {
		return ErrStoreUnreadable
	}
	return nil
}

func ReadSpendingBoundary(ctx context.Context, repo ConfigRepository, name string) (SpendingBoundary, error) {
	var boundary SpendingBoundary
	if repo == nil || name == "" {
		return boundary, nil
	}
	rev, err := repo.ReadSetting(ctx, subscriptionOnlyKind, name, &boundary)
	if err == nil && rev != 0 && boundary.Owner == "" {
		return SpendingBoundary{}, ErrStoreUnreadable
	}
	return boundary, err
}

// ReadSpendingBoundaries reads multiple subscription_only boundaries in batched queries.
func ReadSpendingBoundaries(ctx context.Context, repo ConfigRepository, names ...string) (map[string]SpendingBoundary, error) {
	out := map[string]SpendingBoundary{}
	if repo == nil {
		return out, nil
	}
	var unique []string
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		unique = append(unique, name)
	}
	if len(unique) == 0 {
		return out, nil
	}
	s, ok := repo.(*SQLiteStore)
	if !ok {
		for _, name := range unique {
			b, err := ReadSpendingBoundary(ctx, repo, name)
			if err != nil {
				return nil, err
			}
			if b.Owner != "" {
				out[name] = b
			}
		}
		return out, nil
	}
	if s == nil || s.closed.Load() || s.readDB() == nil {
		return nil, ErrStoreUnreadable
	}
	for start := 0; start < len(unique); start += groupLookupChunkSize {
		chunk := unique[start:min(start+groupLookupChunkSize, len(unique))]
		args := make([]any, 0, 1+len(chunk))
		args = append(args, subscriptionOnlyKind)
		for _, name := range chunk {
			args = append(args, name)
		}
		query := `SELECT target, revision, value FROM quota_settings WHERE kind = ? AND target IN (` + strings.Repeat("?,", len(chunk)-1) + `?)`
		rows, err := s.readDB().QueryContext(ctx, s.rebind(query), args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var target, raw string
			var rev int64
			if err := rows.Scan(&target, &rev, &raw); err != nil {
				_ = rows.Close()
				return nil, err
			}
			var b SpendingBoundary
			if err := decodeSpendingBoundary(rev, raw, &b); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if b.Owner != "" {
				out[target] = b
			}
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SpendingBoundaryNames reads the public names reserved by subscription
// decisions in one query, including decisions that have since been withdrawn.
func SpendingBoundaryNames(ctx context.Context, repo ConfigRepository) (map[string]bool, error) {
	if repo == nil {
		return nil, nil
	}
	s, ok := repo.(*SQLiteStore)
	if !ok || s == nil || s.closed.Load() || s.readDB() == nil {
		return nil, ErrStoreUnreadable
	}
	rows, err := s.readDB().QueryContext(ctx, s.rebind("SELECT target FROM quota_settings WHERE kind=?"), subscriptionOnlyKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names[name] = true
	}
	return names, rows.Err()
}

// SubscriptionTarget binds the actual model and the fixed names reviewed.
type SubscriptionTarget struct {
	SupplierName string `json:"supplier_name,omitempty"`
	ManagedName  string `json:"managed_name,omitempty"`
	Endpoint     string `json:"endpoint"`
	Model        string `json:"model"`
	Upstream     string `json:"upstream"`
	Protocol     string `json:"protocol"`

	Slots map[string]int64 `json:"slots,omitempty"`
}
