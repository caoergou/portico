package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/seal"
)

func readAuditEvents(t *testing.T, e *env, action string) []access.AuditEvent {
	t.Helper()
	w := limitsResponse(e, http.MethodGet, "/admin/api/audit?kind=config&action="+action, "alice", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET audit action=%s: HTTP %d: %s", action, w.Code, w.Body.String())
	}
	var out struct {
		Events []access.AuditEvent `json:"events"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode audit action=%s: %v", action, err)
	}
	if len(out.Events) == 0 {
		t.Fatalf("expected at least one audit event for action=%s", action)
	}
	return out.Events
}

func assertTimeUTC(t *testing.T, label string, got, want time.Time) {
	t.Helper()
	wantUTC := want.UTC()
	if !got.Equal(wantUTC) || got.Location() != time.UTC {
		t.Errorf("%s = %v (loc=%s), want %v (UTC)", label, got, got.Location(), wantUTC)
	}
}

func TestAuditAndRoutingTimestampsUseGatewayClock(t *testing.T) {
	catalogTestSealKey(t)
	e := limitsFixture(t)
	// Non-UTC frozen clock far from wall time so UTC normalization and clock
	// sourcing are both verified strictly.
	fixed := time.Date(2026, time.June, 15, 23, 30, 0, 123000000, time.FixedZone("UTC-8", -8*60*60))
	want := fixed.UTC()
	e.g.SetRouterClock(func() time.Time { return fixed })

	singleAudit := func(action string) access.AuditEvent {
		t.Helper()
		events := readAuditEvents(t, e, action)
		if len(events) != 1 {
			t.Fatalf("action=%s returned %d audit events, want 1", action, len(events))
		}
		return events[0]
	}

	// 1. Connection create (audit event + persisted channel & deployment timestamps).
	connBody := `{"id":"clock-conn","name":"Clock Conn","provider":"vendor-clock","base_url":"https://relay.invalid/v1","proxy":"direct","api_key":"sk-clock-test-only","deployments":[{"id":"clock-dep","name":"clock-model","public_model":"clock-model","upstream_model":"clock-upstream","protocol":"openai-chat","enabled":false}]}`
	limitsRequest(t, e, http.MethodPost, "/admin/api/connections", "alice", "", connBody, http.StatusCreated)
	assertTimeUTC(t, "connection.create audit", singleAudit("connection.create").CreatedAt, want)

	repo := e.g.configRepo()
	if repo == nil {
		t.Fatal("expected config repository")
	}
	chRecs, err := repo.ListChannels(t.Context())
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	foundConn, foundDep := false, false
	for _, rec := range chRecs {
		if rec.ID == "clock-conn" {
			foundConn = true
			assertTimeUTC(t, "channel record created_at", rec.CreatedAt, want)
			assertTimeUTC(t, "channel record updated_at", rec.UpdatedAt, want)
			for _, d := range rec.Deployments {
				if d.ID == "clock-dep" {
					foundDep = true
					assertTimeUTC(t, "deployment record created_at", d.CreatedAt, want)
					assertTimeUTC(t, "deployment record updated_at", d.UpdatedAt, want)
				}
			}
		}
	}
	if !foundConn || !foundDep {
		t.Fatalf("persisted clock-conn=%v clock-dep=%v", foundConn, foundDep)
	}

	// 2. Direct channel create (buildChannelAuditEvent).
	chBody := `{"id":"clock-ch","name":"Clock Ch","protocol":"openai-chat","base_url":"https://relay-ch.invalid/v1","public_model":"clock-ch-model","upstream_model":"up-ch","enabled":false,"api_key":"sk-clock-ch-only"}`
	limitsRequest(t, e, http.MethodPost, "/admin/api/channels", "alice", "", chBody, http.StatusCreated)
	assertTimeUTC(t, "channel.create audit", singleAudit("channel.create").CreatedAt, want)

	// 3. Proxy create & delete (audit events + persisted proxy record timestamps).
	proxyBody := `{"name":"Clock Proxy","scheme":"http","address":"proxy.example.test:8080"}`
	pw := limitsRequest(t, e, http.MethodPost, "/admin/api/proxies", "alice", "", proxyBody, http.StatusCreated)
	var createdProxy struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(pw.Body.Bytes(), &createdProxy); err != nil || createdProxy.ID == "" {
		t.Fatalf("decode proxy response: id=%q err=%v body=%s", createdProxy.ID, err, pw.Body.String())
	}
	assertTimeUTC(t, "proxy.create audit", singleAudit("proxy.create").CreatedAt, want)

	proxyRecs, err := repo.ListProxies(t.Context())
	if err != nil {
		t.Fatalf("ListProxies: %v", err)
	}
	foundProxy := false
	for _, rec := range proxyRecs {
		if rec.ID == createdProxy.ID {
			foundProxy = true
			assertTimeUTC(t, "proxy record created_at", rec.CreatedAt, want)
			assertTimeUTC(t, "proxy record updated_at", rec.UpdatedAt, want)
		}
	}
	if !foundProxy {
		t.Fatalf("%s not found in persisted proxies", createdProxy.ID)
	}

	limitsRequest(t, e, http.MethodDelete, "/admin/api/proxies/"+createdProxy.ID, "alice", "", `{"revision":1}`, http.StatusOK)
	assertTimeUTC(t, "proxy.delete audit", singleAudit("proxy.delete").CreatedAt, want)

	// 4. Group shared pool, members, models, and billing group audit events.
	limitsRequest(t, e, http.MethodPut, "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":1000000}`, http.StatusOK)
	assertTimeUTC(t, "budget_pool.update audit", singleAudit("budget_pool.update").CreatedAt, want)

	limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", `{"members":["bob"]}`, http.StatusOK)
	assertTimeUTC(t, "group.members.update audit", singleAudit("group.members.update").CreatedAt, want)

	ga := groupAccessOf(t, e, "design")
	limitsRequest(t, e, http.MethodPut, "/admin/api/groups/design/models", "alice", "", fmt.Sprintf(`{"revision":%q,"add":["managed/clock-model"]}`, ga.Revision), http.StatusOK)
	for _, ev := range readAuditEvents(t, e, "group.models.update") {
		assertTimeUTC(t, "group.models.update audit", ev.CreatedAt, want)
	}

	bgResp := limitsRequest(t, e, http.MethodGet, "/admin/api/billing-groups/bob", "alice", "", "", http.StatusOK)
	var bgState access.BillingGroup
	if err := json.Unmarshal(bgResp.Body.Bytes(), &bgState); err != nil {
		t.Fatalf("decode billing group: %v", err)
	}
	limitsRequest(t, e, http.MethodPut, "/admin/api/billing-groups/bob", "alice", "", fmt.Sprintf(`{"primary_billing_group_id":"eng","revision":%q}`, bgState.Revision), http.StatusOK)
	for _, ev := range readAuditEvents(t, e, "billing_group.update") {
		assertTimeUTC(t, "billing_group.update audit", ev.CreatedAt, want)
	}

	// 5. Model access (PUT /admin/api/model-access/{model}) audit event.
	getMod := limitsResponse(e, http.MethodGet, "/admin/api/model-access/clock-model", "alice", "", "")
	if getMod.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/model-access/clock-model: HTTP %d: %s", getMod.Code, getMod.Body.String())
	}
	var modPolicy access.ModelGroupPolicy
	if err := json.Unmarshal(getMod.Body.Bytes(), &modPolicy); err != nil {
		t.Fatalf("decode model group policy: %v", err)
	}
	limitsRequest(t, e, http.MethodPut, "/admin/api/model-access/clock-model", "alice", "", fmt.Sprintf(`{"revision":%d,"groups":[]}`, modPolicy.Revision), http.StatusOK)
	assertTimeUTC(t, "model.groups.update audit", singleAudit("model.groups.update").CreatedAt, want)

	// 6. Route archive via HTTP POST /admin/api/channels/archive + persisted archived_at.
	limitsRequest(t, e, http.MethodPost, "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"clock-dep","revision":1}]}`, http.StatusOK)
	assertTimeUTC(t, "channel.archive audit", singleAudit("channel.archive").CreatedAt, want)
	chRecs, err = repo.ListChannels(t.Context())
	if err != nil {
		t.Fatalf("ListChannels after archive: %v", err)
	}
	foundArchived := false
	for _, rec := range chRecs {
		if rec.ID != "clock-conn" {
			continue
		}
		for _, d := range rec.Deployments {
			if d.ID == "clock-dep" {
				foundArchived = true
				if d.ArchivedAt == nil {
					t.Fatal("persisted deployment archived_at is nil")
				}
				assertTimeUTC(t, "persisted deployment archived_at", *d.ArchivedAt, want)
			}
		}
	}
	if !foundArchived {
		t.Fatal("clock-dep not found in store after archive")
	}

	// 7. Direct routeAudit helper honors actor.now.
	actor := e.g.defaultAuditActor()
	ev := routeAudit(actor, "test.clock", "gateway", "id", "name", "summary", access.AuditChanges{})
	if !strings.EqualFold(ev.Action, "test.clock") {
		t.Fatalf("unexpected action %q", ev.Action)
	}
	assertTimeUTC(t, "routeAudit direct", ev.CreatedAt, want)

	// 8. commitRoutingRepo derives now from non-nil auditEv.CreatedAt.
	repoTime := time.Date(2027, time.March, 10, 4, 5, 6, 0, time.FixedZone("UTC+2", 2*60*60))
	directConn := singleConnection("repo-conn", 1, Channel{
		ID: "repo-dep", Name: "repo-dep", BaseURL: "https://repo.invalid/v1",
		PublicModel: "repo-model", UpstreamModel: "repo-up", Protocol: "openai-chat", Revision: 1,
	})
	repoEv := access.AuditEvent{
		RequestID: "req-repo-clock", Actor: "alice", AuthMethod: "oidc_session",
		Action: "connection.create", TargetKind: "connection", TargetID: "repo-conn",
		Summary: "direct repo clock check", CreatedAt: repoTime,
	}
	if err := commitRoutingRepo(t.Context(), repo, []Connection{directConn}, nil, nil, &repoEv); err != nil {
		t.Fatalf("commitRoutingRepo: %v", err)
	}
	chRecs, err = repo.ListChannels(t.Context())
	if err != nil {
		t.Fatalf("ListChannels after commitRoutingRepo: %v", err)
	}
	foundRepoConn := false
	for _, rec := range chRecs {
		if rec.ID == "repo-conn" {
			foundRepoConn = true
			assertTimeUTC(t, "commitRoutingRepo created_at", rec.CreatedAt, repoTime)
			assertTimeUTC(t, "commitRoutingRepo updated_at", rec.UpdatedAt, repoTime)
		}
	}
	if !foundRepoConn {
		t.Fatal("repo-conn not found after commitRoutingRepo")
	}
}

func TestConnectionPublishClockFrozenAndAdvancing(t *testing.T) {
	t.Run("frozen", func(t *testing.T) {
		catalogTestSealKey(t)
		e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
		fixed := time.Date(2026, time.July, 4, 22, 15, 0, 500000000, time.FixedZone("UTC-5", -5*60*60))
		want := fixed.UTC()
		e.g.SetRouterClock(func() time.Time { return fixed })

		srv, _, _ := publishTestUpstream(t, nil)
		createSyncTestConnection(t, e, admin, "pub-frozen", srv.URL+"/v1", "test-clock-pub-1", nil, nil)
		if code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/pub-frozen", admin, map[string]any{
			"id": "pub-frozen", "name": "Sync pub-frozen", "base_url": srv.URL + "/v1", "revision": 1,
			"deployments": []any{}, "default_groups": []string{"eng"},
		}); code != http.StatusOK {
			t.Fatalf("set default groups: %d %s", code, raw)
		}
		if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-frozen/publish", admin,
			e.publishBody("pub-frozen", []string{"model-a"}, map[string]any{"groups": "inherit"})); code != http.StatusOK {
			t.Fatalf("publish: %d %s", code, raw)
		}
		for _, action := range []string{"connection.publish", "model.groups.update"} {
			code, out, raw := e.doAdminCookie(http.MethodGet, "/admin/api/audit?kind=config&action="+action, admin, nil)
			if code != http.StatusOK {
				t.Fatalf("GET audit %s: %d %s", action, code, raw)
			}
			b, _ := json.Marshal(out)
			var parsed struct {
				Events []access.AuditEvent `json:"events"`
			}
			if err := json.Unmarshal(b, &parsed); err != nil || len(parsed.Events) == 0 {
				t.Fatalf("decode %s: n=%d err=%v", action, len(parsed.Events), err)
			}
			if action == "connection.publish" && len(parsed.Events) != 2 {
				t.Fatalf("want 2 connection.publish events (staged+enabled), got %d", len(parsed.Events))
			}
			for _, ev := range parsed.Events {
				assertTimeUTC(t, action+" frozen", ev.CreatedAt, want)
			}
		}
	})

	t.Run("advancing", func(t *testing.T) {
		catalogTestSealKey(t)
		e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
		base := time.Date(2026, time.July, 4, 12, 0, 0, 0, time.UTC)
		var step atomic.Int64
		e.g.SetRouterClock(func() time.Time {
			return base.Add(time.Duration(step.Add(1)) * time.Second)
		})

		srv, _, _ := publishTestUpstream(t, nil)
		createSyncTestConnection(t, e, admin, "pub-adv", srv.URL+"/v1", "test-clock-pub-2", nil, nil)
		if code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/pub-adv", admin, map[string]any{
			"id": "pub-adv", "name": "Sync pub-adv", "base_url": srv.URL + "/v1", "revision": 1,
			"deployments": []any{}, "default_groups": []string{"eng"},
		}); code != http.StatusOK {
			t.Fatalf("set default groups: %d %s", code, raw)
		}
		if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-adv/publish", admin,
			e.publishBody("pub-adv", []string{"model-a"}, map[string]any{"groups": "inherit"})); code != http.StatusOK {
			t.Fatalf("publish: %d %s", code, raw)
		}
		readEvents := func(action string) []access.AuditEvent {
			t.Helper()
			code, out, raw := e.doAdminCookie(http.MethodGet, "/admin/api/audit?kind=config&action="+action, admin, nil)
			if code != http.StatusOK {
				t.Fatalf("GET audit %s: %d %s", action, code, raw)
			}
			b, _ := json.Marshal(out)
			var parsed struct {
				Events []access.AuditEvent `json:"events"`
			}
			if err := json.Unmarshal(b, &parsed); err != nil {
				t.Fatalf("decode %s: %v", action, err)
			}
			return parsed.Events
		}
		pubEvents := readEvents("connection.publish")
		var stagedAt, enabledAt time.Time
		for _, ev := range pubEvents {
			switch {
			case strings.Contains(ev.Summary, "staged"):
				stagedAt = ev.CreatedAt
			case strings.Contains(ev.Summary, "enabled"):
				enabledAt = ev.CreatedAt
			}
		}
		grantEvents := readEvents("model.groups.update")
		if len(grantEvents) != 1 || stagedAt.IsZero() || enabledAt.IsZero() {
			t.Fatalf("missing publish events: staged=%v enabled=%v grants=%d", stagedAt, enabledAt, len(grantEvents))
		}
		if !stagedAt.Before(enabledAt) || !enabledAt.Before(grantEvents[0].CreatedAt) {
			t.Fatalf("publish audit causal order broken: staged=%v enabled=%v grant=%v", stagedAt, enabledAt, grantEvents[0].CreatedAt)
		}
		chRecs, err := e.g.configRepo().ListChannels(t.Context())
		if err != nil {
			t.Fatalf("ListChannels: %v", err)
		}
		foundPubAdv := false
		for _, rec := range chRecs {
			if rec.ID == "pub-adv" {
				foundPubAdv = true
				if !rec.UpdatedAt.After(enabledAt) {
					t.Fatalf("pub-adv updated_at=%v not after enabled=%v", rec.UpdatedAt, enabledAt)
				}
			}
		}
		if !foundPubAdv {
			t.Fatal("pub-adv not found in ListChannels")
		}
	})
}

func TestOfficialUpgradeSubscriptionAndResealUseGatewayClock(t *testing.T) {
	fixed := time.Date(2026, time.August, 1, 0, 15, 0, 250000000, time.FixedZone("UTC+9", 9*60*60))
	want := fixed.UTC()

	t.Run("official_upgrade", func(t *testing.T) {
		routes := upgradeRoutes()
		dsn := t.TempDir() + "/official.db"
		old := official(t, dsn, upgradeCatalog())
		old.addUpgradeRoutes(routes)
		old.asEarlierVersion()

		e := official(t, dsn, upgradeCatalog())
		e.g.SetRouterClock(func() time.Time { return fixed })
		e.settle()
		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Action: "supplier.official_price.keep", Limit: 100})
		if err != nil || len(events) == 0 {
			t.Fatalf("expected supplier.official_price.keep audit events: n=%d err=%v", len(events), err)
		}
		for _, ev := range events {
			assertTimeUTC(t, "supplier.official_price.keep audit", ev.CreatedAt, want)
		}
	})

	t.Run("decide_subscription", func(t *testing.T) {
		e := newConsentEnv(t)
		e.cfg.Groups["ops"] = config.Group{}
		e.start()
		e.g.SetRouterClock(func() time.Time { return fixed })
		e.account("plan", "subscription_quota", "plan-m", 0)
		e.mustEnable("plan", nil)
		e.approve("plan")

		events := e.decisions(access.SubscriptionApproved)
		if len(events) != 1 {
			t.Fatalf("want 1 approval audit event, got %d", len(events))
		}
		assertTimeUTC(t, "subscription approval audit", events[0].CreatedAt, want)
		consent, err := e.g.subscriptionConsent("plan", e.g.listConnections()[0].subscriptionPlan())
		if err != nil {
			t.Fatalf("subscriptionConsent: %v", err)
		}
		if consent.ApprovedAt == nil {
			t.Fatal("ApprovedAt is nil")
		}
		assertTimeUTC(t, "subscription ApprovedAt", *consent.ApprovedAt, want)
	})

	t.Run("reseal_all_credentials_zero_actor_now", func(t *testing.T) {
		k1 := testSealKey(71)
		t.Setenv(seal.EnvSealKeys, "k1:"+k1)
		e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
		e.g.SetRouterClock(func() time.Time { return fixed })
		if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/proxies", admin, map[string]any{
			"name": "Reseal Proxy", "scheme": "http", "address": "proxy.example.test:8080",
			"auth": map[string]any{"username": "u", "password": "tla_test_proxy_password"},
		}); code != http.StatusCreated {
			t.Fatalf("create proxy: %d %s", code, raw)
		}
		t.Setenv(seal.EnvSealKeys, "k2:"+testSealKey(72)+",k1:"+k1)
		// Deliberately pass a zero-now auditActorContext to prove resealAllCredentials
		// reads g.clockUTC() directly.
		n, _, err := e.g.resealAllCredentials(context.Background(), auditActorContext{
			requestID: "req-reseal-clock", actor: "alice", authMethod: "oidc_session",
		})
		if err != nil || n != 1 {
			t.Fatalf("resealAllCredentials n=%d err=%v", n, err)
		}
		code, out, raw := e.doAdminCookie(http.MethodGet, "/admin/api/audit?kind=config&action=vault.keyring.reseal", admin, nil)
		if code != http.StatusOK {
			t.Fatalf("GET reseal audit: %d %s", code, raw)
		}
		b, _ := json.Marshal(out)
		var parsed struct {
			Events []access.AuditEvent `json:"events"`
		}
		if err := json.Unmarshal(b, &parsed); err != nil || len(parsed.Events) != 1 {
			t.Fatalf("decode reseal audit: n=%d err=%v", len(parsed.Events), err)
		}
		assertTimeUTC(t, "vault.keyring.reseal audit", parsed.Events[0].CreatedAt, want)
	})
}

func TestAuditActorDuringClockReplacement(t *testing.T) {
	g := &Gateway{}
	before := time.Date(2026, 6, 15, 23, 0, 0, 0, time.UTC)
	after := before.Add(time.Hour)
	g.SetRouterClock(func() time.Time { return before })
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.SetRouterClock(func() time.Time { return after })
	}()
	at := g.defaultAuditActor().eventTime()
	<-done
	if at != before && at != after {
		t.Errorf("eventTime = %v, want %v or %v", at, before, after)
	}
}

func TestArchiveRouteAuditMatchesArchivedAtOnAdvancingClock(t *testing.T) {
	catalogTestSealKey(t)
	e := limitsFixture(t)
	base := time.Date(2026, time.September, 1, 10, 0, 0, 0, time.UTC)
	var step atomic.Int64
	e.g.SetRouterClock(func() time.Time {
		return base.Add(time.Duration(step.Add(1)) * time.Second)
	})

	connBody := `{"id":"adv-arch-conn","name":"Adv Arch","provider":"vendor-adv-arch","base_url":"https://relay-adv.invalid/v1","proxy":"direct","api_key":"sk-clock-adv-only","deployments":[{"id":"adv-arch-dep","name":"adv-model","public_model":"adv-model","upstream_model":"adv-up","protocol":"openai-chat","enabled":false}]}`
	limitsRequest(t, e, http.MethodPost, "/admin/api/connections", "alice", "", connBody, http.StatusCreated)
	limitsRequest(t, e, http.MethodPost, "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"adv-arch-dep","revision":1}]}`, http.StatusOK)

	events := readAuditEvents(t, e, "channel.archive")
	if len(events) != 1 {
		t.Fatalf("want 1 channel.archive audit event, got %d", len(events))
	}
	chRecs, err := e.g.configRepo().ListChannels(t.Context())
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	found := false
	for _, rec := range chRecs {
		if rec.ID != "adv-arch-conn" {
			continue
		}
		for _, d := range rec.Deployments {
			if d.ID == "adv-arch-dep" {
				found = true
				if d.ArchivedAt == nil {
					t.Fatal("persisted deployment archived_at is nil")
				}
				assertTimeUTC(t, "channel.archive audit matches archived_at", events[0].CreatedAt, *d.ArchivedAt)
			}
		}
	}
	if !found {
		t.Fatal("adv-arch-dep not found in store after archive")
	}
}
