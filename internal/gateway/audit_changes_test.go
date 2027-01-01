package gateway

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/seal"
)

func lastAudit(t *testing.T, e *env, action, target string) access.AuditEvent {
	t.Helper()
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: action, TargetID: target, Limit: 1})
	if err != nil || len(events) == 0 {
		t.Fatalf("no %s record for %s: %v", action, target, err)
	}
	return events[0]
}

func wantChanges(t *testing.T, got access.AuditEvent, want ...access.AuditChange) {
	t.Helper()
	if !reflect.DeepEqual(got.Changes, want) {
		t.Fatalf("%s recorded %+v, want %+v", got.Action, got.Changes, want)
	}
}

func TestRouteAuditRecordsOnlyWhatChanged(t *testing.T) {
	t.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(11))
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	const path, first, second = "/admin/api/channels", "first-test-secret", "second-test-secret"
	c := testChannel("https://relay.invalid/v1")
	c.CredentialEnv, c.Enabled = "", true
	body := map[string]any{"id": c.ID, "name": c.Name, "protocol": c.Protocol, "base_url": c.BaseURL,
		"public_model": c.PublicModel, "upstream_model": c.UpstreamModel, "enabled": true, "api_key": first}
	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, body); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}
	write := func(field string, value any) {
		t.Helper()
		delete(body, "api_key")
		body[field], body["revision"] = value, e.g.channels.snapshot()[0].Revision
		if code, _, raw := e.doAdminCookie(http.MethodPut, path+"/"+c.ID, admin, body); code != http.StatusOK {
			t.Fatalf("write %s: %d %s", field, code, raw)
		}
	}

	write("enabled", false)
	off := lastAudit(t, e, "channel.update", c.ID)
	wantChanges(t, off, access.AuditChange{Field: "enabled", From: "true", To: "false"})
	if !reflect.DeepEqual(off.ChangedFields, []string{"enabled"}) || off.TargetName != c.Name {
		t.Fatalf("fields=%v name=%q", off.ChangedFields, off.TargetName)
	}

	write("api_key", second)
	rows, err := e.g.Access.SQLiteStore().DB().Query(`SELECT action, COALESCE(summary, ''), COALESCE(changed_fields, '') FROM audit_events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	replaced := false
	for rows.Next() {
		var action, summary, fields string
		if err := rows.Scan(&action, &summary, &fields); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(summary+fields, first) || strings.Contains(summary+fields, second) {
			t.Fatalf("%s stored a provider key", action)
		}
		replaced = replaced || strings.Contains(summary, `{"field":"api_key","replaced":true}`)
	}
	if err := rows.Err(); err != nil || !replaced {
		t.Fatalf("the key change was not recorded as replaced: %v", err)
	}
}

func TestLimitGroupAndServiceAccountAuditsKeepBothValues(t *testing.T) {
	e := limitsFixture(t)
	put := func(path, body string) {
		t.Helper()
		limitsRequest(t, e, http.MethodPut, path, "alice", "", body, http.StatusOK)
	}
	put(limitsGroup+"eng", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":5000000}]}`)
	wantChanges(t, lastAudit(t, e, "quota.settings.update", "eng"), access.AuditChange{Field: "limit_monthly", To: "USD 5"})
	put(limitsGroup+"eng", `{"revision":1,"limits":[{"currency":"USD","period":"monthly","amount":7500000}]}`)
	wantChanges(t, lastAudit(t, e, "quota.settings.update", "eng"), access.AuditChange{Field: "limit_monthly", From: "USD 5", To: "USD 7.5"})

	put("/admin/api/budget-pools/eng", `{"shared_pool_enabled":true,"shared_pool_daily_micros":1500000}`)
	wantChanges(t, lastAudit(t, e, "budget_pool.update", "eng"),
		access.AuditChange{Field: "shared_pool_enabled", From: "false", To: "true"}, access.AuditChange{Field: "shared_pool_daily_micros", To: "USD 1.5"})

	put("/admin/api/groups/eng/members", `{"members":["bob","carol"]}`)
	put("/admin/api/groups/eng/members", `{"members":["carol","dave"]}`)
	wantChanges(t, lastAudit(t, e, "group.members.update", "eng"),
		access.AuditChange{Field: "members_added", To: "dave", Named: true}, access.AuditChange{Field: "members_removed", To: "bob", Named: true})

	ev := access.AuditEvent{Actor: "alice"}
	rev := uint64(0)
	account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Name: "CI", Owner: "alice", Groups: []string{"eng"}, Revision: &rev}, ev)
	if err != nil {
		t.Fatal(err)
	}
	wantChanges(t, lastAudit(t, e, "service_account.create", account.ID),
		access.AuditChange{Field: "name", To: "CI"},
		access.AuditChange{Field: "owner", To: "alice", Named: true},
		access.AuditChange{Field: "groups", To: "eng"},
	)
	if _, err := e.g.Access.SaveServiceAccount(t.Context(), account.ID, access.ServiceAccountChange{Name: "Build", Owner: "alice", Groups: []string{"eng"}, Revision: &account.Revision}, ev); err != nil {
		t.Fatal(err)
	}
	renamed := lastAudit(t, e, "service_account.update", account.ID)
	wantChanges(t, renamed, access.AuditChange{Field: "name", From: "CI", To: "Build"})
	if renamed.TargetName != "Build" {
		t.Fatalf("target name %q", renamed.TargetName)
	}
}

func TestProviderDefaultPriceAndRouteOrderAuditsRecordHumanDiffs(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, _, _ := publishTestUpstream(t, nil)
	rowAccount(t, e, admin, "primary", srv.URL+"/v1")
	rowAccount(t, e, admin, "backup", srv.URL+"/v2")

	updateConn := func(rateCard map[string]any) {
		t.Helper()
		curr, _ := e.g.findConnection("primary")
		deps := make([]map[string]any, 0, len(curr.Deployments))
		for _, d := range curr.Deployments {
			deps = append(deps, map[string]any{
				"id": d.ID, "name": d.Name, "protocol": d.Protocol, "public_model": d.PublicModel,
				"upstream_model": d.UpstreamModel, "enabled": d.Enabled, "priority": d.Priority, "revision": d.Revision,
			})
		}
		code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/primary", admin, map[string]any{
			"id": "primary", "name": curr.Name, "base_url": curr.BaseURL, "provider": "custom-relay", "proxy": "direct",
			"revision": curr.Revision, "default_groups": []string{}, "deployments": deps, "rate_card": rateCard,
		})
		if code != http.StatusOK {
			t.Fatalf("update primary price: %d %s", code, raw)
		}
	}
	updateConn(map[string]any{"currency": "USD", "input_microdollars_per_1m": int64(2_500_000)})
	wantChanges(t, lastAudit(t, e, "connection.update", "primary"), access.AuditChange{Field: "rate_card", To: "USD 2.5 / —"})
	updateConn(map[string]any{"currency": "USD", "input_microdollars_per_1m": int64(2_500_000), "output_microdollars_per_1m": int64(10_000_000), "cache_read_microdollars_per_1m": int64(250_000)})
	wantChanges(t, lastAudit(t, e, "connection.update", "primary"),
		access.AuditChange{Field: "rate_card", From: "USD 2.5 / —", To: "USD 2.5 / 10"},
		access.AuditChange{Field: "cache_rate_card", To: "USD 0.25 / —"},
	)
	updateConn(map[string]any{"currency": "USD", "input_microdollars_per_1m": int64(2_500_000), "output_microdollars_per_1m": int64(10_000_000), "cache_read_microdollars_per_1m": int64(300_000), "cache_write_microdollars_per_1m": int64(3_750_000)})
	wantChanges(t, lastAudit(t, e, "connection.update", "primary"), access.AuditChange{Field: "cache_rate_card", From: "USD 0.25 / —", To: "USD 0.3 / 3.75"})

	plan := func(pPri, bPri int) []map[string]any {
		var out []map[string]any
		for _, r := range routeRefs(t, e, "primary", "model-a") {
			r["priority"] = pPri
			out = append(out, r)
		}
		for _, r := range routeRefs(t, e, "backup", "model-a") {
			r["priority"] = bPri
			out = append(out, r)
		}
		return out
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels/order", admin, map[string]any{"model": "model-a", "routes": plan(100, 50)}); code != http.StatusOK {
		t.Fatalf("initial order: %d %s", code, raw)
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels/order", admin, map[string]any{"model": "model-a", "routes": plan(0, 1)}); code != http.StatusOK {
		t.Fatalf("swap order: %d %s", code, raw)
	}
	wantChanges(t, lastAudit(t, e, "model.order.update", "model-a"),
		access.AuditChange{Subject: "Rows primary", Field: "route_rank", From: "1", To: "2"},
		access.AuditChange{Subject: "Rows backup", Field: "route_rank", From: "2", To: "1"},
	)
}

func TestSessionViewsStripManagedPrefixAndIncludeNamedKeyContext(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "demo-gpt-5-mini", 1_000_000, poolReply(chatAPI))
	keyResp := limitsRequest(t, e, http.MethodPost, "/portal/api/keys", "bob", "", `{"name":"bob-laptop"}`, http.StatusCreated)
	var issued struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(keyResp.Body.Bytes(), &issued); err != nil || issued.Key == "" {
		t.Fatalf("issue personal key: %v %s", err, keyResp.Body.String())
	}
	for _, sess := range [][2]string{{"sess-alpha", "claude-code/1.0"}, {"sess-beta", "cursor/0.48"}} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"demo-gpt-5-mini","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer "+issued.Key)
		r.Header.Set("X-Tollarch-Session-Id", sess[0])
		r.Header.Set("User-Agent", sess[1])
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("direct managed call (%s): %d %s", sess[0], w.Code, w.Body.String())
		}
	}
	for _, check := range [][2]string{{"/portal/api/sessions", "bob"}, {"/portal/api/sessions/live", "bob"}, {"/admin/api/sessions", "alice"}, {"/admin/api/sessions/live", "alice"}} {
		w := limitsRequest(t, e, http.MethodGet, check[0], check[1], "", "", http.StatusOK)
		if strings.Contains(w.Body.String(), "managed/") {
			t.Fatalf("%s leaked managed/ prefix: %s", check[0], w.Body.String())
		}
		var doc struct {
			Sessions []struct {
				ID, Model, Client string
				KeyName           string `json:"key_name"`
			} `json:"sessions"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || len(doc.Sessions) != 2 || doc.Sessions[0].ID == doc.Sessions[1].ID {
			t.Fatalf("%s expected 2 distinct sessions: %v %s", check[0], err, w.Body.String())
		}
		for _, s := range doc.Sessions {
			if s.Model != "demo-gpt-5-mini" || s.KeyName != "bob-laptop" || s.Client == "" {
				t.Fatalf("%s missing model/key/client context: %+v", check[0], s)
			}
		}
	}
}

// A new action or field must arrive with its English and Chinese label.
func TestEveryAuditNameHasALabel(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/i18n/audit.ts")
	if err != nil {
		t.Fatal(err)
	}
	english, chinese, ok := strings.Cut(string(raw), "export const zhCN")
	if !ok {
		t.Fatal("audit.ts has no Chinese section")
	}
	var source strings.Builder
	for _, dir := range []string{".", "../access"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			source.Write(b)
		}
	}
	names := map[string]bool{"action.account.invite.issue": true, "action.account.invite.redeem": true, "action.account.reset.issue": true, "action.account.reset.redeem": true,
		"field.grants": true, "field.pending_requests": true,
		"field.limit_daily": true, "field.limit_weekly": true, "field.limit_monthly": true}
	// For patterns without a literal prefix, keep only lines containing a
	// literal required by every alternative. None can match a newline.
	collect := func(group, pattern string, required ...string) {
		text := source.String()
		for _, literal := range required {
			var lines strings.Builder
			for line := range strings.Lines(text) {
				if strings.Contains(line, literal) {
					lines.WriteString(line)
				}
			}
			text = lines.String()
		}
		found := regexp.MustCompile(pattern).FindAllStringSubmatch(text, -1)
		if len(found) == 0 {
			t.Fatalf("no %s names found; update the pattern %s", group, pattern)
		}
		for _, m := range found {
			names[group+"."+m[1]] = true
		}
	}
	collect("action", `(?:Action: *|ev\.Action(?:, [a-zA-Z.]+)* = )"([a-z_]+(?:\.[a-z_]+)+)"`, "Action")
	collect("action", `"((?:access_request|channel|connection|model|model_slot|person|proxy|service_account|session|settings|vault)\.(?:[a-z_]+\.)*[a-z_]+)"`)
	collect("field", `\.Add\((?:subject|""), "([a-z_]*[a-z])"`)
	collect("field", `\.Replace\("([a-z_]+)"\)`)
	collect("field", `AuditChange\{\{Field: "([a-z_]*[a-z])"`)
	collect("kind", `TargetKind: *"([a-z_]+)"`)
	collect("kind", `ev\.TargetKind(?:, [a-zA-Z.]+)* = "([a-z_]+)"`)
	collect("kind", `(?:SettingKind|VisibilityKind|quota(?:Gateway|Group|Member|Model)) += "([a-z_]+)"`, ` = "`)
	collect("method", `(?:AuthMethod: *|operatorAuthMethod += )"([a-z_]+)"`, "AuthMethod")
	collect("failure", `return "(provider_rate_limited|egress_address_blocked|timed_out|not_supported|provider_error)"`)
	// A record without a changed field still says what happened.
	for _, name := range slices.Collect(maps.Keys(names)) {
		if action, ok := strings.CutPrefix(name, "action."); ok {
			names["summary."+action] = true
		}
	}
	for name := range names {
		for language, labels := range map[string]string{"English": english, "Chinese": chinese} {
			if !strings.Contains(labels, `"audit.`+name+`":`) {
				t.Errorf("%s has no %s label in web/src/i18n/audit.ts", name, language)
			}
		}
	}
}

func TestIssue507AuditNamesChangesAndPaging(t *testing.T) {
	e := limitsFixture(t)

	// 1. Seed a human-readable key creation and admin revoke: safe prefix only, no secret.
	keyResp := limitsRequest(t, e, http.MethodPost, "/portal/api/keys", "bob", "", `{"name":"bob-laptop"}`, http.StatusCreated)
	var issued struct {
		Key  string `json:"key"`
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(keyResp.Body.Bytes(), &issued); err != nil || issued.Key == "" || issued.Meta.ID == "" {
		t.Fatalf("issue personal key: %v %s", err, keyResp.Body.String())
	}
	if err := e.g.Access.RevokeMemberKeyForAdmin(t.Context(), "bob", issued.Meta.ID, access.AuditEvent{
		Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-507-revoke-key",
	}); err != nil {
		t.Fatalf("RevokeMemberKeyForAdmin: %v", err)
	}
	revokeKeyEv := lastAudit(t, e, "person.key.revoke", "bob")
	if len(revokeKeyEv.Changes) != 1 || revokeKeyEv.Changes[0].Field != "key_revoked" || !strings.Contains(revokeKeyEv.Changes[0].To, "bob-laptop") {
		t.Fatalf("unexpected revoke key changes: %+v", revokeKeyEv.Changes)
	}
	if strings.Contains(revokeKeyEv.Changes[0].To, issued.Key) {
		t.Fatalf("revoke key audit leaked full secret!")
	}

	// 2. Offboard & restore record status transitions and key count.
	limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/offboard", "alice", "", `{}`, http.StatusOK)
	offEv := lastAudit(t, e, "person.offboard", "bob")
	wantChanges(t, offEv,
		access.AuditChange{Field: "status", From: "active", To: "suspended"},
		access.AuditChange{Field: "keys_revoked", To: "0"},
	)
	limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/restore", "alice", "", `{}`, http.StatusOK)
	resEv := lastAudit(t, e, "person.restore", "bob")
	wantChanges(t, resEv, access.AuditChange{Field: "status", From: "suspended", To: "active"})

	// 3. Server-side paging and search on GET /admin/api/audit?kind=config.
	getAudit := func(rawURL string) []byte {
		t.Helper()
		rec := limitsResponse(e, http.MethodGet, rawURL, "alice", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", rawURL, rec.Code, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	var page struct {
		Events  []access.AuditEvent `json:"events"`
		Matched int                 `json:"matched"`
		Total   int                 `json:"total"`
	}
	if err := json.Unmarshal(getAudit("/admin/api/audit?kind=config&limit=2&offset=0"), &page); err != nil {
		t.Fatalf("decode audit page: %v", err)
	}
	if len(page.Events) != 2 || page.Total < 3 || page.Matched != page.Total {
		t.Fatalf("expected paged 2 events with total>=3, got len=%d total=%d matched=%d", len(page.Events), page.Total, page.Matched)
	}
	var searchPage struct {
		Events []access.AuditEvent `json:"events"`
		Total  int                 `json:"total"`
	}
	if err := json.Unmarshal(getAudit("/admin/api/audit?kind=config&q=bob-laptop"), &searchPage); err != nil {
		t.Fatalf("decode audit search: %v", err)
	}
	if searchPage.Total != 2 || len(searchPage.Events) != 2 || searchPage.Events[0].Action != "person.key.revoke" || searchPage.Events[1].Action != "person.key.create" {
		t.Fatalf("expected the revocation and the creation for bob-laptop, got %+v", searchPage)
	}
}
