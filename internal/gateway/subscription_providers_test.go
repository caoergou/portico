package gateway

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/extension"
)

const providersPath = "/admin/api/subscription-providers"

func TestSubscriptionProviderInstallAndRefresh(t *testing.T) {
	dir := t.TempDir()
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	t.Setenv("PORTICO_EXTENSION_DIR", dir)
	t.Setenv("PORTICO_EXTENSION_PUBLIC_KEY", base64.StdEncoding.EncodeToString(der))
	if err := os.Mkdir(filepath.Join(dir, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	type object = map[string]any
	write := func(name string, value any) {
		b, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte(`{"schema":2,"id":"plan","publisher":"Test","version":"1.0.0","entries":[{"id":"usage","kind":"provider","subtype":"subscription","contract":1,"name":"Example","vendor":"minimax","product":"m-plan","regions":["global"],"aliases":["demo"],"terms":"https://example.org/legal","reviewed":"2026-12-01","capabilities":{"usage.read":{"driver":"local-report-v1","source":"export"}}}]}`)
	write("plan.portico.json", object{"payload": data, "signature": ed25519.Sign(priv, data)})
	const extensionsPath = "/admin/api/extensions"
	for _, providersPath := range []string{extensionsPath, providersPath} {
		for _, method := range []string{"GET", "PUT"} {
			if status, _, _ := e.do(method, providersPath, "", nil); status != 401 {
				t.Fatalf("anonymous %d", status)
			}
			if status, _, _ := e.doAdminCookie(method, providersPath, member, nil); status != 403 {
				t.Fatalf("member %d", status)
			}
			for _, token := range []string{"ka", "kb"} {
				if status, _, _ := e.do(method, providersPath, token, nil); status != 403 {
					t.Fatalf("key %d", status)
				}
			}
		}
	}
	read := func(providersPath string) object {
		code, out, raw := e.doAdminCookie("GET", providersPath, admin, nil)
		if code != 200 || strings.Contains(raw, "private-resource") {
			t.Fatalf("GET %d: %s", code, raw)
		}
		return out
	}
	get := func() object { return read(providersPath) }
	save := func(rev int, action string, values object, want int) {
		values["revision"] = rev
		values["action"] = action
		values["plugin"] = "plan.usage"
		if action == "install" || action == "enable" {
			values["origin"] = read(extensionsPath)["catalog"].(object)["offers"].([]any)[0].(object)["origin"]
		}
		path := providersPath
		switch action {
		case "install", "remove", "enable", "disable":
			path = extensionsPath
		}
		code, _, raw := e.doAdminCookie("PUT", path, admin, values)
		if code != want {
			t.Fatalf("%s %d want %d: %s", action, code, want, raw)
		}
	}
	if len(get()["providers"].([]any)) != 0 {
		t.Fatal("uninstalled packages appeared as providers")
	}
	digest := read(extensionsPath)["catalog"].(object)["offers"].([]any)[0].(object)["digest"]
	save(0, "install", object{"digest": digest}, 400)
	save(0, "install", object{"digest": "stale", "acknowledge_risk": true}, 400)
	save(0, "install", object{"digest": digest, "acknowledge_risk": true}, 200)
	save(0, "remove", object{"digest": digest}, 409)
	if len(get()["reports"].([]any)) != 0 {
		t.Fatal("install bound a source")
	}
	save(1, "connect", object{"source": "../outside"}, 400)
	now := time.Now().UTC()
	report := object{"state": "ok", "plugin": "plan.usage", "resource": "private-resource", "observed_at": now,
		"valid_until": now.Add(time.Hour), "overage": "unknown", "windows": []object{{"id": "short", "kind": "rolling", "unit": "credits", "used": 4, "total": 10}}}
	write("reports/team.usage.json", report)
	write("reports/duplicate.usage.json", report)
	t.Run("replace a key with a different subscription", func(t *testing.T) {
		path, catalog, err := extensionDirectory()
		if err != nil {
			t.Fatal(err)
		}
		state := extensionSettings{Installed: map[string]installation{"plan.usage": pinned(catalog.Offers[0])}}
		a := &access.ChannelRecord{ID: "studio", ProviderID: "minimax-cn", Name: "Studio", BaseURL: "https://api.minimax.io/v1", BillingMode: "subscription_quota", Revision: 1, CreatedAt: now, SecretUpdatedAt: &now}
		accounts := poolAccounts{"studio": a}
		var change reportLinkChange
		if err := json.Unmarshal([]byte(`{"action":"connect","source":"team","plugin":"plan.usage","accounts":[{"id":"studio","revision":1}]}`), &change); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ provider, base, mode string }{
			{"", "https://api.minimax.io/v1", "subscription_quota"},
			{"minimax-cn", "https://api.minimax.cn/v1", "subscription_quota"},
			{"minimax-cn", "https://api.minimax.io/v1", "paygo"},
			{"minimax-cn", "https://example.invalid/v1", "subscription_quota"},
		} {
			other := *a
			other.ProviderID, other.BaseURL, other.BillingMode = tc.provider, tc.base, tc.mode
			if err := change.apply(&state, catalog, path, poolAccounts{"studio": &other}, &access.AuditChanges{}); err == nil {
				t.Fatalf("accepted mismatched account %+v", tc)
			}
		}
		if err := change.apply(&state, catalog, path, accounts, &access.AuditChanges{}); err != nil {
			t.Fatal(err)
		}
		read := func() reportView { return e.g.reportViews(t.Context(), state, accounts, path, catalog, false)[0] }
		a.Name = "Marketing"
		a.Revision++
		if v := read(); len(v.AccountIDs) != 1 || v.AccountIDs[0] != "studio" {
			t.Fatal("lost the report on a rename")
		}
		updated := now.Add(time.Minute)
		a.SecretUpdatedAt = &updated
		if v := read(); len(v.AccountIDs) > 0 || v.Missing != 1 {
			t.Error("another credential inherited a report")
		}
	})
	save(1, "connect", object{"source": "team"}, 200)
	save(2, "connect", object{"source": "duplicate"}, 409)
	save(2, "remove", object{"digest": digest}, 409)
	current := func() object { return get()["reports"].([]any)[0].(object) }
	usage := func() object { return current()["usage"].(object) }
	id := current()["id"]
	if until, ok := usage()["valid_until"].(string); !ok || until != now.Add(time.Hour).Format(time.RFC3339Nano) {
		t.Error("missing report validity deadline")
	}
	if usage()["windows"].([]any)[0].(object)["remaining"] != float64(6) {
		t.Fatal("missing remaining credits")
	}
	save(2, "preload", object{"link": id}, 400)
	save(2, "preload", object{"link": id, "acknowledge_risk": true}, 200)
	e.g.preloadReports(context.Background())
	save(3, "disable", object{"digest": digest}, 200)
	if usage()["state"] != "paused" || len(get()["providers"].([]any)) != 0 {
		t.Fatal("disabled extension still offered")
	}
	save(4, "enable", object{"digest": digest}, 400)
	save(4, "enable", object{"digest": digest, "acknowledge_risk": true}, 200)
	if len(get()["providers"].([]any)) != 1 {
		t.Fatal("enabled extension not offered")
	}
	report["resource"] = "replaced"
	write("reports/team.usage.json", report)
	if usage()["state"] != "unavailable" {
		t.Fatal("accepted changed resource")
	}
	write("plan.portico.json", object{"payload": data, "signature": []byte("invalid")})
	if usage()["state"] != "paused" {
		t.Fatal("invalid plugin still active")
	}
	save(5, "pause", object{"link": id}, 200)
	save(6, "disconnect", object{"link": id}, 200)
	save(7, "remove", object{"digest": digest}, 200)
	if got := read(extensionsPath); got["revision"] != float64(8) || len(got["installed"].(object)) != 0 {
		t.Fatalf("after removal: %v", got)
	}
}

// A public demo has no operator-managed catalog. The two visible pages must
// be readable by the demo administrator, even on a host with a private feed.
func TestPublicDemoExtensionPages(t *testing.T) {
	t.Setenv("PORTICO_EXTENSION_DIR", t.TempDir())
	t.Setenv("PORTICO_EXTENSION_PUBLIC_KEY", "not-a-host-key")
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	e.g.PublicDemo = &PublicDemo{}
	h := e.g.Handler()
	request := func(method, path string, cookie *http.Cookie, want int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("%s %s got %d, want %d", method, path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	for _, path := range []string{"/admin/api/extensions", providersPath} {
		body := request("GET", path, admin, 200)
		var result map[string]json.RawMessage
		if err := json.Unmarshal(body, &result); err != nil {
			t.Fatal(err)
		}
		if path == providersPath {
			if string(result["reports"]) != "[]" || string(result["providers"]) != "[]" {
				t.Error("demo should not list private report sources")
			}
		} else {
			var catalog map[string]json.RawMessage
			if json.Unmarshal(result["catalog"], &catalog) != nil || string(catalog["configured"]) != "false" || string(catalog["offers"]) != "[]" || string(result["unavailable"]) != "false" || string(result["installed"]) != "{}" || result["managed"] == nil {
				t.Error("demo should show its managed inventory without a host catalog")
			}
		}
		request("GET", path, member, 403)
		if !strings.Contains(string(request("PUT", path, admin, 403)), demoUnavailable) {
			t.Error("public demo must reject all changes")
		}
	}
}

func TestProviderEntryIdentity(t *testing.T) {
	entry := extension.Entry{Kind: extension.ProviderKind, Subtype: extension.SubscriptionSubtype,
		Capabilities: map[string]extension.Capability{extension.UsageRead: {Driver: "local-report-v1", Source: "export"}}}
	first := extension.Offer{Entry: entry, ID: "vendor.daily", Package: "vendor", EntryID: "daily", Origin: "reviewed", Digest: "v1"}
	second := first
	second.ID, second.EntryID = "vendor.monthly", "monthly"
	c := extension.Catalog{Offers: []extension.Offer{first, second}}
	var state extensionSettings
	change := extensionChange{Action: "install", Plugin: first.ID, Digest: first.Digest, Origin: "other", Acknowledge: true}
	if err := change.apply(&state, c, &access.AuditChanges{}); err == nil {
		t.Fatal("silent signer change")
	}
	change.Origin = first.Origin
	if err := change.apply(&state, c, &access.AuditChanges{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.reader(c, second.ID); ok {
		t.Fatal("sibling installed implicitly")
	}
	change.Plugin = second.ID
	if err := change.apply(&state, c, &access.AuditChanges{}); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []func(*extension.Offer){
		func(o *extension.Offer) { o.Origin = "another signer" },
		func(o *extension.Offer) { o.Digest = "v2" },
		func(o *extension.Offer) { o.Kind = "model" },
		func(o *extension.Offer) { o.Subtype = "other" },
		func(o *extension.Offer) { o.Capabilities = nil },
	} {
		c.Offers[0] = first
		mutation(&c.Offers[0])
		if _, ok := state.reader(c, first.ID); ok {
			t.Error("unreviewed substitution")
		}
		if _, ok := state.reader(c, second.ID); !ok {
			t.Error("unrelated entry disabled")
		}
	}
	c.Offers[0] = first
	change.Action, change.Plugin = "disable", first.ID
	if err := change.apply(&state, c, &access.AuditChanges{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := state.reader(c, first.ID); ok {
		t.Error("rollback enabled a disabled plugin")
	}
}

// Directory admission governs new permissions. Losing the directory or an
// unsupported declaration must never strand a saved link or prevent cleanup.
func TestUnavailablePluginCleanup(t *testing.T) {
	const id = "unavailable"
	var catalog extension.Catalog
	state := extensionSettings{Installed: map[string]installation{id: {Digest: "old", Enabled: true}}, Links: []reportLink{{ID: "report", Plugin: id, Source: "team"}}}
	audit := &access.AuditChanges{}
	for _, action := range []string{"connect", "preload"} {
		change := reportLinkChange{Action: action, Link: "report", Plugin: id, Source: "team", Acknowledge: true}
		if err := change.apply(&state, catalog, "", nil, audit); err == nil {
			t.Errorf("unavailable plugin could %s", action)
		}
	}
	remove := extensionChange{Action: "remove", Plugin: id, Digest: "old"}
	if err := remove.apply(&state, catalog, audit); err == nil {
		t.Fatal("removed dependent plugin")
	}
	detach := reportLinkChange{Action: "disconnect", Plugin: id, Link: "report"}
	if err := detach.apply(&state, catalog, "", nil, audit); err != nil {
		t.Fatalf("cannot detach report: %v", err)
	}
	if err := remove.apply(&state, catalog, audit); err != nil || len(state.Installed) != 0 || len(state.Links) != 0 {
		t.Fatal("cannot clean up an unavailable installation")
	}
}
