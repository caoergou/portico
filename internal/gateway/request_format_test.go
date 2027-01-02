package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

// Exercise the preflight itself, then read the refusal back through SQLite and both portals.
func TestRequestFormatGuidance(t *testing.T) {
	e := limitsFixture(t)
	e.g.setVisibilityCache(e.g.visibilityStore(), false, 1)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer up.Close()
	add := func(id, name, protocol string, enabled bool) Channel {
		t.Helper()
		c, err := e.g.saveChannel(Channel{ID: id, Name: "Private provider " + id, PublicModel: name, Protocol: protocol, BaseURL: up.URL, UpstreamModel: "private-deployment-" + id, Enabled: enabled}, true)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	add("chat", "current", "openai-chat", true)
	add("again", "current", "openai-chat", true)
	add("responses", "current", "openai-responses", true)
	add("wrong", "also-translates", "openai-chat", true)
	add("off", "disabled", "anthropic", false)
	const request = `{"model":"current","max_tokens":22,"messages":[{"role":"user","content":"private-text"}],"tools":[{"name":"private-tool","strict":true,"input_schema":{"type":"object"}}]}`
	refuse := func(key, body string) string {
		t.Helper()
		w := limitsRequest(t, e, "POST", "/v1/messages", "", key, body, 400)
		if calls.Load() != 0 || !strings.Contains(w.Body.String(), "unsupported_request_format") {
			t.Fatalf("calls %d, refusal %s", calls.Load(), w.Body)
		}
		return w.Header().Get("X-Tollarch-Request-Id")
	}
	read := func(id, want string) {
		t.Helper()
		w := limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "")
		var result struct {
			Rows []struct {
				Cause  string `json:"cause"`
				Advice *struct {
					Client  string   `json:"client_protocol"`
					Native  []string `json:"native_protocols"`
					Omit    string   `json:"omit_field"`
					Model   string   `json:"managed_model"`
					Suggest string   `json:"suggested_model"`
				} `json:"format_guidance"`
			} `json:"rows"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Rows) != 1 || result.Rows[0].Cause != causeFormat {
			t.Fatalf("audit: %s", w.Body)
		}
		a := result.Rows[0].Advice
		if a == nil || a.Model != "current" || a.Client != "anthropic" || a.Omit != "tool.strict" || a.Suggest != want ||
			len(a.Native) != 2 || !slices.Contains(a.Native, "openai-chat") || !slices.Contains(a.Native, "openai-responses") {
			t.Errorf("guidance = %+v, want suggested model %q", a, want)
		}
		for _, private := range []string{"private-text", "private-tool", "private-deployment", "Private provider", "suggest_model", "skipped_channels"} {
			if strings.Contains(w.Body.String(), private) {
				t.Errorf("unexpected %s in audit", private)
			}
		}
	}
	id := refuse("kb", request)
	read(id, "")
	good := add("messages", "native", "anthropic", true)
	read(id, "native")
	for _, tc := range []struct{ path, user string }{{"/portal/api/usage", "bob"}, {"/admin/api/audit", "alice"}} {
		raw := limitsResponse(e, "GET", tc.path, tc.user, "", "").Body.String()
		if !strings.Contains(raw, id) || strings.Contains(raw, "format_guidance") || strings.Contains(raw, "private-") || strings.Contains(raw, "suggest_model") ||
			tc.user == "bob" && (!strings.Contains(raw, "unsupported_format") || strings.Contains(raw, "tool.strict") || strings.Contains(raw, "skipped_channels") || strings.Contains(raw, "Private provider")) {
			t.Errorf("unexpected %s fields: %s", tc.path, raw)
		}
	}
	scoped := func(allow ...string) (string, access.StoredKey) {
		t.Helper()
		key, meta, err := e.g.Access.CreateScopedKey(t.Context(), "bob", allow[len(allow)-1], access.ScopedKeyOptions{AllowedModels: allow})
		if err != nil {
			t.Fatal(err)
		}
		return refuse(key, request), meta
	}
	limited, _ := scoped("current")
	read(limited, "")
	active, key := scoped("current", "native")
	read(active, "native")
	// A malformed scope or expiry must not turn a historical key into
	// unrestricted access. Inspect the same SQLite-backed audit record.
	for _, tc := range []struct {
		expiry any
		scope  string
	}{
		{"broken", `["current","native"]`}, {"", `["native"]`},
		{nil, ""}, {nil, `[]`}, {nil, `["native",null]`},
		{nil, `[`}, {nil, `null`}, {nil, `["native",false]`},
		{nil, `["native",""]`}, {nil, `["native","model:"]`},
	} {
		if _, err := e.g.Access.SQLiteStore().DB().Exec("UPDATE api_keys SET expires_at=?, allowed_models_json=? WHERE id=?", tc.expiry, tc.scope, key.ID); err != nil {
			t.Fatal(err)
		}
		read(active, "")
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE api_keys SET allowed_models_json='["current","native"]' WHERE id=?`, key.ID); err != nil {
		t.Fatal(err)
	}
	read(active, "native")
	if ok, err := e.g.Access.RevokeKey("bob", key.ID); !ok || err != nil {
		t.Fatal(err)
	}
	read(active, "")
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 2)
	read(refuse("kb", strings.Replace(request, `"max_tokens"`, `"provider":{"allow_fallbacks":false},"max_tokens"`, 1)), "")
	// Only a grant to the person who sent the request counts. A granted
	// model can disappear again without changing the original format facts.
	grant := func(name string) {
		t.Helper()
		r, err := e.g.Access.RequestAccess("carol", "model:managed/"+name, "test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decideAccess(e, r.ID, true, "alice", "test"); err != nil {
			t.Fatal(err)
		}
	}
	grant("current")
	carol := refuse("kc", request)
	read(carol, "")
	grant("native")
	read(carol, "native")
	if _, _, err := e.g.Access.Offboard(t.Context(), "carol", access.AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	read(carol, "")
	wZDRRefuse := pinCall(e, "kb", "/v1/messages", request, map[string]string{RequireZDRHeader: "false"})
	if calls.Load() != 0 || wZDRRefuse.Code != http.StatusBadRequest || !strings.Contains(wZDRRefuse.Body.String(), "unsupported_request_format") {
		t.Fatalf("calls %d, refusal %d %s", calls.Load(), wZDRRefuse.Code, wZDRRefuse.Body)
	}
	read(wZDRRefuse.Header().Get("X-Tollarch-Request-Id"), "")
	e.g.router().finishAttempt(e.g, good.ConnectionID, good.ID, good.Revision, e.g.channelRuntimeTag(good), false, http.StatusTooManyRequests, nil, "60", false)
	read(id, "")
	if calls.Load() != 0 {
		t.Fatal("reading guidance contacted a provider")
	}
}

func TestRequestFormatUnknownFacts(t *testing.T) {
	e := limitsFixture(t)
	const id = "req-historical-conversion"
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now().UTC().Add(-time.Minute), RequestID: id, User: "bob", Capability: "model:managed/old", RequestedModel: "old", Status: "error", Client: "claude-code", Error: model.ErrRequestTranslation.Error() + ": cannot translate tool.unknown to OpenAI Responses"}); err != nil {
		t.Fatal(err)
	}
	raw := limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "").Body.String()
	if !strings.Contains(raw, "format_guidance") || strings.Contains(raw, "client_protocol") || strings.Contains(raw, "native_protocols") || strings.Contains(raw, "suggested_model") || strings.Contains(raw, "omit_field") {
		t.Fatal(raw)
	}
}

func TestRequestFormatRecordedKey(t *testing.T) {
	e := limitsFixture(t)
	create := func(options access.ScopedKeyOptions) string {
		t.Helper()
		_, k, err := e.g.Access.CreateScopedKey(t.Context(), "alice", "restricted", options)
		if err != nil {
			t.Fatal(err)
		}
		return k.ID
	}
	expired := time.Now().Add(-time.Hour)
	old := create(access.ScopedKeyOptions{ExpiresAt: &expired})
	key := create(access.ScopedKeyOptions{IPAllowlistCIDR: "192.0.2.1/32", AllowedModels: []string{"current"}})
	for _, tc := range []struct{ user, id, ip string }{
		{"alice", old, ""}, {"bob", key, "192.0.2.1"}, {"alice", key, ""}, {"alice", key, "192.0.2.2"},
	} {
		if p, err := e.g.Access.RecordedKeyPrincipal(tc.user, tc.id, tc.ip); err == nil || p != nil {
			t.Errorf("restored unavailable key for %s", tc.user)
		}
	}
	p, err := e.g.Access.RecordedKeyPrincipal("alice", key, "192.0.2.1")
	if err != nil || p.CanAdminister() || p.AllowsModel("other") || !p.AllowsModel("current") {
		t.Fatal("expected the scoped data-plane permissions only")
	}
	for _, k := range e.g.Access.ListKeys("alice") {
		if !k.LastUse.IsZero() {
			t.Error("inspection updated key usage")
		}
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec("UPDATE api_keys SET principal_kind='service' WHERE id=?", key); err != nil {
		t.Fatal(err)
	}
	if p, err := e.g.Access.RecordedKeyPrincipal("alice", key, "192.0.2.1"); err == nil || p != nil {
		t.Error("service credential was treated as a personal key")
	}
}

func TestRequestFormatResponsesRefusal(t *testing.T) {
	e := limitsFixture(t)
	_, calls := addPoolDeployment(t, e, "private-claude", messagesAPI, 20, poolReply(messagesAPI))
	w := limitsRequest(t, e, "POST", "/v1/responses", "", "kb",
		`{"model":"pool","input":"private-query","tools":[{"type":"web_search"}],"max_output_tokens":256,"store":false}`, 400)
	id := w.Header().Get("X-Tollarch-Request-Id")
	raw := limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "").Body.String()
	var result struct {
		Rows []struct {
			Cause  string          `json:"cause"`
			Advice *formatGuidance `json:"format_guidance"`
		} `json:"rows"`
	}
	if json.Unmarshal([]byte(raw), &result) != nil || len(result.Rows) != 1 || result.Rows[0].Cause != causeFormat {
		t.Fatal(raw)
	}
	a := result.Rows[0].Advice
	if a == nil || a.ClientProtocol != "openai-responses" || !slices.Equal(a.NativeProtocols, []string{"anthropic"}) || a.SuggestedModel != "" {
		t.Fatalf("missing safe preflight facts for hosted tool: %+v", a)
	}
	if calls.Load() != 0 || strings.Contains(raw, "private-") || strings.Contains(raw, "skipped_channels") {
		t.Fatal("preflight included provider identity, private input or an upstream attempt")
	}
}

func TestRequestFormatSharedPoolRequiresUsableNativePrice(t *testing.T) {
	e := limitsFixture(t)
	ch, calls := addPoolDeployment(t, e, "native", messagesAPI, 20, poolReply(messagesAPI))
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	row := &meter.Row{User: p.User, KeyID: p.KeyID}
	check := func(want string) {
		t.Helper()
		if got := e.g.nativeAlternative(t.Context(), row, "anthropic", "current"); got != want {
			t.Errorf("native suggestion = %q, want %q", got, want)
		}
	}
	check("pool")
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "",
		`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_daily_micros":5000000,"shared_pool_currency":"USD"}`, 200)
	check("")
	rejected := limitsResponse(e, "POST", "/v1/messages", "", "kb", poolMessages)
	if rejected.Code != 503 || !strings.Contains(rejected.Body.String(), "unpriced_model") {
		t.Fatalf("expected an unpriced refusal, got %d %s", rejected.Code, rejected.Body)
	}
	ch.RateCard = &pricing.RateCard{Currency: "CNY", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(1_000_000))}
	if _, err := e.g.saveChannel(ch, false); err != nil {
		t.Fatal(err)
	}
	check("")
	setRates(t, e, 0, `{"CNY":0.14}`, "USD")
	check("pool")
	if calls.Load() != 0 {
		t.Fatal("native route was called")
	}
}
