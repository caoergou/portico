package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

// The settings page shows the status of the last answer, so an update answers
// with everything that reading the status does, also when it fails.
func TestCatalogSyncAnswersWithTheWholeStatus(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"openai":{"models":{"gpt-test":{"name":"Test"}}}}`)
	}))
	defer srv.Close()
	for _, on := range []bool{true, false} {
		e := setup(t)
		if !on {
			e.g.Cfg.CatalogURL = "off"
		}
		for path, want := range map[string]int{"/missing": http.StatusBadGateway, "/api.json": http.StatusOK} {
			code, answer, raw := e.do("POST", "/admin/api/catalog/sync", "ka", map[string]string{"url": srv.URL + path})
			if code == http.StatusBadGateway {
				answer, _ = answer["status"].(map[string]any)
			}
			_, read, _ := e.do("GET", "/admin/api/catalog", "ka", nil)
			if code != want || read["sync_enabled"] != on || !reflect.DeepEqual(answer, read) {
				t.Errorf("updates on %t, %s: %d %s\nwant the status %v", on, path, code, raw, read)
			}
		}
	}
}

func TestCatalogProxySyncPersistsAcrossRestart(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	var hits, viaProxy atomic.Int32
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.IsAbs() {
			viaProxy.Add(1)
		}
		_, _ = io.WriteString(w, `{"openai":{"models":{"gpt-test":{"name":"Test"}}}}`)
	})
	srv := httptest.NewServer(serve)
	defer srv.Close()
	const marker = "proxy-password-marker"
	t.Setenv("TOLLARCH_CHANNEL_PROXY_TESTCAT", strings.Replace(srv.URL, "://", "://tester:"+marker+"@", 1))
	db := filepath.Join(t.TempDir(), "tollarch.db")
	start := func() *env {
		e := setup(t)
		if err := e.g.Access.UseStore(db); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.g.Access.Close() })
		return e
	}
	e := start()
	check := func(method, profile, want string) {
		t.Helper()
		path := "/admin/api/catalog"
		var body any
		if method == "POST" {
			path += "/sync"
			m := map[string]string{"url": srv.URL + "/api.json"}
			if profile != "" {
				m["proxy"] = profile
			}
			body = m
		}
		code, got, raw := e.do(method, path, "ka", body)
		if code != 200 || got["proxy"] != want || strings.Contains(raw, marker) {
			t.Fatalf("%s with %q: status=%d profile=%v want %s", method, profile, code, got["proxy"], want)
		}
	}
	check("POST", "direct", "direct")
	check("POST", "direct", "direct")
	check("POST", "TESTCAT", "TESTCAT")
	check("GET", "", "TESTCAT")
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e = start()
	check("GET", "", "TESTCAT")
	// The periodic loader runs before any manual sync on a new process.
	if err := e.g.Catalog.Load(context.Background(), srv.URL+"/api.json"); err != nil {
		t.Fatal(err)
	}
	check("POST", "", "TESTCAT")
	if hits.Load() != 5 || viaProxy.Load() != 3 {
		t.Fatalf("hits=%d via proxy=%d", hits.Load(), viaProxy.Load())
	}
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "proxy.update", TargetID: "catalog_sync"})
	if err != nil || len(events) != 2 {
		t.Fatalf("want two real changes: %d %v", len(events), err)
	}
	wantChanges(t, events[1], access.AuditChange{Field: "proxy", From: "system", To: "direct"})
	wantChanges(t, events[0], access.AuditChange{Field: "proxy", From: "direct", To: "TESTCAT"})
	for _, ev := range events {
		if ev.TargetKind != "gateway" || strings.Contains(ev.Summary, marker) {
			t.Error("invalid catalog proxy audit")
		}
	}
	// Removing a named proxy must not silently send the request directly.
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOLLARCH_CHANNEL_PROXY_TESTCAT", "")
	e = start()
	check("GET", "", "TESTCAT")
	for _, profile := range []string{"TESTCAT", ""} {
		code, got, raw := e.do("POST", "/admin/api/catalog/sync", "ka", map[string]string{"proxy": profile, "url": srv.URL})
		failure, _ := got["error"].(map[string]any)
		if code != http.StatusBadRequest || failure["type"] != "catalog_proxy_unavailable" || strings.Contains(raw, marker) {
			t.Fatalf("unavailable proxy: status=%d error type=%v", code, failure["type"])
		}
	}
	check("GET", "", "TESTCAT")
	if hits.Load() != 5 {
		t.Fatal("unavailable proxy allowed an outbound request")
	}
	check("POST", "direct", "direct")
	check("GET", "", "direct")
	wantChanges(t, lastAudit(t, e, "proxy.update", "catalog_sync"), access.AuditChange{Field: "proxy", From: "TESTCAT", To: "direct"})
}

func TestCatalogProxyUpgradeFromWrittenKey(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	st := e.g.Access.SQLiteStore()
	_, err := st.DB().Exec(`INSERT INTO quota_settings(kind,target,revision,value) VALUES('gateway','catalog_sync',1,'{"proxy":"direct"}')`)
	if err != nil {
		t.Fatal(err)
	}
	if code, got, _ := e.do("GET", "/admin/api/catalog", "ka", nil); code != 200 || got["proxy"] != "direct" {
		t.Fatalf("saved proxy missing: %d %v", code, got["proxy"])
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"openai":{"models":{"gpt-test":{"name":"Test"}}}}`)
	}))
	defer srv.Close()
	if code, _, raw := e.do("POST", "/admin/api/catalog/sync", "ka", map[string]string{"proxy": "system", "url": srv.URL}); code != 200 {
		t.Fatalf("update: %d %s", code, raw)
	}
	var doc catalogSyncSettingDoc
	if rev, err := st.ReadSetting(context.Background(), "gateway", "catalog_sync", &doc); err != nil || rev != 2 || doc.Proxy != "system" {
		t.Fatalf("upgraded revision=%d proxy=%s err=%v", rev, doc.Proxy, err)
	}
	wantChanges(t, lastAudit(t, e, "proxy.update", "catalog_sync"), access.AuditChange{Field: "proxy", From: "direct", To: "system"})
}

func TestCatalogProxySaveFailureIsSpecificAndSafe(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	_, err := e.g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER reject_catalog_proxy BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT,'private-storage-marker'); END`)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("sync attempted after save failure") }))
	defer srv.Close()
	code, _, raw := e.do("POST", "/admin/api/catalog/sync", "ka", map[string]string{"proxy": "direct", "url": srv.URL})
	if code != 500 || !strings.Contains(raw, "catalog_proxy_save_failed") || !strings.Contains(raw, "catalog sync proxy") || strings.Contains(raw, "private-storage-marker") {
		t.Fatalf("unexpected save error: %d %s", code, raw)
	}
	if code, got, _ := e.do("GET", "/admin/api/catalog", "ka", nil); code != 200 || got["proxy"] != "system" {
		t.Fatal("unsaved choice became active")
	}
}
