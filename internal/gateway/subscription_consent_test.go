package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/seal"
)

const (
	consentAdmin = "consent-admin-key"
	consentBob   = "consent-bob-key"
	consentCarol = "consent-carol-key"
)

type consentEnv struct {
	t      *testing.T
	cfg    *config.Config
	db     string
	g      *Gateway
	srv    *httptest.Server
	up     *httptest.Server
	mu     sync.Mutex
	hits   map[string]int         // upstream calls by the account's key
	onCall map[string]func() bool // true answers 429 after running
}

func newConsentEnv(t *testing.T) *consentEnv {
	t.Helper()
	return newConsentEnvOn(t, filepath.Join(t.TempDir(), "consent.db"))
}

func newConsentEnvOn(t *testing.T, db string) *consentEnv {
	t.Helper()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	e := &consentEnv{t: t, hits: map[string]int{}, onCall: map[string]func() bool{}, db: db}
	e.cfg = &config.Config{
		Listen: ":0",
		Users: map[string]config.User{
			"admin": {Name: "Admin", Groups: []string{"admins"}},
			"bob":   {Name: "Bob", Groups: []string{"eng"}},
			"carol": {Name: "Carol", Groups: []string{"ops"}},
		},
		Keys: []config.Key{
			{Key: consentAdmin, User: "admin", Name: "admin"},
			{Key: consentBob, User: "bob", Name: "bob"},
			{Key: consentCarol, User: "carol", Name: "carol"},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
			"ops":    {Allow: []string{"model:*"}},
		},
	}
	e.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		e.mu.Lock()
		e.hits[key]++
		hook := e.onCall[key]
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if hook != nil && hook() {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"slow down"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	t.Cleanup(e.up.Close)
	e.start()
	return e
}

// start runs a gateway on the database of the environment.
func (e *consentEnv) start() {
	e.t.Helper()
	if e.g != nil { // one process holds the database at a time
		e.srv.Close()
		e.g.Bus.Wait()
		if err := e.g.Access.Close(); err != nil {
			e.t.Fatal(err)
		}
	}
	ledger := meter.New()
	e.t.Cleanup(func() { _ = ledger.Close() })
	// The previous process may still be accounting for the last response
	// when a test edits the next process's grants.
	cfg := *e.cfg
	cfg.Groups = maps.Clone(cfg.Groups)
	cfg.Users = maps.Clone(cfg.Users)
	cfg.Keys = slices.Clone(cfg.Keys)
	g := New(&cfg, nil, ledger, catalog.New())
	g.agreements = simulatedAgreement
	if err := g.Access.UseStore(e.db); err != nil {
		e.t.Fatalf("UseStore: %v", err)
	}
	e.t.Cleanup(func() { _ = g.Access.Close() })
	if err := ledger.AttachStore(g.Access.Store()); err != nil {
		e.t.Fatalf("AttachStore: %v", err)
	}
	if err := g.LoadChannels(); err != nil {
		e.t.Fatalf("LoadChannels: %v", err)
	}
	e.g, e.srv = g, httptest.NewServer(g.Handler())
	e.t.Cleanup(e.srv.Close)
}

// replica is a second gateway on the same database, beside the first. SQLite
// locks its directory, so the second one opens the file through a link.
func (e *consentEnv) replica() *consentEnv {
	link := e.db
	if !strings.HasPrefix(e.db, "postgres") {
		link = filepath.Join(e.t.TempDir(), "consent.db")
		if err := os.Symlink(e.db, link); err != nil {
			e.t.Fatal(err)
		}
	}
	other := &consentEnv{t: e.t, cfg: e.cfg, db: link, up: e.up}
	other.start()
	return other
}

func (e *consentEnv) admin(method, path string, body any, want int) []byte {
	e.t.Helper()
	code, raw := doWaveBJSON(e.t, e.srv, method, path, consentAdmin, body)
	if code != want {
		e.t.Fatalf("%s %s = %d, want %d: %s", method, path, code, want, raw)
	}
	return raw
}

// conn returns the account as the console reads it.
func (e *consentEnv) conn(id string) map[string]any {
	e.t.Helper()
	var list struct {
		Connections []map[string]any `json:"connections"`
	}
	if err := json.Unmarshal(e.admin(http.MethodGet, "/admin/api/connections", nil, http.StatusOK), &list); err != nil {
		e.t.Fatal(err)
	}
	for _, c := range list.Connections {
		if c["id"] == id {
			return c
		}
	}
	e.t.Fatalf("no connection %q", id)
	return nil
}

// account adds a supplier account with one route, which is off.
func (e *consentEnv) account(id, billing, model string, priority int) {
	e.t.Helper()
	e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
		"id": id, "name": id, "base_url": e.up.URL + "/v1", "api_key": id, "proxy": "direct", "auto_sync": false,
		"billing_mode": billing, "default_groups": []string{},
		"deployments": []map[string]any{{"id": id + "-route", "name": id, "protocol": "openai-chat", "public_model": model,
			"upstream_model": "m", "priority": priority, "enabled": false}},
	}, http.StatusCreated)
}

// enable turns the route of the account on and returns the status.
func (e *consentEnv) enable(id string, extra map[string]any) (int, []byte) {
	e.t.Helper()
	body := e.conn(id)
	body["deployments"].([]any)[0].(map[string]any)["enabled"] = true
	for k, v := range extra {
		body[k] = v
	}
	return doWaveBJSON(e.t, e.srv, http.MethodPut, "/admin/api/connections/"+id, consentAdmin, body)
}

func (e *consentEnv) mustEnable(id string, extra map[string]any) {
	e.t.Helper()
	if code, raw := e.enable(id, extra); code != http.StatusOK {
		e.t.Fatalf("enable %s = %d: %s", id, code, raw)
	}
}

func (e *consentEnv) consent(id string) (state string, revision float64) {
	e.t.Helper()
	s := e.conn(id)["subscription"].(map[string]any)
	return s["state"].(string), s["revision"].(float64)
}

func (e *consentEnv) decision(id string, decision map[string]any) map[string]any {
	e.t.Helper()
	c := e.conn(id)
	if _, set := decision["revision"]; !set {
		decision["revision"] = c["subscription"].(map[string]any)["revision"]
	}
	return map[string]any{"id": id, "revision": c["revision"], "subscription_consent": decision}
}

func approval(extra map[string]any) map[string]any {
	d := map[string]any{"action": "approve", "acknowledge_risk": true, "provider_authorized": true, "stops_at_limit": true, "notice_sha256": subscriptionNoticeSHA256()}
	for k, v := range extra {
		d[k] = v
	}
	return d
}

func (e *consentEnv) reviewed(id string) map[string]any {
	e.t.Helper()
	c, ok := e.g.findConnection(id)
	if !ok {
		e.t.Fatal("missing account")
	}
	current, err := e.g.subscriptionConsent(id, c.subscriptionPlan())
	if err != nil {
		e.t.Fatal(err)
	}
	next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: c.subscriptionPlan(), Revision: current.Revision}
	v, err := e.g.reviewSubscription(e.t.Context(), c, current, &next, e.g.channels.snapshot())
	if err != nil {
		e.t.Fatal(err)
	}
	return approval(map[string]any{"preview": v.Preview, "automation": v.Automation})
}

func (e *consentEnv) approve(id string) {
	e.t.Helper()
	e.admin(http.MethodPut, "/admin/api/connections/"+id, e.decision(id, e.reviewed(id)), http.StatusOK)
}

func (e *consentEnv) revoke(id string) {
	e.t.Helper()
	e.admin(http.MethodPut, "/admin/api/connections/"+id, e.decision(id, map[string]any{"action": "revoke"}), http.StatusOK)
}

// call asks for a chat completion and checks the status and the upstream calls
// made with the key of account.
func (e *consentEnv) call(key, model, account string, want, wantCalls int) {
	e.t.Helper()
	before := e.calls(account)
	code, raw := doWaveBJSON(e.t, e.srv, http.MethodPost, "/v1/chat/completions", key, map[string]any{
		"model": model, "messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if code != want || e.calls(account)-before != wantCalls {
		e.t.Fatalf("call %s = %d with %d calls to %s, want %d with %d: %s", model, code, e.calls(account)-before, account, want, wantCalls, raw)
	}
}

func (e *consentEnv) calls(account string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.hits[account]
}

func (e *consentEnv) lists(key, model string) bool {
	e.t.Helper()
	code, raw := doWaveBJSON(e.t, e.srv, http.MethodGet, "/v1/models", key, nil)
	if code != http.StatusOK {
		e.t.Fatalf("list models = %d: %s", code, raw)
	}
	return strings.Contains(string(raw), `"`+model+`"`)
}

func (e *consentEnv) audits(action string) []access.AuditEvent {
	e.t.Helper()
	events, err := e.g.configRepo().(access.IdentityRepository).QueryAuditEvents(context.Background(), access.AuditQuery{Action: action})
	if err != nil {
		e.t.Fatal(err)
	}
	return events
}

// decisions returns audit records of one kind of decision.
func (e *consentEnv) decisions(to string) (out []access.AuditEvent) {
	e.t.Helper()
	for _, ev := range e.audits("connection.update") {
		if slices.ContainsFunc(ev.Changes, func(c access.AuditChange) bool { return c.Field == "status" && c.To == to }) {
			out = append(out, ev)
		}
	}
	return out
}

func TestMemberSupplierKeepsPublicNames(t *testing.T) {
	for _, mode := range []pricing.BillingMode{pricing.BillingSubscriptionQuota, pricing.BillingFreePool, pricing.BillingPayGo} {
		if got := memberProviderID("qwen", mode); got != "qwen" {
			t.Errorf("registered supplier in %s = %q", mode, got)
		}
		want := ""
		if mode == pricing.BillingPayGo {
			want = "custom-api"
		}
		if got := memberProviderID("custom-api", mode); got != want {
			t.Errorf("custom supplier in %s = %q, want %q", mode, got, want)
		}
	}
}

func TestMemberModelAndUsageOmitAccountFunding(t *testing.T) {
	e := newConsentEnv(t)
	e.account("private-supply", "subscription_quota", "studio", 0)
	e.mustEnable("private-supply", nil)
	e.approve("private-supply")
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"studio","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+consentBob)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.g.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || e.calls("private-supply") != 1 {
		t.Fatalf("model call = %d", w.Code)
	}
	if strings.Contains(w.Header().Get("X-Tollarch-Provider")+w.Header().Get("X-Tollarch-Fallback-From"), "private-supply") {
		t.Error("response exposed the subscription account name as a supplier")
	}
	for _, name := range []string{"private-suppl/studio", "studi"} {
		code, raw := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
			"model": name, "messages": []map[string]string{{"role": "user", "content": "hi"}},
		})
		if code != http.StatusBadRequest || e.calls("private-supply") != 1 || strings.Contains(string(raw), "private-supply") {
			t.Errorf("mistyped model %q returned %d or suggested a private account", name, code)
		}
		if name == "studi" && !strings.Contains(string(raw), "studio") {
			t.Error("lost the public model suggestion")
		}
	}
	e.g.Bus.Wait()
	read := func(path string) []byte {
		t.Helper()
		code, raw := doWaveBJSON(t, e.srv, http.MethodGet, path, consentBob, nil)
		if code != http.StatusOK {
			t.Fatalf("%s = %d", path, code)
		}
		for _, field := range []string{"subscription", "billing_mode", "account_pool", "pool_id", "private-supply", "connection_id", "upstream_model", "price_source"} {
			if strings.Contains(string(raw), field) {
				t.Errorf("%s exposed %q", path, field)
			}
		}
		return raw
	}
	for _, show := range []bool{true, false} {
		e.g.setVisibilityCache(e.g.visibilityStore(), show, 1)
		for _, path := range []string{"/v1/models", "/portal/api/me", "/portal/api/usage"} {
			if !strings.Contains(string(read(path)), "studio") {
				t.Errorf("%s omitted the public model", path)
			}
		}
		var dir struct {
			Show   bool              `json:"show_providers"`
			Models []portalModelCard `json:"models"`
		}
		if err := json.Unmarshal(read("/portal/api/models"), &dir); err != nil || dir.Show != show || len(dir.Models) != 1 {
			t.Fatalf("member directory (show providers %v): %v, %v", show, dir, err)
		}
		price := dir.Models[0].Price
		if price == nil || price.Input == nil || *price.Input != 0 || price.Output == nil || *price.Output != 0 || price.Currency != "USD" {
			t.Errorf("member rates (show providers %v): %+v", show, price)
		}
	}
	if state, _ := e.consent("private-supply"); state != "approved" {
		t.Fatalf("administrator lost the approval: %s", state)
	}
	e.account("another-account", "paygo", "studio", 5)
	e.mustEnable("another-account", nil)
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 2)
	read("/portal/api/models")
}

func TestSubscriptionNeedsApprovalForEveryCaller(t *testing.T) {
	e := newConsentEnv(t)
	e.cfg.Groups["ops"] = config.Group{}
	e.start()
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)

	// Importing the credential and turning the route on grant nothing.
	if state, _ := e.consent("plan"); state != access.SubscriptionNone {
		t.Fatalf("new subscription account is %q", state)
	}
	for _, key := range []string{consentAdmin, consentBob} {
		e.call(key, "plan-m", "plan", http.StatusForbidden, 0)
		if e.lists(key, "plan-m") {
			t.Fatalf("%s is offered a model that no one approved", key)
		}
	}

	refused := func(want int, decision map[string]any) {
		t.Helper()
		e.admin(http.MethodPut, "/admin/api/connections/plan", e.decision("plan", decision), want)
		if state, _ := e.consent("plan"); state != access.SubscriptionNone {
			t.Fatalf("refused decision %v left %q", decision, state)
		}
	}
	for _, field := range []string{"notice_sha256", "acknowledge_risk", "provider_authorized", "stops_at_limit", "preview"} {
		missing := e.reviewed("plan")
		delete(missing, field)
		refused(http.StatusBadRequest, missing)
	}
	for _, field := range []string{"groups", "members", "service_accounts"} {
		obsolete := e.reviewed("plan")
		obsolete[field] = []string{"eng"}
		refused(http.StatusBadRequest, obsolete)
	}
	stale := e.reviewed("plan")
	stale["revision"] = 7
	refused(http.StatusConflict, stale)
	e.approve("plan")
	e.call(consentBob, "plan-m", "plan", http.StatusOK, 1)
	e.call(consentAdmin, "plan-m", "plan", http.StatusOK, 1)
	e.call(consentCarol, "plan-m", "plan", http.StatusForbidden, 0)
	if !e.lists(consentBob, "plan-m") || !e.lists(consentAdmin, "plan-m") || e.lists(consentCarol, "plan-m") {
		t.Fatal("model listing differs from effective grants")
	}
	events := e.decisions(access.SubscriptionApproved)
	if len(events) != 1 || events[0].Actor != "admin" || events[0].CreatedAt.IsZero() || events[0].TargetID != "plan" {
		t.Fatalf("want one approval record naming the approver: %+v", events)
	}
	record, _ := json.Marshal(events[0])
	for _, part := range []string{"revision=1", subscriptionNoticeSHA256(), `"field":"revision"`, `"field":"provider"`} {
		if !strings.Contains(string(record), part) {
			t.Fatalf("the record misses %s: %s", part, record)
		}
	}
	if !strings.Contains(string(record), "model permissions") || strings.Contains(string(record), consentAdmin) || strings.Contains(string(record), e.up.URL) {
		t.Fatalf("the record must name the scope and nothing secret: %s", record)
	}

	e.cfg.Groups["eng"] = config.Group{}
	e.start()
	e.call(consentAdmin, "plan-m", "plan", http.StatusOK, 1)
	e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)

	// Another address or billing mode needs a withdrawal first.
	moved := e.conn("plan")
	moved["billing_mode"] = "paygo"
	e.admin(http.MethodPut, "/admin/api/connections/plan", moved, http.StatusBadRequest)

	e.revoke("plan")
	e.call(consentAdmin, "plan-m", "plan", http.StatusForbidden, 0)
	e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)
	events = e.decisions(access.SubscriptionRevoked)
	if len(events) != 1 {
		t.Fatal("want one withdrawal record")
	}
	if record, _ := json.Marshal(events[0]); !strings.Contains(string(record), subscriptionNoticeSHA256()) {
		t.Fatalf("the withdrawal does not name the notice of its approval: %s", record)
	}
	e.start() // a restart keeps the withdrawal
	e.call(consentAdmin, "plan-m", "plan", http.StatusForbidden, 0)

	e.admin(http.MethodPut, "/admin/api/connections/plan", map[string]any{
		"id": "plan", "revision": e.conn("plan")["revision"], "billing_mode": "paygo", "subscription_consent": map[string]any{"action": "revoke"},
	}, http.StatusBadRequest)
}

func TestSubscriptionIsNotReachedThroughAnotherName(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.account("paid", "paygo", "paid-m", 0)
	e.mustEnable("paid", nil)
	slot := modelSlot{Name: "team/high", PrimaryModel: "paid-m", FallbackModels: []string{"plan-m"}}
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.onCall["paid"] = func() bool { return true }
	e.approve("plan")

	// Removing the model grant must also remove access through the fixed name.
	e.cfg.Groups["eng"] = config.Group{Allow: []string{"model:managed/paid-m"}}
	e.start()
	if code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
		"model": "team/high", "messages": []map[string]string{{"role": "user", "content": "hi"}}}); code == http.StatusOK || e.calls("plan") != 0 {
		t.Fatalf("a fallback reached the subscription: %d, %d calls", code, e.calls("plan"))
	}
	e.call(consentAdmin, "team/high", "plan", http.StatusOK, 1)
	e.revoke("plan")
	if code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentAdmin, map[string]any{
		"model": "team/high", "messages": []map[string]string{{"role": "user", "content": "hi"}}}); code == http.StatusOK || e.calls("plan") != 1 {
		t.Fatalf("a fallback reached the withdrawn subscription: %d, %d calls", code, e.calls("plan"))
	}
}

func TestSubscriptionWithdrawalStopsTheNextAttempt(t *testing.T) {
	for _, withdrawn := range []bool{false, true} {
		e := newConsentEnv(t)
		e.account("paid", "paygo", "both-m", 10)
		e.mustEnable("paid", nil)
		e.account("plan", "subscription_quota", "both-m", 0)
		e.mustEnable("plan", nil)
		e.approve("plan")
		withdraw := e.decision("plan", map[string]any{"action": "revoke"})
		// The metered route fails after the routes were chosen; the standby is next.
		e.onCall["paid"] = func() bool {
			if withdrawn {
				if code, raw := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/plan", consentAdmin, withdraw); code != http.StatusOK {
					t.Errorf("withdraw = %d: %s", code, raw)
				}
			}
			return true
		}
		code, raw := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
			"model": "both-m", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
		if want := map[bool]int{false: 1, true: 0}[withdrawn]; (code == http.StatusOK) == withdrawn || e.calls("paid") != 1 || e.calls("plan") != want {
			t.Fatalf("withdrawn=%v: %d, %d metered and %d subscription calls: %s", withdrawn, code, e.calls("paid"), e.calls("plan"), raw)
		}
	}
}

func TestSubscriptionRecheckBeforeEgress(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	r := httptest.NewRequest(http.MethodPost, "/v1/embeddings", nil)
	r.Header.Set("Authorization", "Bearer "+consentBob)
	p, err := e.g.Access.RevalidateRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	rows, ok, err := e.g.channelCandidates(p, "plan-m", "plan-m", true, e.g.channels.snapshot())
	if !ok || err != nil || len(rows) != 1 {
		t.Fatalf("candidates: %v %v %v", rows, ok, err)
	}
	if err := e.g.checkDeployment(r, &rows[0]); err != nil {
		t.Fatalf("approved route refused: %v", err)
	}
	e.revoke("plan")
	if err := e.g.checkDeployment(r, &rows[0]); !errors.Is(err, access.ErrNotEntitled) {
		t.Fatalf("recheck after withdrawal = %v", err)
	}
}

func TestSubscriptionServiceAccountRequiresCoveredPurpose(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	_, secret := e.serviceKey()
	e.call(secret, "plan-m", "plan", http.StatusForbidden, 0)
	e.call(consentBob, "plan-m", "plan", http.StatusOK, 1)
	humanOnly := e.reviewed("plan")
	humanOnly["automation"] = false
	e.admin("PUT", "/admin/api/connections/plan", e.decision("plan", humanOnly), 400)
	e.call(secret, "plan-m", "plan", http.StatusForbidden, 0)
	e.approve("plan")
	e.call(secret, "plan-m", "plan", http.StatusOK, 1)
	e.cfg.Groups["eng"] = config.Group{}
	e.start()
	e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)
	e.call(secret, "plan-m", "plan", http.StatusForbidden, 0)
}

// forgetConsent makes the database look like one of an earlier version, which
// holds no consent documents, and starts the gateway on it.
func (e *consentEnv) forgetConsent() {
	e.t.Helper()
	e.exec(`DELETE FROM quota_settings WHERE kind='connection'`)
	e.start()
}

func (e *consentEnv) exec(query string) {
	e.t.Helper()
	if err := e.g.configRepo().WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// serviceKey adds a service account of eng and returns its ID and a key.
func (e *consentEnv) serviceKey() (string, string) {
	e.t.Helper()
	ctx, revision := context.Background(), uint64(0)
	ev := access.AuditEvent{RequestID: "r", Actor: "admin", AuthMethod: "api_key", Action: "service_account.create"}
	account, err := e.g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{Revision: &revision, Name: "nightly", Owner: "admin", Groups: []string{"eng"}}, ev)
	if err != nil {
		e.t.Fatal(err)
	}
	_, _, secret, err := e.g.Access.IssueServiceKey(ctx, account.ID, access.ServiceAccountChange{Revision: &account.Revision, Name: "runner"}, ev)
	if err != nil {
		e.t.Fatal(err)
	}
	return account.ID, secret
}

func TestSubscriptionMissingConsentStaysClosed(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.account("extra", "subscription_quota", "extra-m", 0)
	e.account("paid", "paygo", "paid-m", 0)
	e.mustEnable("paid", nil)
	_, earlierService := e.serviceKey()
	e.cfg.Groups["ops"] = config.Group{} // no grant yet at the upgrade
	e.forgetConsent()

	if state, _ := e.consent("plan"); state != access.SubscriptionNone {
		t.Fatalf("unapproved plan state %q", state)
	}
	for _, key := range []string{consentBob, consentAdmin, earlierService} {
		e.call(key, "plan-m", "plan", http.StatusForbidden, 0)
	}
	if len(e.decisions(access.SubscriptionApproved)) != 0 {
		t.Fatal("startup must never grant access")
	}

	// Nobody joins later: not by a group grant, as a new member of an entitled
	// group, as a new service account, or through a fixed name.
	e.cfg.Groups["ops"] = config.Group{Allow: []string{"model:*"}}
	e.cfg.Users["dave"] = config.User{Name: "Dave", Groups: []string{"eng"}}
	e.cfg.Keys = append(e.cfg.Keys, config.Key{Key: "consent-dave-key", User: "dave", Name: "dave"})
	e.start()
	_, laterService := e.serviceKey()
	slot := modelSlot{Name: "team/high", PrimaryModel: "plan-m"}
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{consentCarol, "consent-dave-key", laterService} {
		e.call(key, "plan-m", "plan", http.StatusForbidden, 0)
		e.call(key, "team/high", "plan", http.StatusForbidden, 0)
		if e.lists(key, "plan-m") {
			t.Fatalf("%s is offered a model it could not use at the upgrade", key)
		}
	}
	e.call(consentBob, "team/high", "plan", http.StatusForbidden, 0)
	body := e.conn("plan")
	body["default_groups"] = []string{"ops"}
	e.admin(http.MethodPut, "/admin/api/connections/plan", body, http.StatusOK)
	e.call(consentCarol, "plan-m", "plan", http.StatusForbidden, 0)
	e.mustEnable("extra", nil)
	e.call(consentAdmin, "extra-m", "extra", http.StatusForbidden, 0)
	// An account added later does not count as earlier, not even after a restart.
	e.account("late", "subscription_quota", "late-m", 0)
	e.mustEnable("late", nil)
	e.start()
	e.call(consentBob, "late-m", "late", http.StatusForbidden, 0)

	e.cfg.Groups["eng"] = config.Group{}
	e.start()
	e.approve("plan")
	e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)
	e.call(consentCarol, "plan-m", "plan", http.StatusOK, 1)
	e.revoke("extra")
	if state, _ := e.consent("extra"); state != access.SubscriptionRevoked {
		t.Fatalf("withdrawn earlier account is %q", state)
	}
}

func TestSubscriptionConsentEndsWithItsAccount(t *testing.T) {
	for _, earlier := range []bool{false, true} {
		e := newConsentEnv(t)
		e.account("plan", "subscription_quota", "plan-m", 0)
		e.mustEnable("plan", nil)
		if earlier {
			e.forgetConsent()
		} else {
			e.approve("plan")
		}
		if earlier {
			e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)
		} else {
			e.call(consentBob, "plan-m", "plan", http.StatusOK, 1)
		}

		// No route deletes an account yet; the store does when a write omits it.
		e.g.channels.mu.Lock()
		ev := access.AuditEvent{RequestID: "r", Actor: "admin", AuthMethod: "api_key", Action: "connection.update"}
		err := e.g.commitRoutingWithAudit([]Connection{}, e.g.channels.proxies, &ev)
		e.g.channels.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		e.account("plan", "subscription_quota", "plan-m", 0)
		e.mustEnable("plan", nil)
		e.start()
		if state, revision := e.consent("plan"); state != access.SubscriptionNone || revision != 0 {
			t.Fatalf("earlier=%v: the new account inherited %q at revision %v", earlier, state, revision)
		}
		e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)
	}
}

func TestSubscriptionWritesOfTwoReplicasDoNotDiverge(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	stale := e.replica()
	moved := e.conn("plan")
	moved["billing_mode"] = "paygo"
	e.admin(http.MethodPut, "/admin/api/connections/plan", moved, http.StatusOK)
	// The stale replica still sees a subscription; the store does not.
	stale.admin(http.MethodPut, "/admin/api/connections/plan", stale.decision("plan", stale.reviewed("plan")), http.StatusConflict)

	e = newConsentEnv(t)
	e.account("plan", "paygo", "plan-m", 0)
	e.mustEnable("plan", nil)
	stale = e.replica()
	body := e.conn("plan")
	body["billing_mode"] = "subscription_quota"
	e.admin(http.MethodPut, "/admin/api/connections/plan", body, http.StatusOK)
	e.approve("plan")
	// The stale replica still sees a metered account and would write it back.
	body = stale.conn("plan")
	body["name"] = "renamed"
	stale.admin(http.MethodPut, "/admin/api/connections/plan", body, http.StatusBadRequest)
	if got := e.replica().conn("plan")["billing_mode"]; got != "subscription_quota" {
		t.Fatalf("billing mode in the store = %v", got)
	}
}

func TestSubscriptionWithdrawnWhileQueued(t *testing.T) {
	e := newConsentEnv(t)
	e.cfg.Groups["eng"] = config.Group{Allow: []string{"model:*"}, Budget: map[string]float64{"USD": 100}} // so that the request holds money
	e.start()
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	wait := e.queueModelRequest()
	e.revoke("plan")
	code, raw := wait()
	if code != http.StatusForbidden || e.calls("plan") != 0 {
		t.Fatalf("queued request after a withdrawal = %d with %d calls: %s", code, e.calls("plan"), raw)
	}
	var open int
	if err := e.g.configRepo().WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT (SELECT COUNT(*) FROM quota_reservations) + (SELECT COUNT(*) FROM ledger_events WHERE status='pending')`).Scan(&open)
	}); err != nil || open != 0 {
		t.Fatalf("%d holds or intents left open: %v", open, err)
	}
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 2)
	if len(rows) != 1 || len(rows[0].Attempts) != 0 || rows[0].Funding().Mode != "unsent" ||
		rows[0].CostPending || rows[0].Microdollars == nil || *rows[0].Microdollars != 0 {
		t.Errorf("withdrawal with zero outbound attempts was counted as usage: %d rows", len(rows))
	}
	var page struct {
		Matched int            `json:"matched"`
		Funding []fundingTotal `json:"funding"`
	}
	if err := json.Unmarshal(e.admin("GET", "/admin/api/audit?user=bob", nil, 200), &page); err != nil || page.Matched != 1 || len(page.Funding) != 0 {
		t.Fatalf("expected one local refusal in the log and no source in the chart: %v %+v", err, page)
	}
}

func TestSubscriptionConsentThatCannotBeReadIsUnavailable(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.exec(`UPDATE quota_settings SET value='{' WHERE kind='connection' AND target='plan'`)
	code, raw := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
		"model": "plan-m", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if code != http.StatusServiceUnavailable || !strings.Contains(string(raw), "ledger_unavailable") || e.calls("plan") != 0 {
		t.Fatalf("unreadable consent = %d with %d calls: %s", code, e.calls("plan"), raw)
	}
	if state, _ := e.consent("plan"); state != "unknown" || e.lists(consentBob, "plan-m") {
		t.Fatalf("unreadable consent shows as %q", state)
	}
}

func waitUntil(t *testing.T, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the condition never held")
		}
	}
}

func TestSubscriptionWithdrawalRecordsWhatWasApproved(t *testing.T) {
	e := newConsentEnv(t)
	e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
		"id": "plan", "name": "plan", "base_url": "https://tokenhub.tencentmaas.com/plan/v3", "api_key": "plan", "proxy": "direct",
		"auto_sync": false, "billing_mode": "subscription_quota", "default_groups": []string{}, "deployments": []any{map[string]any{"id": "plan-route", "name": "Test", "protocol": "openai-chat", "public_model": "sample", "upstream_model": "sample", "enabled": false}},
	}, http.StatusCreated)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.revoke("plan")
	approved, revoked := e.decisions(access.SubscriptionApproved), e.decisions(access.SubscriptionRevoked)
	if len(approved) != 1 || len(revoked) != 1 {
		t.Fatalf("%d approvals and %d withdrawals", len(approved), len(revoked))
	}
	terms := "https://cloud.tencent.com/document/product/1823/130659"
	for _, ev := range []access.AuditEvent{approved[0], revoked[0]} {
		for field, want := range map[string]string{"note": subscriptionNoticeSHA256(), "address": terms} {
			if !slices.ContainsFunc(ev.Changes, func(c access.AuditChange) bool { return c.Field == field && c.To == want }) || !strings.Contains(ev.Summary, want) {
				t.Errorf("%q does not record %s %q: %+v", ev.Summary, field, want, ev.Changes)
			}
		}
	}
}

func TestSubscriptionApprovalEndsWithItsCredential(t *testing.T) {
	for _, served := range []string{access.SubscriptionApproved, access.SubscriptionNone} {
		t.Run(served, func(t *testing.T) {
			e := newConsentEnv(t)
			e.account("plan", "subscription_quota", "plan-m", 0)
			e.mustEnable("plan", nil)
			if served == access.SubscriptionNone {
				e.forgetConsent()
			} else {
				e.approve("plan")
			}

			// The same key under another name or a new envelope is the same account.
			e.mustEnable("plan", map[string]any{"name": "renamed"})
			e.admin(http.MethodPut, "/admin/api/connections/plan", map[string]any{"id": "plan", "revision": e.conn("plan")["revision"], "reseal": true}, http.StatusOK)
			t.Setenv(seal.EnvPreviousSealKey, os.Getenv(seal.EnvSealKey))
			t.Setenv(seal.EnvSealKey, testSealKey(9))
			if n, err := e.g.ResealAllCredentials(context.Background(), e.g.defaultAuditActor()); err != nil || n != 1 {
				t.Fatalf("reseal = %d, %v", n, err)
			}
			e.start()
			if state, _ := e.consent("plan"); state != served {
				t.Fatalf("an edit without a new key left %q", state)
			}
			if served == access.SubscriptionNone {
				e.call(consentBob, "plan-m", "plan", http.StatusForbidden, 0)
			} else {
				e.call(consentBob, "plan-m", "plan", http.StatusOK, 1)
			}

			// Two ways to replace the key, each with one record.
			for i, body := range []map[string]any{{"id": "plan", "api_key": "plan-2", "rotate_key": true}, nil} {
				key := "plan-2"
				if body == nil {
					key, body = "plan-3", e.conn("plan")
					body["api_key"] = key
				}
				body["revision"] = e.conn("plan")["revision"]
				before := len(e.audits(""))
				e.admin(http.MethodPut, "/admin/api/connections/plan", body, http.StatusOK)
				if n := len(e.audits("connection.secret.rotate")); n != i+1 || len(e.audits("")) != before+1 {
					t.Fatalf("%d records of %d replaced keys, %d in all", n, i+1, len(e.audits(""))-before)
				}
				for range 2 { // before and after a restart
					e.call(consentBob, "plan-m", key, http.StatusForbidden, 0)
					if state, _ := e.consent("plan"); state != access.SubscriptionNone {
						t.Fatalf("a replaced key left %q", state)
					}
					e.start()
				}
				e.approve("plan")
				e.call(consentBob, "plan-m", key, http.StatusOK, 1)
			}
			e.mustEnable("plan", map[string]any{"credential_env": "TOLLARCH_CHANNEL_KEY_OTHER"})
			if state, _ := e.consent("plan"); state != access.SubscriptionNone {
				t.Fatalf("another credential variable left %q", state)
			}
		})
	}
}

// Another replica changes the account; this one has not loaded that yet.
func TestPostgresSubscriptionOfAStaleReplica(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("plan", "paygo", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.account("old", "subscription_quota", "old-m", 0)
	e.mustEnable("old", nil)
	e.cfg.Groups["ops"] = config.Group{} // no grant yet at the upgrade
	e.forgetConsent()
	e.approve("old")
	stale := e.replica()
	call := func(key, model string, want, wantCalls int) {
		t.Helper()
		total := func() int { return e.calls("plan") + e.calls("plan-2") + e.calls("old") }
		before := total()
		code, raw := doWaveBJSON(t, stale.srv, http.MethodPost, "/v1/chat/completions", key, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
		if code != want || total()-before != wantCalls {
			t.Fatalf("stale replica: %s = %d with %d calls, want %d with %d: %s", model, code, total()-before, want, wantCalls, raw)
		}
	}
	call(consentBob, "plan-m", http.StatusOK, 1)
	call(consentBob, "old-m", http.StatusOK, 1)
	call(consentCarol, "old-m", http.StatusForbidden, 0)

	e.mustEnable("plan", map[string]any{"billing_mode": "subscription_quota"})
	call(consentBob, "plan-m", http.StatusForbidden, 0)
	e.approve("plan")
	// Approval alone cannot change the stale replica's reservation or prices.
	call(consentBob, "plan-m", http.StatusServiceUnavailable, 0)
	stalePaygo := stale
	stale = e.replica()
	call(consentBob, "plan-m", http.StatusOK, 1)
	call(consentCarol, "plan-m", http.StatusForbidden, 0)
	e.exec(`UPDATE quota_settings SET value='{' || value WHERE kind='connection' AND target='plan'`)
	call(consentBob, "plan-m", http.StatusServiceUnavailable, 0)
	e.exec(`UPDATE quota_settings SET value=substr(value, 2) WHERE kind='connection' AND target='plan'`)
	call(consentBob, "plan-m", http.StatusOK, 1)

	// The approval of the new key does not cover the one that the replica holds.
	e.mustEnable("plan", map[string]any{"api_key": "plan-2"})
	e.approve("plan")
	subscriptionReplica := stale
	stale = stalePaygo
	call(consentBob, "plan-m", http.StatusServiceUnavailable, 0)
	stale = subscriptionReplica
	call(consentBob, "plan-m", http.StatusForbidden, 0)
	if err := stale.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	call(consentBob, "plan-m", http.StatusOK, 1)
	e.revoke("plan")
	call(consentBob, "plan-m", http.StatusForbidden, 0)
	e.mustEnable("plan", map[string]any{"billing_mode": "paygo"})
	call(consentBob, "plan-m", http.StatusForbidden, 0)
	if err := stale.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	call(consentBob, "plan-m", http.StatusOK, 1)
	e.exec(`ALTER TABLE channel_billing_policies RENAME TO unreadable`)
	call(consentBob, "old-m", http.StatusServiceUnavailable, 0)
	var open int
	if err := e.g.configRepo().WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT COUNT(*) FROM ledger_events WHERE status='pending'`).Scan(&open)
	}); err != nil || open != 0 {
		t.Fatalf("%d intents left open: %v", open, err)
	}
}

func TestSubscriptionFollowsModelMembershipButBindsFixedNames(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.cfg.Users["dave"] = config.User{Name: "Dave", Groups: []string{"eng"}}
	e.cfg.Keys = append(e.cfg.Keys, config.Key{Key: "consent-dave-key", User: "dave", Name: "dave"})
	e.start()
	slot := modelSlot{Name: "team/new", PrimaryModel: "plan-m"}
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.call(consentBob, "plan-m", "plan", http.StatusOK, 1)
	e.call("consent-dave-key", "plan-m", "plan", http.StatusOK, 1)
	e.call(consentBob, slot.Name, "plan", http.StatusForbidden, 0)
	if e.lists(consentBob, slot.Name) || !e.lists("consent-dave-key", "plan-m") {
		t.Fatal("new path advertised without approval")
	}
	e.approve("plan")
	e.call("consent-dave-key", slot.Name, "plan", http.StatusOK, 1)
	e.revoke("plan")
	if e.lists(consentBob, slot.Name) {
		t.Fatal("old slot remains visible")
	}
}

func TestSubscriptionRefusalDoesNotBuyFallback(t *testing.T) {
	e := newConsentEnv(t)
	e.account("paid", "paygo", "both-m", 0)
	e.mustEnable("paid", nil)
	for priority, account := range []string{"alternate", "plan"} {
		e.account(account, "subscription_quota", "both-m", priority+10)
		e.mustEnable(account, nil)
		e.approve(account)
	}
	e.onCall["plan"] = func() bool { return true }
	code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{"model": "both-m", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if code == http.StatusOK || e.calls("plan") != 1 || e.calls("paid")+e.calls("alternate") != 0 {
		t.Fatalf("refusal switched accounts: %d, plan %d paid %d alternate %d", code, e.calls("plan"), e.calls("paid"), e.calls("alternate"))
	}
	e.revoke("plan")
	e.revoke("alternate")
	e.call(consentBob, "both-m", "paid", http.StatusForbidden, 0)
}

func TestSubscriptionRestrictedPlanRefusesApproval(t *testing.T) {
	e := newConsentEnv(t)
	e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
		"id": "plan", "name": "plan", "base_url": "https://coding.dashscope.aliyuncs.com/v1", "api_key": "plan", "proxy": "direct",
		"auto_sync": false, "billing_mode": "subscription_quota", "default_groups": []string{}, "deployments": []any{},
	}, http.StatusCreated)
	view := e.conn("plan")["subscription"].(map[string]any)
	if view["restricted"] != "qwen" || view["terms_url"] != "https://help.aliyun.com/zh/model-studio/coding-plan-faq" {
		t.Fatalf("missing restriction: %v", view)
	}
	e.admin(http.MethodPut, "/admin/api/connections/plan", e.decision("plan", e.reviewed("plan")), http.StatusBadRequest)
}

func TestPostgresSubscriptionRejectsStaleDeploymentAndAlias(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	slot, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), modelSlot{Name: "team/plan", PrimaryModel: "plan-m"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	e.approve("plan")
	stale := e.replica()
	call := func(name string, status, want int) {
		t.Helper()
		before := e.calls("plan")
		got, _ := doWaveBJSON(t, stale.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{"model": name, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
		if got != status || e.calls("plan")-before != want {
			t.Fatalf("%s got %d with %d calls", name, got, e.calls("plan")-before)
		}
	}
	call(slot.Name, http.StatusOK, 1)
	slot.PrimaryModel = ""
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	call(slot.Name, http.StatusServiceUnavailable, 0)
	call("plan-m", http.StatusOK, 1)
	body := e.conn("plan")
	body["deployments"].([]any)[0].(map[string]any)["enabled"] = false
	e.admin(http.MethodPut, "/admin/api/connections/plan", body, http.StatusOK)
	call("plan-m", http.StatusServiceUnavailable, 0)
}

func TestSubscriptionOverrideCannotDefeatRestrictions(t *testing.T) {
	e := newConsentEnv(t)
	for _, mode := range []string{"paygo", "free_pool", "subscription_quota"} {
		slug := strings.ReplaceAll(mode, "_", "-")
		e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
			"id": "restricted-" + slug, "name": mode, "base_url": "https://coding.dashscope.aliyuncs.com/v1", "api_key": "test", "proxy": "direct",
			"auto_sync": false, "billing_mode": mode, "default_groups": []string{},
			"deployments": []map[string]any{{"id": "route-" + slug, "name": mode, "protocol": "openai-chat", "public_model": "restricted-" + slug, "upstream_model": "m", "enabled": false}},
		}, http.StatusCreated)
		e.mustEnable("restricted-"+slug, nil)
		if e.lists(consentBob, "restricted-"+slug) {
			t.Fatalf("listed restricted plan as %s", mode)
		}
	}
	e.forgetConsent()
	if e.lists(consentBob, "restricted-subscription-quota") {
		t.Fatal("legacy account bypassed restrictions")
	}
}

func TestSubscriptionDisabledPaidPrimaryCannotPromoteStandby(t *testing.T) {
	e := newConsentEnv(t)
	e.cfg.Groups["ops"] = config.Group{}
	e.start()
	e.account("offline", "paygo", "shared-m", 20)
	e.account("plan", "subscription_quota", "shared-m", 10)
	e.account("standby", "paygo", "shared-m", 0)
	e.mustEnable("plan", nil)
	e.mustEnable("standby", nil)
	e.approve("plan")
	e.call(consentBob, "shared-m", "plan", http.StatusOK, 1)
	e.call(consentCarol, "shared-m", "standby", http.StatusForbidden, 0)
	e.revoke("plan")
	e.call(consentBob, "shared-m", "standby", http.StatusForbidden, 0)
}

func TestSubscriptionDeniedPrimaryHidesTheBackupName(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 10)
	e.mustEnable("plan", nil)
	e.account("backup", "free_pool", "backup-m", 0)
	e.mustEnable("backup", nil)
	slot := modelSlot{Name: "team/test", PrimaryModel: "plan-m", FallbackModels: []string{"backup-m"}}
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.approve("plan")
	if !e.lists(consentBob, slot.Name) {
		t.Fatal("approved slot absent")
	}
	e.revoke("plan")
	e.call(consentBob, slot.Name, "backup", http.StatusForbidden, 0)
	if e.lists(consentBob, slot.Name) {
		t.Fatal("advertised revoked primary")
	}
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	mine := e.g.memberSubscriptionRoutes(p, e.g.channels.snapshot(), "")
	reach := newRouteReach(channelRoutes(mine), e.g.RouterHealth(), e.g.slotList())
	if slots := e.g.visibleSlotsAt(p, e.g.channelCapabilities(p), reach); len(slots) != 0 {
		t.Fatal("portal falsely advertised access via the backup")
	}
}

func TestPostgresSubscriptionReplacesPaidSlotOnAnotherReplica(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("paid", "paygo", "paid-m", 0)
	e.mustEnable("paid", nil)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	slot, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), modelSlot{Name: "team/coding", PrimaryModel: "paid-m"}, e.g.defaultAuditActor())
	if err != nil {
		t.Fatal(err)
	}
	stale := e.replica()
	e.call(consentBob, slot.Name, "paid", http.StatusOK, 1)
	slot.PrimaryModel = "plan-m"
	if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.approve("plan")
	code, _ := doWaveBJSON(t, stale.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{"model": slot.Name, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if code != http.StatusServiceUnavailable || e.calls("paid") != 1 || e.calls("plan") != 0 {
		t.Fatalf("stale price: %d, paid=%d plan=%d", code, e.calls("paid"), e.calls("plan"))
	}
	e.call(consentBob, slot.Name, "plan", http.StatusOK, 1)
}

func TestPostgresSubscriptionNewPrimaryCannotLeaveOldPrice(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("paid", "paygo", "both-m", 0)
	e.mustEnable("paid", nil)
	stale := e.replica()
	e.account("plan", "subscription_quota", "both-m", 10)
	e.mustEnable("plan", nil)
	e.approve("plan")
	code, _ := doWaveBJSON(t, stale.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{"model": "both-m", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if code != http.StatusServiceUnavailable || e.calls("paid") != 0 || e.calls("plan") != 0 {
		t.Fatalf("old paid route: %d, paid=%d plan=%d", code, e.calls("paid"), e.calls("plan"))
	}
	stale.g.Bus.Wait()
	if row := mustLedgerRecent(t, stale.g.Ledger, "bob", 1)[0]; row.Funding().Mode != "unsent" {
		t.Errorf("local routing refusal counted as %s", row.Funding().Mode)
	}
	e.call(consentBob, "both-m", "plan", http.StatusOK, 1)
}

// A fixed name can retain its captured fallback order through an ordinary
// edit, but a subscription in either version needs fresh authorization.
func TestSubscriptionSlotOrderChange(t *testing.T) {
	for _, db := range []string{"sqlite", "postgres"} {
		t.Run(db, func(t *testing.T) {
			var e *consentEnv
			if db == "postgres" {
				e = newConsentEnvOn(t, postgresTestDSN(t))
			} else {
				e = newConsentEnv(t)
			}
			for _, id := range []string{"alpha", "beta", "gamma", "plan"} {
				mode := "paygo"
				if id == "plan" {
					mode = "subscription_quota"
				}
				e.account(id, mode, id+"-m", 0)
				e.mustEnable(id, nil)
			}
			slot := modelSlot{Name: "team/coding", PrimaryModel: "alpha-m"}
			update := func(target string) {
				t.Helper()
				slot.FallbackModels = []string{target + "-m"}
				saved, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor())
				if err != nil {
					t.Fatal(err)
				}
				slot = saved
			}
			r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			r.Header.Set("Authorization", "Bearer "+consentBob)
			p, err := e.g.Access.RevalidateRequest(r)
			if err != nil {
				t.Fatal(err)
			}
			update("beta")
			for _, target := range []string{"gamma", "plan", "beta"} {
				rows, err := e.g.candidates(p, slot.Name, ProviderPrefs{}, "")
				if err != nil || len(rows) != 1 {
					t.Fatalf("candidates: %d, %v", len(rows), err)
				}
				update(target)
				err = e.g.checkRoute(p, &rows[0], slot.Name)
				if (err == nil) != (target == "gamma") {
					t.Fatalf("changed fallback to %s: %v", target, err)
				}
			}
		})
	}
}

func TestSubscriptionNewPrimaryWhileQueued(t *testing.T) {
	e := newConsentEnv(t)
	e.account("paid", "paygo", "both-m", 0)
	e.mustEnable("paid", nil)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer "+consentBob)
	p, err := e.g.Access.RevalidateRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.g.candidates(p, "both-m", ProviderPrefs{}, "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("candidates: %d, %v", len(rows), err)
	}
	e.account("plan", "subscription_quota", "both-m", 10)
	e.mustEnable("plan", nil)
	if err := e.g.checkRoute(p, &rows[0], "both-m"); err == nil {
		t.Fatal("the previous metered primary can still be sent as a standby")
	}
}

func TestSubscriptionSharedStandardEndpoints(t *testing.T) {
	e := newConsentEnv(t)
	for _, tc := range []struct{ protocol, path string }{
		{"anthropic", "/api/anthropic"}, {"openai-responses", "/api/v1"}, {"openai-chat", "/api/coding/paas/v4"},
	} {
		for _, mode := range []string{"paygo", "subscription_quota", "free_pool"} {
			id := tc.protocol + "-" + strings.ReplaceAll(mode, "_", "-")
			e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
				"id": id, "name": id, "base_url": "https://open.bigmodel.cn" + tc.path, "api_key": "test", "proxy": "direct",
				"auto_sync": false, "billing_mode": mode, "default_groups": []string{},
				"deployments": []map[string]any{{"id": "route-" + id, "name": id, "protocol": tc.protocol, "public_model": id, "upstream_model": "m", "enabled": false}},
			}, http.StatusCreated)
			e.mustEnable(id, nil)
			standard := mode == "paygo" && tc.protocol != "openai-chat"
			if listed, regular := e.lists(consentBob, id), e.conn(id)["subscription"] == nil; listed != standard || regular != standard {
				t.Errorf("%s %s: listed=%v, ordinary API=%v, want %v", mode, tc.path, listed, regular, standard)
			}
		}
	}
}

func TestSubscriptionProtectedStaticNameHiddenAfterWithdrawal(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "studio", 10)
	e.mustEnable("plan", nil)
	e.approve("plan")
	e.g.SetPlugins([]*manifest.Manifest{{
		ID: "model-static", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "staticvendor"},
		Models: []string{"studio", "unrelated"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}})
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	for _, show := range []bool{false, true} {
		want := "managed/studio"
		if !show {
			want = e.g.hiddenManagedQualifier("studio")
		}
		if suggestions := e.g.entitledAvailableModelNames(p, show); slices.Contains(suggestions, "studio") || !slices.Contains(suggestions, want) {
			t.Errorf("show providers=%v, active subscription should use %s: %v", show, want, suggestions)
		}
	}
	e.revoke("plan")
	for _, show := range []bool{false, true} {
		if suggestions := e.g.entitledAvailableModelNames(p, show); slices.Contains(suggestions, "studio") || !slices.Contains(suggestions, "unrelated") {
			t.Errorf("show providers=%v, suggestions %v", show, suggestions)
		}
		var visible []string
		for _, c := range e.g.memberCapabilitiesFor(t.Context(), p, show) {
			if c.Kind == "model" {
				visible = append(visible, c.Name)
			}
		}
		if slices.Contains(visible, "studio") || (!show && !slices.Contains(visible, "unrelated")) || (show && len(visible) != 2) {
			t.Errorf("show providers=%v, visible models %v", show, visible)
		}
	}
}

func (e *consentEnv) queueModelRequest() func() (int, []byte) {
	t := e.t
	t.Helper()
	e.g.SetBulkheadConfig(BulkheadConfig{MaxGlobal: 1, AcquireTimeout: time.Minute})
	release, err := e.g.Bulkhead().Acquire(context.Background(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		code int
		raw  []byte
	}
	done := make(chan answer)
	go func() {
		code, raw := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
			"model": "plan-m", "max_tokens": 10, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
		done <- answer{code, raw}
	}()
	waitUntil(t, func() bool {
		global := &e.g.Bulkhead().global
		global.mu.Lock()
		defer global.mu.Unlock()
		return len(global.bucket.waiters) == 1
	})

	return func() (int, []byte) {
		release()
		got := <-done
		return got.code, got.raw
	}
}

func TestSubscriptionPriceChangeWhileWaitingIsLocal(t *testing.T) {
	e := newConsentEnv(t)
	e.account("paid", "paygo", "plan-m", 0)
	e.mustEnable("paid", nil)
	wait := e.queueModelRequest()
	e.account("plan", "subscription_quota", "plan-m", 10)
	e.mustEnable("plan", nil)
	code, _ := wait()
	if code != http.StatusServiceUnavailable || e.calls("paid") != 0 || e.calls("plan") != 0 {
		t.Fatalf("changed route while waiting: status %d, paid calls %d, plan calls %d", code, e.calls("paid"), e.calls("plan"))
	}
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 2)
	if len(rows) != 1 || len(rows[0].Attempts) != 0 || rows[0].Funding().Mode != "unsent" || rows[0].CostPending || rows[0].Microdollars == nil || *rows[0].Microdollars != 0 {
		t.Errorf("locally stopped request entered usage: %d rows", len(rows))
	}
}
