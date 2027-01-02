package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/subscription"
)

func verifiedSubscriptions(t *testing.T) (*consentEnv, string) {
	t.Helper()
	e := newConsentEnv(t)
	dir := t.TempDir()
	t.Setenv("TOLLARCH_SUBSCRIPTION_DIR", dir)
	e.g.agreements = nil
	return e, dir
}

func editTestAgreement(t *testing.T, dir, binding string, edit func(*subscription.Agreement)) {
	t.Helper()
	path := filepath.Join(dir, binding+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a subscription.Agreement
	if err = json.Unmarshal(data, &a); err != nil {
		t.Fatal(err)
	}
	edit(&a)
	body, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
}

func studioCall(e *consentEnv, key, pin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"studio","messages":[{"role":"user","content":"test"}]}`))
	r.Header.Set("Authorization", "Bearer "+key)
	if pin != "" {
		r.Header.Set(sessionPinHeader, pin)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	return w
}

func TestSubscriptionPinFollowsIdentity(t *testing.T) {
	e, dir := verifiedSubscriptions(t)
	e.account("alpha", "subscription_quota", "studio", 10)
	e.mustEnable("alpha", nil)
	recordInstance(t, e, dir, "alpha", "s17")
	e.approve("alpha")
	w := studioCall(e, consentBob, "")
	pin := w.Header().Get(sessionPinHeader)
	if w.Code != 200 || !strings.HasPrefix(pin, sessionPinPrefix) {
		t.Fatalf("missing opaque pin on success (%d)", w.Code)
	}
	if got := studioCall(e, consentCarol, pin); got.Code != http.StatusBadRequest || e.calls("alpha") != 1 {
		t.Fatal("another caller reused a pin")
	}
	e.mustEnable("alpha", map[string]any{"api_key": "alpha-renewed"})
	binding := recordInstance(t, e, dir, "alpha", "s17")
	e.approve("alpha")
	if got := studioCall(e, consentBob, pin); got.Code != 200 || e.calls("alpha-renewed") != 1 {
		t.Fatalf("verified refresh lost the active session (%d)", got.Code)
	}
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := e.g.candidatesForVisibility(p, "studio", ProviderPrefs{}, pin, false)
	if err != nil || len(queued) != 1 {
		t.Fatalf("pinned candidates %d, err %v", len(queued), err)
	}
	e.revoke("alpha")
	editTestAgreement(t, dir, binding, func(a *subscription.Agreement) { a.Instance.Project = "other" })
	e.approve("alpha")
	if err := e.g.checkRoute(p, &queued[0], "studio"); err == nil {
		t.Error("queued pin followed a project change")
	}
	if got := studioCall(e, consentBob, pin); got.Code != http.StatusBadRequest || e.calls("alpha-renewed") != 1 {
		t.Fatalf("old pin reached replacement project (status %d)", got.Code)
	}
	if got := studioCall(e, consentBob, ""); got.Code != 200 {
		t.Fatal("replacement cannot serve a fresh request")
	}
}

func TestSubscriptionSharesAndAffinity(t *testing.T) {
	e, dir := verifiedSubscriptions(t)
	add := func(id, account string) {
		t.Helper()
		e.account(id, "subscription_quota", "studio", 10)
		e.mustEnable(id, nil)
		binding := recordInstance(t, e, dir, id, "s17")
		editTestAgreement(t, dir, binding, func(a *subscription.Agreement) { a.Instance.Account = account })
		e.approve(id)
	}
	add("alpha", "one")
	call := func(key, session, agent string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"studio","messages":[{"role":"user","content":"test"}]}`))
		r.Header.Set("Authorization", "Bearer "+key)
		if session != "" {
			r.Header.Set("X-Session-Id", session)
		}
		if agent != "" {
			r.Header.Set("X-Subagent-Id", agent)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	}
	key := func(user, agent string) string {
		p, err := e.g.Access.PrincipalFor(user)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("X-Session-Id", "first")
		if agent != "" {
			r.Header.Set("X-Subagent-Id", agent)
		}
		return e.g.extractRequestAffinity(p, "studio", r, nil, "").fingerprint
	}
	checkDecision := func(want string) {
		t.Helper()
		rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
		b, err := json.Marshal(rows[0].Funding())
		if err != nil || !strings.Contains(string(b), `"route_reason":"`+want+`"`) || strings.Contains(string(b), "first") {
			t.Errorf("expected recorded route reason %s, no session label, got %s", want, b)
		}
	}
	call(consentBob, "first", "")
	checkDecision("miss_new")
	store := e.g.AffinityStore()
	if store == nil {
		t.Fatal("missing affinity store")
	}
	initial, ok := store.Peek(key("bob", ""), "studio")
	if !ok || initial.DeploymentID == "" {
		t.Fatal("no affinity after the first turn")
	}
	add("bravo", "one")
	add("charlie", "two")
	call(consentBob, "first", "")
	checkDecision("reused")
	current, ok := store.Peek(key("bob", ""), "studio")
	if !ok || current.DeploymentID != initial.DeploymentID || e.calls("charlie") != 0 {
		t.Fatal("adding a subscription moved an active turn")
	}
	// All credentials on A are cooling briefly. B may answer a complete
	// turn, but that temporary choice should not move the conversation.
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	rs := e.g.router()
	rows := e.g.channels.snapshot()
	rs.mu.Lock()
	for _, ch := range rows {
		if ch.ConnectionID == "alpha" || ch.ConnectionID == "bravo" {
			rs.health[ch.ID] = &healthEntry{runtimeTag: e.g.channelRuntimeTag(ch), revision: ch.Revision, state: HealthCooldown, shortCooldown: true, cooldownUntil: now.Add(time.Second)}
		}
	}
	rs.mu.Unlock()
	call(consentBob, "first", "")
	checkDecision("released_cooldown")
	if e.calls("charlie") != 1 {
		t.Fatal("healthy account did not answer the overflow turn")
	}
	e.g.SetRouterClock(func() time.Time { return now.Add(2 * time.Second) })
	call(consentBob, "first", "")
	checkDecision("reused")
	if e.calls("charlie") != 1 {
		t.Fatal("temporary overflow moved the conversation off the recovered account")
	}
	for _, tc := range []struct{ api, user, agent string }{{consentCarol, "carol", ""}, {consentBob, "bob", "worker"}} {
		fp := key(tc.user, tc.agent)
		if _, ok := store.Peek(fp, "studio"); ok {
			t.Fatal("caller or subagent inherited another conversation")
		}
		call(tc.api, "first", tc.agent)
		if _, ok := store.Peek(fp, "studio"); !ok {
			t.Fatal("separate affinity was lost")
		}
	}
	before := e.calls("charlie")
	for range 6 {
		call(consentBob, "", "")
	}
	if got := e.calls("charlie") - before; got != 3 {
		t.Errorf("second account received %d/6. Extra credential gave its peer a larger weight", got)
	}
	e.revoke("alpha")
	call(consentBob, "first", "")
	after, ok := store.Peek(key("bob", ""), "studio")
	if !ok || initial.DeploymentID != after.DeploymentID {
		t.Fatal("rotating to another verified credential discarded account affinity")
	}
	e.revoke("bravo")
	before = e.calls("charlie")
	call(consentBob, "first", "")
	checkDecision("released_missing")
	if e.calls("charlie") != before+1 {
		t.Fatal("complete request did not release unavailable preference")
	}
	// A free route can also be the only healthy peer during a short
	// cooldown. Its deployment key must not replace an account preference.
	e.account("spare", "free_pool", "studio", 10)
	e.mustEnable("spare", nil)
	rows = e.g.channels.snapshot()
	rs.mu.Lock()
	for _, ch := range rows {
		if ch.ConnectionID == "charlie" {
			rs.health[ch.ID] = &healthEntry{runtimeTag: e.g.channelRuntimeTag(ch), revision: ch.Revision, state: HealthCooldown, shortCooldown: true, cooldownUntil: now.Add(3 * time.Second)}
		}
	}
	rs.mu.Unlock()
	call(consentBob, "first", "")
	if e.calls("spare") != 1 {
		t.Fatal("no complete overflow to the independent free account")
	}
	e.g.SetRouterClock(func() time.Time { return now.Add(4 * time.Second) })
	call(consentBob, "first", "")
	if e.calls("spare") != 1 {
		t.Fatal("overflow to a free account moved the conversation")
	}
}

func TestSubscriptionProtocolPreferenceRespectsAccount(t *testing.T) {
	format := func(id string, protocol modelAPI) candidate {
		m := &manifest.Manifest{}
		m.Upstream.Protocol = string(protocol)
		return candidate{m: m, planRoute: subscriptionRoute{account: id, history: id + string(protocol)}}
	}
	chatA, nativeA, nativeB := format("a", chatAPI), format("a", messagesAPI), format("b", messagesAPI)
	for _, tc := range []struct {
		batch []candidate
		want  candidate
	}{
		{[]candidate{chatA, nativeB}, chatA},
		{[]candidate{chatA, nativeA, nativeB}, nativeA},
	} {
		if got := preferNative(tc.batch, messagesAPI); got[0].m != tc.want.m {
			t.Fatal("format selection moved the chosen subscription or missed a native format within the account")
		}
	}
}
