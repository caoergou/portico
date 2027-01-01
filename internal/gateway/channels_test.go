package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/provider"
)

func testChannel(url string) Channel {
	return Channel{ID: "east", Name: "East deployment", Protocol: "openai-chat", BaseURL: url + "/v1",
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_EAST", PublicModel: "team-code", UpstreamModel: "deployment-v1", Enabled: true}
}

func TestManagedChannelDistribution(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "test-upstream-only")
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-upstream-only" {
			t.Errorf("wrong upstream path, method or credential")
		}
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		fmt.Fprintf(w, `{"model":%q,"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`, body.Model)
	}))
	defer up.Close()
	e := setup(t)
	dbPath := filepath.Join(t.TempDir(), "tollarch.db")
	e.g.Cfg.Database = dbPath
	if err := e.g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	c := testChannel(up.URL)
	const admin = "/admin/api/channels"
	if code, _, _ := e.do("POST", admin, "kb", c); code != 403 {
		t.Fatalf("non-admin create: %d", code)
	}
	code, obj, raw := e.do("POST", admin, "ka", c)
	if code != 201 || obj["revision"] != 1.0 || strings.Contains(raw, "test-upstream-only") {
		t.Fatalf("create returned %d: %s", code, raw)
	}
	if code, _, raw := e.do("GET", admin, "ka", nil); code != 200 || !strings.Contains(raw, "TOLLARCH_CHANNEL_KEY_EAST") || strings.Contains(raw, "test-upstream-only") {
		t.Fatalf("list: %d %s", code, raw)
	}
	if code, _, raw := e.do("GET", "/v1/models", "kb", nil); code != 200 || !strings.Contains(raw, `"id": "team-code"`) {
		t.Fatalf("member catalog: %d %s", code, raw)
	}
	if _, _, raw := e.do("GET", "/v1/models", "kc", nil); strings.Contains(raw, "team-code") {
		t.Fatalf("unexpected restricted model: %s", raw)
	}
	if code, _, _ := e.do("POST", "/v1/chat/completions", "kc", hi(c.PublicModel)); code != 403 {
		t.Fatalf("restricted member: %d", code)
	}
	if code, _, raw := e.do("POST", "/v1/chat/completions", "kb", hi(c.PublicModel)); code != 200 || !strings.Contains(raw, c.UpstreamModel) {
		t.Fatalf("first call: %d %s", code, raw)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
	if len(rows) != 1 || rows[0].Plugin != "channel-east" || rows[0].Capability != "model:managed/team-code" {
		t.Fatalf("wrong ledger attribution: %+v", rows)
	}

	c.Revision, c.UpstreamModel = 1, "deployment-v2"
	if code, obj, raw := e.do("PUT", admin+"/east", "ka", c); code != 200 || obj["revision"] != 2.0 {
		t.Fatalf("switch model: %d %s", code, raw)
	}
	if code, _, _ := e.do("PUT", admin+"/east", "ka", c); code != 409 {
		t.Fatalf("stale revision accepted: %d", code)
	}

	// Start another gateway against the same state, independently of any
	// in-memory routes, and exercise the original alias with a member key.
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	g := New(e.g.Cfg, e.g.Plugins(), e.g.Ledger, catalog.New())
	if err := g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	if err := g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g.Handler())
	defer srv.Close()
	fresh := env{t: t, g: g, srv: srv}
	if code, _, raw := fresh.do("POST", "/v1/chat/completions", "kb", hi("team-code")); code != 200 || !strings.Contains(raw, "deployment-v2") {
		t.Fatalf("restored route: %d %s", code, raw)
	}
	c.Revision, c.Enabled = 2, false
	if code, _, raw := fresh.do("PUT", admin+"/east", "ka", c); code != 200 {
		t.Fatalf("disable: %d %s", code, raw)
	}
	if _, _, raw := fresh.do("GET", "/v1/models", "kb", nil); strings.Contains(raw, c.PublicModel) {
		t.Fatalf("disabled channel still listed: %s", raw)
	}
	if code, _, _ := fresh.do("POST", "/v1/chat/completions", "kb", hi(c.PublicModel)); code != 503 || hits.Load() != 2 {
		t.Fatalf("disabled route: %d, %d total upstream calls", code, hits.Load())
	}
	saved, err := os.ReadFile(dbPath)
	if err != nil || strings.Contains(string(saved), "test-upstream-only") {
		t.Fatal("channel state absent or contains plaintext credential")
	}
}

func TestChannelConfigurationBoundaries(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "")
	e := setup(t)
	c := testChannel("https://provider.example")
	if code, _, _ := e.do("POST", "/admin/api/channels", "ka", c); code != 400 {
		t.Fatalf("missing credential enabled: %d", code)
	}
	c.Enabled = false
	for label, change := range map[string]func(*Channel){
		"secret outside channel namespace": func(c *Channel) { c.CredentialEnv = "TOLLARCH_OIDC_CLIENT_SECRET" },
		"inline userinfo":                  func(c *Channel) { c.BaseURL = "https://user:secret@provider.example" },
		"credential in query":              func(c *Channel) { c.BaseURL += "?api_key=secret" },
		"static model":                     func(c *Channel) { c.PublicModel = "echo" },
		"unknown protocol":                 func(c *Channel) { c.Protocol = "other" },
	} {
		t.Run(label, func(t *testing.T) {
			bad := c
			change(&bad)
			if code, _, _ := e.do("POST", "/admin/api/channels", "ka", bad); code != 400 {
				t.Errorf("invalid channel was accepted: %d", code)
			}
		})
	}
	if code, _, _ := e.do("POST", "/admin/api/channels", "ka", c); code != 201 {
		t.Fatalf("disabled channel should permit staged secret setup: %d", code)
	}
	if code, _, _ := e.do("POST", "/admin/api/channels", "ka", c); code != 409 {
		t.Fatalf("duplicate channel ID: %d", code)
	}
	c.ID = "east2"
	if code, _, _ := e.do("POST", "/admin/api/channels", "ka", c); code != 201 {
		t.Fatalf("additional deployment for the public model: %d", code)
	}
	// A selfhost admin's integration key must not grant management access.
	e.g.Cfg.Profile = "selfhost"
	for _, method := range []string{"GET", "POST"} {
		if code, _, _ := e.do(method, "/admin/api/channels", "ka", c); code != 403 {
			t.Errorf("selfhost accepted admin personal key for %s: %d", method, code)
		}
	}
}

func TestManagedPoolPriorityAndVisibility(t *testing.T) {
	e := setup(t)
	const url = "https://supplier.example/v1"
	const primaryKey = "TOLLARCH_CHANNEL_KEY_MAIN"
	t.Setenv(primaryKey, "synthetic")
	primary := testChannel(url)
	primary.ID, primary.Priority, primary.CredentialEnv = "west", 10, primaryKey
	primary.Name = "West supplier"
	backup := primary
	backup.ID, backup.Priority, backup.CredentialEnv = "east", 0, ""
	backup.Name = "East supplier"
	for _, ch := range []Channel{backup, primary} {
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != 201 {
			t.Fatalf("create %s: %d %s", ch.ID, code, raw)
		}
	}
	member, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	checkOrder := func(prefs ProviderPrefs, want ...string) {
		t.Helper()
		rows, err := e.g.candidates(member, primary.PublicModel, prefs, "")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range rows {
			got = append(got, row.m.Provider())
			if row.id != "managed/"+primary.PublicModel || row.revision == 0 {
				t.Fatalf("candidate has wrong authorization or revision: %+v", row)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("candidate IDs = %v, want %v", got, want)
		}
	}
	checkOrder(ProviderPrefs{Order: []string{"east-supplier"}}, "west", "east")
	checkOrder(ProviderPrefs{Only: []string{"east-supplier"}}, "east")
	if err := e.g.LoadChannels(); err != nil {
		t.Fatalf("restore shared public model: %v", err)
	}
	checkOrder(ProviderPrefs{}, "west", "east")
	// A missing primary credential must not hide the authorized, working backup.
	t.Setenv(primaryKey, "")
	checkOrder(ProviderPrefs{}, "east")
	if code, _, raw := e.do("GET", "/v1/models", "kb", nil); code != 200 || strings.Count(raw, `"id": "team-code"`) != 1 {
		t.Fatalf("unexpected model catalog: %d %s", code, raw)
	}
	request := hi("managed/" + primary.PublicModel)
	request["provider"] = map[string]any{"only": []string{"east-supplier"}}
	if code, _, _ := e.do("POST", "/v1/chat/completions", "kc", request); code != 403 {
		t.Fatalf("caller without grant selected backup: %d", code)
	}
	// Raising backup priority to match the primary uses stable ID order.
	t.Setenv(primaryKey, "synthetic")
	backup.Revision, backup.Priority = 1, primary.Priority
	if code, _, raw := e.do("PUT", "/admin/api/channels/east", "ka", backup); code != 200 {
		t.Fatalf("edit backup: %d %s", code, raw)
	}
	checkOrder(ProviderPrefs{}, "east", "west")
	backup.Revision, backup.Enabled = 2, false
	if code, _, raw := e.do("PUT", "/admin/api/channels/east", "ka", backup); code != 200 {
		t.Fatalf("disable backup: %d %s", code, raw)
	}
	checkOrder(ProviderPrefs{}, "west")
}

func TestConcurrentChannelEditsAndRecovery(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{Database: filepath.Join(dir, "tollarch.db")}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(cfg.Database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	c := testChannel("https://provider.example")
	c.Enabled = false
	var err error
	if c, err = g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var winners atomic.Int32
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			next := c
			next.UpstreamModel = fmt.Sprintf("model-%d", i)
			if _, err := g.saveChannel(next, false); err == nil {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 || g.channels.snapshot()[0].Revision != 2 {
		t.Fatalf("stale writers won: %d", winners.Load())
	}
	latest := g.channels.snapshot()[0]
	if _, err := g.Access.SQLiteStore().DB().Exec(`INSERT INTO channel_feature_probes (deployment_id, probes_json) VALUES (?, '{corrupt')`, latest.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.LoadChannels(); err == nil || !reflect.DeepEqual(g.channels.snapshot()[0], latest) {
		t.Fatalf("corrupt reload changed live routes or passed: %v", err)
	}
	if _, err := g.Access.SQLiteStore().DB().Exec(`DELETE FROM channel_feature_probes WHERE deployment_id = ?`, latest.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := g.saveChannel(latest, false); err == nil || !reflect.DeepEqual(g.channels.snapshot()[0], latest) {
		t.Fatal("failed save published a route")
	}
}

func TestManagedChannelAuditBeforeSelectingUpstream(t *testing.T) {
	e := setup(t)
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()
	ch := testChannel(server.URL)
	ch.CredentialEnv = ""
	ch, err := e.g.saveChannel(ch, true)
	if err != nil {
		t.Fatal(err)
	}
	handler := e.requestHandler()
	check := func(path, key, model string, code int, user, status string) {
		t.Helper()
		before := len(mustLedgerRecent(t, e.g.Ledger, "", 20))
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}],"max_tokens":8}`, model)
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		e.g.Bus.Wait()
		id := w.Header().Get("X-Tollarch-Request-Id")
		if w.Code != code || w.Header().Get("X-Tollarch-Provider") != "" {
			t.Fatalf("%s: status %d, provider %q", path, w.Code, w.Header().Get("X-Tollarch-Provider"))
		}
		rows := mustLedgerRecent(t, e.g.Ledger, "", 20)
		if status == "" {
			if len(rows) != before || id == "" {
				t.Fatalf("want a request ID and no new ledger entry for unrecognized or unauthenticated request: %q (rows %d → %d)", id, before, len(rows))
			}
			return
		}
		if len(rows) != before+1 || id == "" {
			t.Fatalf("%s: missing ID or unexpected ledger count (before %d, after %d)", path, before, len(rows))
		}
		row := rows[0]
		if row.RequestID != id || row.Status != status || row.User != user || row.RequestedModel != model ||
			row.Capability != "model:managed/"+ch.PublicModel || row.Plugin != "" || row.UpstreamModel != "" || len(row.Dims) != 0 {
			t.Fatalf("%s: unexpected pre-routing audit row: %+v", path, row)
		}
	}
	paths := []string{"/v1/chat/completions", "/v1/messages"}
	for _, path := range paths {
		check(path, "", ch.PublicModel, 401, "", "")
		check(path, "kc", "made-up-model", 400, "", "")
		check(path, "kc", ch.PublicModel, 403, "carol", "denied")
	}
	ch.Enabled = false
	if _, err := e.g.saveChannel(ch, false); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		check(path, "kb", "managed/"+ch.PublicModel, 503, "bob", "error")
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("upstream received %d requests during pre-routing rejection", got)
	}
}

func TestLegacyPresetOriginMismatchRemainsRepairable(t *testing.T) {
	g := connectionTestGateway(t)
	old := testChannel("https://custom.example.invalid")
	old.CredentialEnv = "TOLLARCH_CHANNEL_KEY_OPENAI"
	old.Revision = 1
	if err := commitRoutingRepo(context.Background(), g.Access.SQLiteStore(), []Connection{singleConnection(old.ID, old.Revision, old)}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	rows := g.channels.snapshot()
	if len(rows) != 1 || rows[0].configured() || rows[0].configurationProblem() != "credential_origin_mismatch" {
		t.Fatalf("legacy configuration: %+v", rows)
	}
	if _, err := g.saveChannel(old, false); !errors.Is(err, provider.ErrCredentialOrigin) {
		t.Fatalf("resaved incompatible preset: %v", err)
	}
	old.CredentialEnv = "TOLLARCH_CHANNEL_KEY_PRIMARY"
	old.Enabled = false
	fixed, err := g.saveChannel(old, false)
	if err != nil || fixed.Revision != 2 {
		t.Fatalf("repair did not save: %+v %v", fixed, err)
	}
}
