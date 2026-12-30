package gateway

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/subscription"
)

// Only resolve routes. The organization contract and report are simulated,
// and no provider endpoint may be called, even for discovery.
func TestSubscriptionCapacityAtSelectionAndSend(t *testing.T) {
	e := newConsentEnv(t)
	dir := t.TempDir()
	t.Setenv("TOLLARCH_EXTENSION_DIR", dir)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	t.Setenv("TOLLARCH_EXTENSION_PUBLIC_KEY", base64.StdEncoding.EncodeToString(der))
	if err := os.Mkdir(filepath.Join(dir, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, value any) {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	payload := []byte(`{"schema":2,"id":"allowed","publisher":"Test","version":"1.0.0","entries":[{"id":"usage","kind":"provider","subtype":"subscription","contract":1,"name":"Allowance","vendor":"minimax","product":"m-plan","regions":["global"],"terms":"https://example.org/legal","reviewed":"2026-01-01","capabilities":{"usage.read":{"driver":"local-report-v1","source":"export"}}}]}`)
	write("allowed.tollarch.json", map[string]any{"payload": payload, "signature": ed25519.Sign(priv, payload)})
	path, cat, err := extensionDirectory()
	if err != nil || len(cat.Offers) != 1 {
		t.Fatalf("fixture catalog: %v", err)
	}
	ctx := t.Context()
	e.g.agreements = func(scope subscription.Scope, terms string) subscription.Agreement {
		a := simulatedAgreement(scope, terms)
		a.Instance.Allowances = []string{"weekly"}
		return a
	}
	for _, id := range []string{"one", "two"} {
		e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
			"id": id, "name": id, "base_url": "https://api.minimax.io/v1", "provider": "minimax-cn", "proxy": "direct", "api_key": "fixture", "billing_mode": "subscription_quota", "auto_sync": false, "default_groups": []string{},
			"deployments": []map[string]any{{"id": id + "-route", "name": "studio", "public_model": "studio", "protocol": "openai-chat", "upstream_model": "studio", "enabled": false}},
		}, 201)
		e.mustEnable(id, nil)
		e.approve(id)
	}
	repo := e.g.configRepo()
	rows, err := repo.ListChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	accounts := reportAccounts(rows)
	c, _ := e.g.findConnection("one")
	saved, err := e.g.subscriptionConsent(c.ID, c.subscriptionPlan())
	if err != nil {
		t.Fatal(err)
	}
	ref := saved.Attribution.Allowances[0]
	link := reportLink{ID: "team", Plugin: "allowed.usage", Source: "team", Resource: "capacity", Members: map[string]string{"one": reportAccountID(accounts["one"])}, Allowance: ref}
	setting := extensionSettings{Installed: map[string]installation{link.Plugin: pinned(cat.Offers[0])}, Links: []reportLink{link}}
	stamp, err := repo.ConfigRevisionWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = access.CommitReviewedSetting(ctx, repo, stamp, 0, setting, access.AuditEvent{Action: "extension.install", Actor: "admin", TargetKind: "gateway", TargetID: extensionSetting, RequestID: "fixture", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	candidates := func() []candidate {
		got, _ := e.g.candidatesForVisibility(principal, "studio", ProviderPrefs{}, "", false)
		return got
	}
	queued := candidates()
	if len(queued) != 2 {
		t.Fatal("missing optional chart removed a protected account")
	}
	checkAvailability := func(want bool) {
		t.Helper()
		available := e.g.routeAvailability(ctx, e.g.channels.snapshot())
		for _, c := range queued {
			if got := available(c.deploymentID, "studio"); got != want {
				t.Errorf("administrative availability of %s = %t, want %t", c.deploymentID, got, want)
			}
		}
	}
	now := time.Now().UTC()
	r := subscription.Report{Origin: "provider_api", Series: "series", Plugin: link.Plugin, Resource: link.Resource, State: "ok", Entitlement: "weekly", Allowance: ref, Overage: "unknown", Observed: now.Add(-time.Minute), ValidUntil: now.Add(time.Hour),
		Windows: []subscription.Window{{ID: "week", Kind: "fixed", Unit: "requests", Start: new(now.Add(-time.Hour)), End: new(now.Add(time.Hour)), Used: new(30.0), Total: new(30.0)}}}
	write("reports/team.usage.json", r)
	if len(candidates()) != 2 {
		t.Error("used an observation before the administrator accepted it")
	}
	checkAvailability(true)
	view := e.g.reportViews(ctx, setting, accounts, path, cat, false)
	if len(view) != 1 || view[0].Reference != ref || view[0].Usage.State != "ok" {
		t.Fatalf("missing fixture observation: %+v", view)
	}
	if got := len(candidates()); got != 0 {
		t.Errorf("%d consumers still selectable on an exhausted shared allowance", got)
	}
	checkAvailability(false)
	for i := range queued {
		if err := e.g.checkRoute(principal, &queued[i], "studio"); err == nil {
			t.Error("exhaustion ignored just before send")
		}
	}
	r.Observed = now
	r.Windows[0].Used = new(13.0)
	write("reports/team.usage.json", r)
	e.g.reportViews(ctx, setting, accounts, path, cat, false)
	if len(candidates()) != 2 {
		t.Error("fresh allowance did not restore eligible accounts")
	}
	checkAvailability(true)
}

func TestSubscriptionCapacityComparableWindows(t *testing.T) {
	makeChoice := func(id string, left float64, w subscription.Window) candidate {
		reader := &capacityReader{loaded: true, heads: map[string]subscription.Snapshot{"team": {
			State: "ok", Windows: []subscription.Balance{{Window: w, Remaining: new(left)}},
		}}}
		consent := access.SubscriptionConsent{Attribution: &subscription.Attribution{Allowances: []string{"team"}}}
		return candidate{deploymentID: id, planRoute: subscriptionRoute{capacity: reader.capacity(consent, "studio")}}
	}
	now := time.Now().UTC()
	day := subscription.Window{ID: "a", Kind: "fixed", Unit: "requests", Total: new(20.), Start: &now, End: new(now.Add(24 * time.Hour))}
	week := day
	week.End = new(now.Add(7 * 24 * time.Hour))
	duration := subscription.Window{ID: "b", Kind: "rolling", Unit: "requests", Total: new(20.), RollingSeconds: new(300)}
	longer := duration
	longer.RollingSeconds = new(600)
	for _, pair := range [][2]subscription.Window{{day, week}, {duration, longer}} {
		base, other := pair[0], pair[1]
		almost := makeChoice("a", 1, base)
		compare := func(peer subscription.Window, want string) {
			t.Helper()
			got := preferRequestRoom([]candidate{almost, makeChoice("b", 9, peer)})[0].deploymentID
			if got != want {
				t.Errorf("window %s, got %s want %s", base.Kind, got, want)
			}
		}
		compare(other, "a")
		compare(base, "b")
	}
}
