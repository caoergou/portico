package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
	"github.com/caoergou/tollarch/internal/seal"
)

func (m demoModel) card(cat *catalog.Catalog) (catalog.Model, bool) {
	if m.list == "" {
		yes := true
		return catalog.Model{ID: m.upstream, Name: m.name, Family: "gpt", Context: 200000, MaxOutput: demoMaxOutput, ToolCall: &yes, Reasoning: &yes, StructuredOutput: &yes, Modalities: &catalog.Modalities{Input: []string{"text"}}}, true
	}
	card, ok := cat.Lookup(m.list, m.model)
	card.ID, card.Name = m.upstream, m.name
	return card, ok
}

func demoCatalog(cat *catalog.Catalog) {
	models := map[string][]catalog.Model{}
	for _, m := range demoModels {
		if m.account == reserveAccount {
			continue
		}
		card, _ := m.card(cat)
		models[m.account] = append(models[m.account], card)
	}
	cat.SetProviderModels(models)
}

func demoUsers() map[string]config.User {
	users := map[string]config.User{}
	for _, m := range demoTeam {
		users[m.id] = config.User{Name: m.name, Email: m.email(), Groups: m.groups}
	}
	return users
}

// demoTx lets the ledger write all records in one transaction.
type demoTx struct{ tx *sql.Tx }

func (d demoTx) WithTx(_ context.Context, fn func(*sql.Tx) error) error { return fn(d.tx) }

// seedDemo fills a new store. The key is the one that the terminal shows.
func seedDemo(ctx context.Context, store *access.SQLiteStore, cat *catalog.Catalog, base string, now time.Time) (string, *demoHistory, error) {
	h, err := newDemoHistory(cat, base, now)
	if err != nil {
		return "", nil, err
	}
	key, prefix, err := access.GenerateNamedDemoKey("bob")
	if err != nil {
		return "", nil, err
	}
	_, dataMonth := h.monthlyLimits()
	for id, name := range demoGroupNames {
		pool := access.GroupSharedPool{GroupID: id, Name: name}
		if id == "data" {
			pool.SharedPoolEnabled, pool.SharedPoolMonthlyMicros = true, dataMonth
		}
		if err := store.UpsertGroupSharedPool(ctx, pool); err != nil {
			return "", nil, err
		}
	}
	err = store.WithTx(ctx, func(tx *sql.Tx) error {
		s := demoSeed{ctx: ctx, tx: tx, store: store, now: h.now}
		if err := cmp.Or(s.models(base, h), s.people(h, key, prefix), s.decisions(h)); err != nil {
			return err
		}
		ledger, err := meter.NewWithStore(demoTx{tx})
		if err != nil {
			return err
		}
		for _, row := range h.rows {
			if err := ledger.RecordDurable(row); err != nil {
				return err
			}
		}
		return nil
	})
	if err := cmp.Or(err, h.recordHealth(ctx, store)); err != nil {
		return "", nil, fmt.Errorf("fill the demo: %w", err)
	}
	for _, r := range h.rows {
		if r.User == "omar" && r.Time.After(h.now.Add(-24*time.Hour)) {
			_, err := store.ChangeSessionPause(ctx, r.SessionKeyHash, "", 0, h.now.Add(24*time.Hour), h.now, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: h.id()[:16]})
			if err != nil {
				return "", nil, err
			}
			break
		}
	}
	return key, h, nil
}

// recordHealth repeats what routing noted about the refusals of the last day.
func (h *demoHistory) recordHealth(ctx context.Context, store *access.SQLiteStore) error {
	var changes []access.RouteHealthChange
	for _, r := range h.rows {
		if len(r.Attempts) < 2 || r.Time.Before(h.now.Add(-24*time.Hour)) {
			continue
		}
		change := access.RouteHealthChange{Time: r.Time.Add(time.Second), ConnectionID: r.Attempts[0].ConnectionID, PublicModel: demoModelNamed(r.RequestedModel).public, State: "cooldown", RequestID: r.RequestID}
		back := change
		back.Time, back.State, back.RequestID = change.Time.Add(40*time.Second), "healthy", ""
		if r.Attempts[0].HTTPStatus == 401 {
			change.State = "credential_paused"
			changes = append(changes, change)
		} else {
			changes = append(changes, change, back)
		}
	}
	return store.RecordRouteHealth(ctx, changes)
}

// demoSeed writes the settings of the team.
type demoSeed struct {
	ctx   context.Context
	tx    *sql.Tx
	store *access.SQLiteStore
	now   time.Time
}

func (s demoSeed) exec(query string, args ...any) error {
	_, err := s.tx.ExecContext(s.ctx, query, args...)
	return err
}

func demoTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func (s demoSeed) models(base string, h *demoHistory) error {
	setUp := s.now.AddDate(0, 0, -40)
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		return err
	}
	if err := s.store.UpsertProxyTx(s.ctx, s.tx, access.ProxyRecord{ID: "proxy-demo", Name: "Demo relay", Scheme: "http", Address: strings.TrimPrefix(base, "http://"), Revision: 1, CreatedAt: setUp, UpdatedAt: setUp}); err != nil {
		return err
	}
	for _, a := range demoAccounts {
		record := access.ChannelRecord{ID: a.id, ProviderID: a.providerID(), Name: a.name, BaseURL: base + a.path, Proxy: "direct", Weight: 1, Revision: 1,
			CreatedAt: setUp, UpdatedAt: setUp, DefaultGroups: []string{"engineering"}}
		cred, err := kr.SealOriginSecret(seal.KindChannel, a.id, record.BaseURL, []byte("fictional-demo-only-"+a.id))
		if err != nil {
			return err
		}
		record.SealedSecret, record.SecretMaskedHint, record.SecretKeyVersion, record.SecretUpdatedAt = &cred.Envelope, &cred.MaskedHint, &cred.KeyVersion, &setUp
		if a.id == reserveAccount {
			record.Proxy, record.PreferredCurrency = "proxy-demo", "CNY"
			record.DisabledSince = map[string]time.Time{"": s.now.Add(-4*time.Hour + time.Minute)}
		}
		for _, m := range demoModels {
			if m.account != a.id {
				continue
			}
			var rate *string
			list, model := m.list, m.model
			if m.account == reserveAccount {
				rate = &h.reserveRate
				list, model = "", ""
			}
			// Routes accept a subset of the catalog's input types.
			inputs := slices.DeleteFunc(slices.Clone(h.cards[m.deployment()].Modalities.Input), func(v string) bool { return v != "text" && v != "image" && v != "video" })
			var disabledAt *time.Time
			if a.id == reserveAccount {
				at := record.DisabledSince[""]
				record.DisabledSince[m.public] = at
				disabledAt = &at
			}
			record.Deployments = append(record.Deployments, access.DeploymentRecord{ID: m.deployment(), ChannelID: a.id, Name: m.name, Protocol: a.protocol, PublicModel: m.public,
				UpstreamModel: m.upstream, Priority: a.priority, Weight: a.weight, InputModalities: inputs, OfficialList: list, OfficialModel: model, RateCardID: rate, Enabled: a.id != reserveAccount, EverEnabled: true, OffWithSupplier: a.id == reserveAccount, DisabledAt: disabledAt, Revision: 1, CreatedAt: setUp, UpdatedAt: setUp})
			if a.id == reserveAccount { // same public model and group policy
				continue
			}
			groups, _ := json.Marshal(m.groups)
			if err := s.exec(`INSERT INTO model_group_policies (capability, groups_json, revision) VALUES (?, ?, 1)`, "model:managed/"+m.public, string(groups)); err != nil {
				return err
			}
		}
		if a.id == "demo-openai" {
			// The demo uses official rates while two provider notices await review.
			record.AutoSync = true
			snapshot := fmt.Sprintf(`{"last_synced_at":%q,"list_address":%q,"upstream":[],"changes":[
    {"kind":"price","model":"gpt-6.2-sol-demo","source":"list","observed":%q,
     "before":{"currency":"USD","input_microdollars_per_1m":2000000,"output_microdollars_per_1m":10000000,"cache_read_microdollars_per_1m":100000,"cache_write_microdollars_per_1m":2500000},
     "after":{"currency":"USD","input_microdollars_per_1m":2400000,"output_microdollars_per_1m":12000000,"cache_read_microdollars_per_1m":120000,"cache_write_microdollars_per_1m":3000000}},
    {"kind":"retirement","model":"gpt-6-luna-demo","source":"list","observed":%q,"date":%q,"successor":"gpt-6.2-sol-demo"}]}`,
				demoTime(s.now), provider.CatalogURLForConnection(a.id, record.BaseURL), demoTime(s.now.Add(-time.Hour)), demoTime(s.now.Add(-time.Hour)), s.now.AddDate(0, 0, 30).Format(time.DateOnly))
			record.SyncStateJSON = &snapshot
		}
		if err := s.store.UpsertChannelTx(s.ctx, s.tx, record); err != nil {
			return err
		}
	}
	for name, models := range demoFixedNames {
		backup, _ := json.Marshal(models[1:])
		if err := s.exec(`INSERT INTO model_slots (name, primary_model, fallback_models_json, allow_member_override, revision, updated_by, updated_at) VALUES (?, ?, ?, 0, 1, 'alice', ?)`,
			name, models[0], string(backup), demoTime(setUp)); err != nil {
			return err
		}
	}
	return nil
}

func (s demoSeed) people(h *demoHistory, key, prefix string) error {
	joinedAt := s.now.AddDate(0, 0, -40)
	joined := demoTime(joinedAt)
	// The pool store uses the wall clock. Data existed when the team joined.
	if err := s.exec("UPDATE groups SET created_at=?, updated_at=? WHERE id='data'", joined, demoTime(h.dataSince)); err != nil {
		return err
	}
	var workshop time.Time
	last := map[string]time.Time{}
	for _, r := range h.rows {
		if r.KeyID == "key-demo-workshop" {
			workshop = r.Time
			continue
		}
		last[r.User] = r.Time
	}
	addKey := func(id, user, name, prefix, raw string, valid bool, used any) error {
		if err := s.exec(`INSERT INTO api_keys (id, user_id, name, prefix, key_hash, crc32_valid, scopes_json, principal_kind, created_at, last_used_at) VALUES (?, ?, ?, ?, ?, ?, '[]', 'human', ?, ?)`,
			id, user, name, prefix, sha256Hex(raw), valid, joined, used); err != nil {
			return err
		}
		_, err := s.store.InsertAuditEventTx(s.ctx, s.tx, access.AuditEvent{
			RequestID: h.id()[:16], Actor: user, AuthMethod: "oidc_session", Action: "person.key.create", TargetKind: "person",
			TargetID: user, TargetName: demoPerson(user).name, Summary: "key_id=" + id, ChangedFields: []string{"keys"},
			Changes: []access.AuditChange{{Field: "key_created", To: access.SafeKeyLabel(name, prefix)}}, CreatedAt: joinedAt,
		})
		return err
	}
	for _, m := range demoTeam {
		groups, _ := json.Marshal(m.groups)
		if err := s.exec(`INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, created_at, updated_at, primary_billing_group_id)
			VALUES (?, ?, ?, ?, 'sign-in', 1, 'human', ?, ?, ?)`, m.id, m.name, m.email(), string(groups), joined, joined, m.team()); err != nil {
			return err
		}
		// Known keys exist only for the accounts that everybody can sign in with.
		raw, shown := "pk-"+m.id+"-demo", "pk-"+m.id
		if !slices.Contains([]string{"alice", "bob", "carol"}, m.id) {
			var err error
			if raw, shown, err = access.GenerateNamedDemoKey(m.id); err != nil {
				return err
			}
		}
		if err := addKey("key-demo-"+m.id, m.id, m.id+"-laptop", shown, raw, access.ValidateKeyFormat(raw), demoTime(last[m.id])); err != nil {
			return err
		}
	}
	if err := s.exec(`INSERT INTO principals (id,name,groups_json,source,provisioned,principal_kind,created_at,updated_at,primary_billing_group_id) VALUES
 (?,?,'["data"]','service',0,'service',?,?,'data'),
 ('sam','Sam Lee','["product"]','sign-in',1,'human',?,?,'product')`, reportID, report.name, joined, joined, joined, joined); err != nil {
		return err
	}
	// Only expired sessions, without a cookie. The offline address
	// database recognizes this public DNS address as Shanghai.
	for _, user := range []string{"alice", "bob"} {
		start := s.now.Add(-36 * time.Hour)
		if err := s.exec(`INSERT INTO sign_ins (id,user_id,version,method,browser,system,address,created_ms,active_ms,expires_ms,ended_ms)
 VALUES (?,?, '', ?, 'Firefox','Linux','202.96.209.5',?,?,?,?)`, h.id(), user, access.SignInSingleSignOn, start.UnixMilli(), start.Add(time.Hour).UnixMilli(), start.Add(12*time.Hour).UnixMilli(), start.Add(12*time.Hour).UnixMilli()); err != nil {
			return err
		}
	}
	if err := s.exec(`INSERT INTO service_accounts (id,owner,revision) VALUES (?,'alice',2)`, reportID); err != nil {
		return err
	}
	issued := joinedAt.Add(time.Minute)
	raw, shown, err := access.GenerateNamedDemoKey("weekly")
	if err != nil {
		return err
	}
	if err := s.exec(`INSERT INTO api_keys (id,user_id,name,prefix,key_hash,crc32_valid,scopes_json,principal_kind,created_at,last_used_at)
 VALUES (?,?,'report-job',?,?,1,'[]','service',?,?)`, "key-demo-"+reportID, reportID, shown, sha256Hex(raw), demoTime(issued), demoTime(last[reportID])); err != nil {
		return err
	}
	created := access.AuditChanges{}
	created.Add("", "name", "", report.name)
	created.AddNames("owner", "", demoPerson("alice").name)
	created.Add("", "groups", "", report.team())
	for _, ev := range []access.AuditEvent{
		{Action: "service_account.create", CreatedAt: joinedAt, ChangedFields: created.Fields(), Changes: created.List},
		{Action: "service_account.key.issue", CreatedAt: issued, Summary: "key-demo-" + reportID, ChangedFields: []string{"keys", "revision"}, Changes: []access.AuditChange{{Field: "key_created", To: access.SafeKeyLabel("report-job", shown)}}},
	} {
		ev.RequestID, ev.Actor, ev.AuthMethod = h.id()[:16], "alice", "oidc_session"
		ev.TargetKind, ev.TargetID, ev.TargetName = "service_account", reportID, report.name
		if _, err := s.store.InsertAuditEventTx(s.ctx, s.tx, ev); err != nil {
			return err
		}
	}
	raw, shown, err = access.GenerateNamedDemoKey("workshop")
	if err != nil {
		return err
	}
	if err := addKey("key-demo-workshop", "bob", "workshop", shown, raw, true, demoTime(workshop)); err != nil {
		return err
	}
	if err := s.exec("UPDATE api_keys SET expires_at=?,sub_budget_micros=? WHERE id='key-demo-workshop'", demoTime(s.now.AddDate(0, 0, 14)), demoWorkshopLimit); err != nil {
		return err
	}
	if err := s.exec("UPDATE api_keys SET revoked_at=? WHERE user_id='tom'", demoTime(s.now.Add(-8*time.Hour))); err != nil {
		return err
	}
	if err := s.exec("UPDATE principals SET disabled_at=? WHERE id='tom'", demoTime(s.now.Add(-8*time.Hour+time.Minute))); err != nil {
		return err
	}
	return addKey("key-demo-terminal", "bob", "terminal", prefix, key, true, nil)
}

// decisions are the limits and permissions that Alice set, with the entries of
// the change history that belong to them.
func (s demoSeed) decisions(h *demoHistory) error {
	carolMonth, dataMonth := h.monthlyLimits()
	day := func(ago int, clock time.Duration) time.Time {
		return s.now.Truncate(24*time.Hour).AddDate(0, 0, -ago).Add(clock)
	}
	audit := func(at time.Time, action, kind, target, name string, fields []string, changes ...access.AuditChange) access.AuditEvent {
		return access.AuditEvent{RequestID: h.id()[:16], Actor: "alice", AuthMethod: "oidc_session", Action: action, TargetKind: kind, TargetID: target, TargetName: name,
			ChangedFields: fields, Changes: changes, CreatedAt: at}
	}
	amount := func(micros int64) string { return fmt.Sprintf("USD %d", micros/1_000_000) }
	monthly := func(micros int64) quota.Limit {
		return quota.Limit{Currency: "USD", Period: quota.Monthly, Amount: micros}
	}
	limits := []string{"limits"}
	for _, l := range []struct {
		value any
		event access.AuditEvent
	}{
		{[]struct {
			quota.Limit
			Before []quota.Limit `json:"before_pause"`
		}{{monthly(0), []quota.Limit{}}}, audit(day(3, 10*time.Hour), "quota.spending.pause", "member", "sam", "", []string{"spending_paused"}, access.AuditChange{Field: "spending_paused", From: "false", To: "true"})},
		{[]quota.Limit{monthly(demoEngineeringMonth)}, audit(h.engineeringSince, "quota.settings.update", "group", "engineering", "", limits, access.AuditChange{Field: "limit_monthly", To: amount(demoEngineeringMonth)})},
		{[]quota.Limit{monthly(demoProductMonth)}, audit(h.productSince, "quota.settings.update", "group", "product", "", limits, access.AuditChange{Field: "limit_monthly", To: amount(demoProductMonth)})},
		{[]quota.Limit{{Currency: "USD", Period: quota.Daily, Amount: demoCarolDay}, monthly(carolMonth)}, audit(h.carolSince, "quota.settings.update", "member", "carol", "", limits,
			access.AuditChange{Field: "limit_daily", To: amount(demoCarolDay)}, access.AuditChange{Field: "limit_monthly", To: amount(carolMonth)})},
	} {
		if _, err := s.store.WriteQuotaSettingTx(s.ctx, s.tx, 0, l.value, l.event); err != nil {
			return err
		}
	}
	approved, asked, rejected := h.id()[:12], h.id()[:12], h.id()[:12]
	if err := s.exec(`INSERT INTO access_requests (id, user_id, capability, reason, status, created_at, decided_by, decided_at, note) VALUES
		(?, 'priya', 'model:managed/demo-sonnet-5-6', 'Comparing two models for the monthly report', 'approved', ?, 'alice', ?, ''),
		(?, 'omar', 'model:managed/demo-sonnet-5-6', 'Compare summaries', 'rejected', ?, 'alice', ?, 'Use the smaller model for summaries.'),
		(?, 'lena', 'model:managed/demo-gpt-6-2-sol', 'Second opinion on the release notes', 'pending', ?, '', NULL, '')`,
		approved, demoTime(day(11, 10*time.Hour)), demoTime(day(11, 11*time.Hour)), rejected, demoTime(day(7, 9*time.Hour)), demoTime(day(7, 10*time.Hour)), asked, demoTime(s.now.Add(-2*time.Hour))); err != nil {
		return err
	}
	if err := s.exec(`INSERT INTO capability_grants (user_id, capability, granted_by, granted_at, request_id) VALUES ('priya', 'model:managed/demo-sonnet-5-6', 'alice', ?, ?)`,
		demoTime(day(11, 11*time.Hour)), approved); err != nil {
		return err
	}
	var prefix string
	if err := s.tx.QueryRowContext(s.ctx, "SELECT prefix FROM api_keys WHERE id='key-demo-tom'").Scan(&prefix); err != nil {
		return err
	}
	for _, ev := range []access.AuditEvent{
		audit(s.now.Add(-8*time.Hour), "person.key.revoke", "person", "tom", demoPerson("tom").name, []string{"keys"}, access.AuditChange{Field: "key_revoked", To: access.SafeKeyLabel("tom-laptop", prefix)}),
		audit(s.now.Add(-8*time.Hour+time.Minute), "person.offboard", "person", "tom", demoPerson("tom").name, []string{"disabled_at", "keys", "accounts"}, access.AuditChange{Field: "status", From: "active", To: "suspended"}, access.AuditChange{Field: "keys_revoked", To: "0"}),
		audit(s.now.Add(-4*time.Hour+time.Minute), "supplier.disable", "connection", reserveAccount, "Demo Reserve · demo-qwen4-max", []string{"enabled"}, access.AuditChange{Subject: "Demo Qwen4 Max", Field: "enabled", From: "true", To: "false"}),
		audit(day(7, 10*time.Hour), "access_request.reject", "access_request", rejected, "Omar Haddad · demo-sonnet-5-6", []string{"status", "decided_by", "decided_at", "note"}, access.AuditChange{Field: "status", From: "pending", To: "rejected"}, access.AuditChange{Field: "note", To: "Use the smaller model for summaries."}),
		audit(h.dataSince, "budget_pool.update", "group", "data", demoGroupNames["data"], []string{"shared_pool_enabled", "shared_pool_monthly_micros"},
			access.AuditChange{Field: "shared_pool_enabled", From: "false", To: "true"}, access.AuditChange{Field: "shared_pool_monthly_micros", To: amount(dataMonth)}),
		audit(day(11, 11*time.Hour), "access_request.approve", "access_request", approved, demoPerson("priya").name+" · demo-sonnet-5-6", []string{"status", "decided_by", "decided_at"},
			access.AuditChange{Field: "status", From: "pending", To: "approved"}),
	} {
		if _, err := s.store.InsertAuditEventTx(s.ctx, s.tx, ev); err != nil {
			return err
		}
	}
	return nil
}

// The team takes turns. One request every eight minutes keeps a session live.
var (
	demoStepEvery = 8 * time.Minute // below the 10 minutes after which a session counts as ended
	demoStepTakes = 40 * time.Second
)

// keepRunning writes one request after the other in the two steps of a real one:
// the intent and the money that it holds, then the settlement.
func (h *demoHistory) keepRunning(ctx context.Context, ledger *meter.Ledger, store *access.SQLiteStore) error {
	wait := func(d time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(d):
			return true
		}
	}
	return h.runTasks(ctx, ledger, store, time.Now, wait)
}

func (h *demoHistory) runTasks(ctx context.Context, ledger *meter.Ledger, store *access.SQLiteStore, now func() time.Time, wait func(time.Duration) bool) error {
	tasks := []*demoTask{h.running, h.task("alex", "demo-gpt-6-2-sol", 9002, 0.4), h.task("alice", "tollarch/fast", 9003, 0.4)}
	// Interleave Carol’s next shift with the other three callers. Only
	// record an answer once its full duration has elapsed.
	day := h.now.Truncate(24 * time.Hour)
	if h.now.Sub(day) >= 2*time.Minute {
		day = day.Add(24 * time.Hour)
	}
	shift := demoHistory{base: h.base, rates: h.rates, ids: h.ids}
	if err := shift.carolsDay(day.Add(4 * time.Hour)); err != nil {
		return err
	}
	h.ids = shift.ids
	sleep := func(d time.Duration) error {
		until := now().Add(d)
		for len(shift.rows) > 0 {
			r := shift.rows[0]
			done := r.Time.Add(time.Duration(r.LatencyMS) * time.Millisecond)
			if done.After(until) {
				break
			}
			if !wait(max(0, done.Sub(now()))) {
				return context.Canceled
			}
			shift.rows = shift.rows[1:]
			// This synthetic history describes the original demo binding only.
			// Stop writing its steps once a visitor changes the fixed name.
			if r.SlotRevision != 0 {
				slots, err := store.ModelSlots(ctx)
				if err != nil {
					return err
				}
				if !slices.ContainsFunc(slots, func(slot access.ModelSlot) bool {
					return slot.Name == r.RequestedModel && slot.Revision == r.SlotRevision
				}) {
					continue
				}
			}
			if err := ledger.RecordDurable(r); err != nil {
				return err
			}
		}
		if !wait(max(0, until.Sub(now()))) {
			return context.Canceled
		}
		return nil
	}
	for i := 0; ; i++ {
		t := tasks[i%len(tasks)]
		m, row := demoModelNamed(t.model), h.row(t, now())
		a := m.provider()
		id, err := ledger.BeginAttempt(meter.WithSource(ctx, meter.Source{IP: row.ClientIP, Version: row.ClientVersion, Origin: row.Origin}), meter.AttemptIntent{
			RequestID: row.RequestID, UserID: row.User, BillingGroupID: row.BillingGroupID, KeyID: row.KeyID, KeyName: row.Key, Client: row.Client, Capability: row.Capability,
			Plugin: "channel-" + m.deployment(), ChannelID: a.id, DeploymentID: m.deployment(), RequestedModel: row.RequestedModel, SlotRevision: row.SlotRevision,
			SessionKeyHash: row.SessionKeyHash, SessionSource: row.SessionSource, UpstreamModel: m.upstream, Protocol: a.protocol, CreatedAt: row.Time})
		if errors.Is(err, access.ErrSlotConflict) {
			// Only the scripted caller has lost its binding. Let other demo
			// tasks continue without creating a hold or a fictitious charge.
			if err := sleep(demoStepEvery); err != nil {
				if err == context.Canceled {
					return nil
				}
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if err := quota.Reserve(ctx, store, row.RequestID, row.User, "USD", usd(0.2), row.Time, time.UTC, nil); err != nil {
			return err
		}
		if err := sleep(demoStepTakes); err != nil {
			if err == context.Canceled {
				return nil
			}
			return err
		}
		usage, _ := t.step(m)
		h.answer(t, &row, m, usage, demoStepTakes)
		in, out, read, write := meter.TokenCounts(row.Dims)
		status := row.Attempts[0].HTTPStatus
		if err := ledger.SettleAttempt(ctx, meter.AttemptSettlement{ID: id, Status: row.Status, HTTPStatus: &status, InputTokens: in, OutputTokens: out, CacheReadTokens: read, CacheWriteTokens: write,
			Microdollars: row.Microdollars, Currency: row.Currency, PriceSource: row.PriceSource, LatencyMS: row.LatencyMS, Dims: row.Dims, Attempts: row.Attempts}); err != nil {
			return err
		}
		if err := sleep(demoStepEvery - demoStepTakes); err != nil {
			if err == context.Canceled {
				return nil
			}
			return err
		}
	}
}

// inBackground runs work until ctx ends or stop is called. stop waits for it.
func inBackground(ctx context.Context, work func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		work(ctx)
	}()
	return func() {
		cancel()
		<-done
	}
}
