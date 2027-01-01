package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestPortalsUseRoutableModelProtocols(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "example")
	r := testChannel("https://deployment.example")
	r.ID, r.Protocol, r.CredentialEnv = "responses", "openai-responses", ""
	if _, err := e.g.saveChannel(r, true); err != nil {
		t.Fatal(err)
	}
	m := testChannel("https://messages.example")
	m.ID, m.Protocol, m.BaseURL = "messages", "anthropic", "https://messages.example"
	if _, err := e.g.saveChannel(m, true); err != nil {
		t.Fatal(err)
	}
	check := func(expected []any, claude bool) {
		t.Helper()
		code, me, body := e.do("GET", "/portal/api/me", "kb", nil)
		if code != 200 || strings.Contains(body, m.BaseURL) || strings.Contains(body, m.CredentialEnv) {
			t.Fatal("member discovery exposed upstream details or failed")
		}
		member := capByID(t, me, "model:managed/team-code")
		if !reflect.DeepEqual(member["client_protocols"], expected) || (member["claude_code"] == true) != claude {
			t.Errorf("member protocol view: %v", member)
		}
		_, admin, _ := e.do("GET", "/admin/api/channels", "ka", nil)
		route := admin["model_clients"].(map[string]any)["team-code"].(map[string]any)
		if !reflect.DeepEqual(route["protocols"], expected) || route["model"] != "team-code" {
			t.Errorf("admin offered different protocols: %v", route)
		}
	}
	check([]any{"anthropic", "openai-chat", "openai-responses", "gemini"}, true)
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "")
	check([]any{"openai-responses", "openai-chat", "anthropic", "gemini"}, false)
	_, admin, _ := e.do("GET", "/admin/api/channels", "ka", nil)
	state := admin["channel_status"].(map[string]any)["messages"].(map[string]any)
	if state["state"] != "missing_credential" || state["supports_balance"] != false {
		t.Errorf("missing administrator diagnostics: %v", state)
	}
	_, me, _ := e.do("GET", "/portal/api/me", "kb", nil)
	static := capByID(t, me, "model:mock/echo")
	if !reflect.DeepEqual(static["client_protocols"], []any{"openai-chat", "anthropic", "openai-responses", "gemini"}) || static["claude_code"] == true {
		t.Errorf("translated Messages must not advertise native Claude Code beta features: %v", static)
	}
}

func TestAdminModelFormatsUseOnlyRoutableProviders(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "example")
	for _, protocol := range []string{"openai-chat", "anthropic", "openai-responses", "gemini"} {
		c := testChannel("https://" + protocol + ".example")
		c.ID, c.Protocol, c.CredentialEnv = protocol, protocol, ""
		switch protocol {
		case "anthropic":
			c.BaseURL, c.CredentialEnv = "https://messages.example", "TOLLARCH_CHANNEL_KEY_EAST"
		case "openai-responses":
			c.Enabled = false
		case "gemini":
			c.BaseURL, c.Enabled = "https://gemini.example/v1beta", false
		}
		if _, err := e.g.saveChannel(c, true); err != nil {
			t.Fatal(err)
		}
	}
	check := func(native, converted []string, claude bool) {
		t.Helper()
		_, admin, _ := e.do("GET", "/admin/api/channels", "ka", nil)
		clients := admin["model_clients"].(map[string]any)["team-code"].(map[string]any)
		for field, want := range map[string][]string{"native_protocols": native, "converted_protocols": converted} {
			got, ok := clients[field].([]any)
			if !ok || len(got) != len(want) {
				t.Fatalf("%s: expected %v, got %v", field, want, clients)
			}
			for _, id := range want {
				if !slices.Contains(got, any(id)) {
					t.Errorf("%s missing %q: %v", field, id, clients)
				}
			}
		}
		if clients["claude_code"] != claude {
			t.Errorf("Claude Code verdict changed: %v", clients)
		}
	}
	check([]string{"openai-chat", "anthropic"}, []string{"openai-responses", "gemini"}, true)
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "")
	check([]string{"openai-chat"}, []string{"anthropic", "openai-responses", "gemini"}, false)
}

func TestMemberModelProfileFollowsAvailableRoutesAndAccess(t *testing.T) {
	e := setup(t)
	yes, no := true, false
	const upstream = "private-upstream-model"
	e.g.Catalog.SetModels("openrouter", catalog.Model{ID: upstream, Context: 32000, ToolCall: &yes, Reasoning: &no,
		Modalities: &catalog.Modalities{Input: []string{"text", "image"}}})
	c := testChannel("https://openrouter.ai")
	c.BaseURL, c.UpstreamModel, c.CredentialEnv = "https://openrouter.ai/api/v1", upstream, ""
	c.InputModalities = []string{"text"}
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	view := func(key string) map[string]any {
		t.Helper()
		code, me, body := e.do("GET", "/portal/api/me", key, nil)
		if code != 200 || strings.Contains(body, c.BaseURL) || strings.Contains(body, upstream) {
			t.Fatal("portal failed or exposed private route metadata")
		}
		return capByID(t, me, "model:managed/team-code")
	}
	want := map[string]any{"catalog_matched": true, "tool_call": true, "reasoning": false, "context": float64(32000),
		"catalog_inputs": []any{"text", "image"}, "allowed_inputs": []any{"text"}}
	if got := view("kb")["model_profile"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong single-route declarations: %v", got)
	}
	denied := view("kc")
	if denied["entitled"] != false || denied["model_profile"] != nil || denied["client_protocols"] != nil || denied["missing_secrets"] != nil {
		t.Fatalf("ungranted model contains a profile: %v", denied)
	}
	c.ID, c.BaseURL, c.Protocol, c.UpstreamModel = "private-backup", "https://relay.example/v1", "openai-responses", "other-private-model"
	backup, err := e.g.saveChannel(c, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := view("kb")["model_profile"]; !reflect.DeepEqual(got, map[string]any{"multiple_routes": true}) {
		t.Fatalf("one route supplied facts for the whole pool: %v", got)
	}
	backup.Enabled = false
	if _, err = e.g.saveChannel(backup, false); err != nil {
		t.Fatal(err)
	}
	if got := view("kb")["model_profile"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("disabled backup changed model profile: %v", got)
	}
}

func TestPortalWithoutConfiguredCapabilities(t *testing.T) {
	e := setup(t)
	e.g.SetPlugins(nil)
	for _, key := range []string{"ka", "kb"} {
		code, me, _ := e.do("GET", "/portal/api/me", key, nil)
		caps, ok := me["capabilities"].([]any)
		if code != 200 || !ok || len(caps) != 0 {
			t.Fatalf("empty portal: status %d, capabilities %v", code, me["capabilities"])
		}
	}
}

func TestAdminSeesOnlyPresetCredentialReadiness(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_CHANNEL_KEY_DEEPSEEK", "example-credential")
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "")
	t.Setenv("TOLLARCH_CHANNEL_KEY_PRIVATE", "private-value")
	code, data, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	flags, ok := data["preset_credentials"].(map[string]any)
	if code != 200 || !ok || flags["TOLLARCH_CHANNEL_KEY_DEEPSEEK"] != true || flags["TOLLARCH_CHANNEL_KEY_OPENAI"] != false {
		t.Fatal("expected boolean readiness for configured and missing preset credentials")
	}
	if _, found := flags["TOLLARCH_CHANNEL_KEY_PRIVATE"]; found || strings.Contains(raw, "example-credential") || strings.Contains(raw, "private-value") {
		t.Fatal("credential summary included a secret value or an unrelated environment name")
	}
	if code, _, _ := e.do("GET", "/admin/api/channels", "kb", nil); code != 403 {
		t.Fatalf("member could list administrator credentials: %d", code)
	}
}

func TestPortalSeparatesRelayFromModelAuthor(t *testing.T) {
	e := setup(t)
	const upstream = "anthropic/claude-sonnet-5-5"
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"catrelay":{"name":"Catalog Relay","api":"https://catalog-relay.example/v1","models":{%q:{"name":"Claude Sonnet","canonical_model_id":%q}}}}`, upstream, upstream)
	}))
	t.Cleanup(feed.Close)
	if err := e.g.Catalog.Load(context.Background(), feed.URL); err != nil {
		t.Fatal(err)
	}
	e.g.Catalog.SetModels("openrouter", catalog.Model{ID: upstream, CanonicalID: upstream, Name: "Claude Sonnet"})
	for i, test := range []struct {
		endpoint, supplier string
		metadata           bool
	}{
		{"https://openrouter.ai/api/v1", "openrouter", true},
		{"https://api.anthropic.com", "anthropic", false},
		{"https://catalog-relay.example/v1", "catrelay", true},
		{"https://operator.example/v1", "", false},
	} {
		channel := testChannel(test.endpoint)
		channel.BaseURL = test.endpoint
		channel.ID, channel.CredentialEnv, channel.UpstreamModel, channel.Enabled = fmt.Sprintf("destination-%d", i), "", upstream, false
		if _, err := e.g.saveChannel(channel, true); err != nil {
			t.Fatal(err)
		}
		code, data, _ := e.do("GET", "/admin/api/channels", "ka", nil)
		if code != 200 {
			t.Fatal(code)
		}
		status := data["channel_status"].(map[string]any)[channel.ID].(map[string]any)
		id, _ := status["supplier_id"].(string)
		m, matched := status["catalog_model"].(map[string]any)
		if id != test.supplier || matched != test.metadata || (matched && m["canonical_model_id"] != upstream) {
			t.Fatalf("%s: %v", test.endpoint, status)
		}

	}
}

func TestMemberFeatureCoverageUsesCurrentAuthorizedProtocolRoutes(t *testing.T) {
	e := setup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ResponseFormat struct {
				Schema struct {
					Schema struct {
						Properties struct{ Code struct{ Enum []string } }
					}
				} `json:"json_schema"`
			} `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		allowed := body.ResponseFormat.Schema.Schema.Properties.Code.Enum
		if len(allowed) != 1 {
			t.Errorf("expected a schema challenge")
			return
		}
		inner, _ := json.Marshal(map[string]string{"code": allowed[0]})
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, string(inner))
	}))
	defer upstream.Close()
	save := func(id, protocol string) Channel {
		c := testChannel(upstream.URL)
		c.ID, c.Protocol, c.CredentialEnv = id, protocol, ""
		saved, err := e.g.saveChannel(c, true)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	primary := save("private-primary", "openai-chat")
	backup := save("private-backup", "openai-chat")
	save("private-responses", "openai-responses")
	probe := func(c Channel, feature string) string {
		code, data, _ := e.do("POST", "/admin/api/channels/"+c.ID+"/feature-probes", "ka", map[string]any{"revision": c.Revision, "protocol": "openai-chat", "feature": feature})
		if code != 200 {
			t.Fatalf("probe %s: HTTP %d %v", feature, code, data)
		}
		result := data["result"].(map[string]any)
		if result["status"] != "passed" {
			t.Fatalf("expected passing evidence %v", result)
		}
		return result["request_ids"].([]any)[0].(string)
	}
	id := probe(primary, "structured_output")
	coverage := func(key string) map[string]any {
		t.Helper()
		code, me, raw := e.do("GET", "/portal/api/me", key, nil)
		if code != 200 || strings.Contains(raw, id) || strings.Contains(raw, primary.ID) || strings.Contains(raw, upstream.URL) {
			t.Fatal("member view exposed an administrative trace or deployment")
		}
		cap := capByID(t, me, "model:managed/team-code")
		if cap["model_profile"] == nil {
			return nil
		}
		profile := cap["model_profile"].(map[string]any)
		stats, _ := profile["verified_features"].(map[string]any)
		return stats
	}
	check := func(total, passed float64) {
		t.Helper()
		all := coverage("kb")
		if all["anthropic"] != nil || all["openai-responses"] != nil {
			t.Fatal("probe leaked across client protocols")
		}
		chat := all["openai-chat"].(map[string]any)
		feature := chat["structured_output"].(map[string]any)
		if feature["passed"] != passed || feature["total"] != total || feature["checked_at"] == nil || chat["tool_call"] != nil {
			t.Fatalf("invalid feature coverage %v", chat)
		}
	}
	check(3, 1)
	if coverage("kc") != nil {
		t.Fatal("unentitled member received probe evidence")
	}
	probe(backup, "structured_output")
	check(3, 2)
	primary.UpstreamModel = "private-new-version"
	if _, err := e.g.saveChannel(primary, false); err != nil {
		t.Fatal(err)
	}
	check(3, 1)
	backup.Enabled = false
	if _, err := e.g.saveChannel(backup, false); err != nil {
		t.Fatal(err)
	}
	if got := coverage("kb"); len(got) != 0 {
		t.Fatalf("stale or disabled proof was still visible: %v", got)
	}
}

func TestPortalModelsDirectoryAndRedaction(t *testing.T) {
	e := setup(t)
	yes, no := true, false
	const upstream = "secret-upstream-gpt"
	e.g.Catalog.SetModels("openrouter", catalog.Model{
		ID:               upstream,
		Name:             "Team Code Pro",
		CanonicalID:      "openai/gpt-5-mini",
		Family:           "gpt",
		Context:          128000,
		MaxOutput:        16384,
		Reasoning:        &yes,
		ToolCall:         &yes,
		StructuredOutput: &no,
		Modalities:       &catalog.Modalities{Input: []string{"text", "image"}, Output: []string{"text"}},
	})
	ch := testChannel("https://openrouter.ai")
	ch.ID = "ch-secret-east"
	ch.ConnectionID = "conn-secret-east"
	ch.BaseURL = "https://openrouter.ai/api/v1"
	ch.UpstreamModel = upstream
	ch.CredentialEnv = ""
	ch.Proxy = "direct"
	saved, err := e.g.saveChannel(ch, true)
	if err != nil {
		t.Fatal(err)
	}

	// Unauthenticated request is rejected.
	code, _, _ := e.do("GET", "/portal/api/models", "", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated /portal/api/models, got %d", code)
	}

	// Entitled member sees enriched catalog metadata, Cache-Control: no-store, and strict INV-11 redaction.
	authReq := httptest.NewRequest(http.MethodGet, "/portal/api/models", nil)
	authReq.Header.Set("Authorization", "Bearer kb")
	authRec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(authRec, authReq)
	if authRec.Code != http.StatusOK || authRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected 200 with Cache-Control: no-store, got %d cc=%q", authRec.Code, authRec.Header().Get("Cache-Control"))
	}
	code, resp, raw := e.do("GET", "/portal/api/models", "kb", nil)
	if code != http.StatusOK {
		t.Fatalf("expected 200 for /portal/api/models, got %d: %s", code, raw)
	}
	for _, forbidden := range []string{
		ch.BaseURL, ch.ID, ch.ConnectionID, ch.Proxy, upstream,
		"base_url", "channel_id", "connection_id", "upstream_model", "input_per_mtok", "output_per_mtok", "rate_card",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("INV-11 violation: /portal/api/models leaked %q in %s", forbidden, raw)
		}
	}
	if resp["soft_budget"] == nil {
		t.Fatalf("expected soft_budget summary in /portal/api/models: %s", raw)
	}

	models, ok := resp["models"].([]any)
	if !ok || len(models) == 0 {
		t.Fatalf("expected models array, got %v", resp["models"])
	}
	var managedCard map[string]any
	for _, item := range models {
		m := item.(map[string]any)
		if m["id"] == "team-code" {
			managedCard = m
			break
		}
	}
	if managedCard == nil {
		t.Fatalf("expected team-code in kb models: %v", models)
	}
	if managedCard["name"] != "Team Code Pro" ||
		managedCard["canonical_model_id"] != "openai/gpt-5-mini" ||
		managedCard["family"] != "gpt" ||
		managedCard["context"] != float64(128000) ||
		managedCard["max_output"] != float64(16384) ||
		managedCard["reasoning"] != true ||
		managedCard["tool_call"] != true ||
		managedCard["structured_output"] != false ||
		managedCard["availability"] != "ready" {
		t.Fatalf("unexpected enriched portal model card: %v", managedCard)
	}

	// Unentitled member (kc) must NOT see managed/team-code.
	_, kcResp, _ := e.do("GET", "/portal/api/models", "kc", nil)
	for _, item := range kcResp["models"].([]any) {
		if item.(map[string]any)["id"] == "team-code" {
			t.Fatalf("unentitled user kc saw team-code")
		}
	}

	// Simulate cooldown in RouterHealth and verify availability transitions to cooldown + cooldown_until.
	now := time.Now().UTC()
	rs := e.g.router()
	rs.mu.Lock()
	rs.now = func() time.Time { return now }
	rs.mu.Unlock()
	rs.finishAttempt(e.g, saved.ConnectionID, saved.ID, saved.Revision, e.g.channelRuntimeTag(saved), false, http.StatusTooManyRequests, nil, "30", false)
	_, coolResp, _ := e.do("GET", "/portal/api/models", "kb", nil)
	var coolCard map[string]any
	for _, item := range coolResp["models"].([]any) {
		m := item.(map[string]any)
		if m["id"] == "team-code" {
			coolCard = m
			break
		}
	}
	if coolCard == nil || coolCard["availability"] != "cooldown" || coolCard["cooldown_until"] == nil {
		t.Fatalf("expected cooldown status with cooldown_until, got %v", coolCard)
	}
}

func TestPortalModelPricesFollowManagedPriority(t *testing.T) {
	e := setup(t)
	const primaryKey, standbyKey = "TOLLARCH_CHANNEL_KEY_TEST_PRIMARY", "TOLLARCH_CHANNEL_KEY_TEST_STANDBY"
	t.Setenv(primaryKey, "example")
	t.Setenv(standbyKey, "example")
	int64Ptr := func(n int64) *int64 { return &n }
	catInput, catOutput, catCache := 7.0, 8.0, 0.25
	e.g.Catalog.SetModels("openrouter", catalog.Model{
		ID: "first-upstream", ModelPrice: catalog.ModelPrice{Input: &catInput, Output: &catOutput},
	}, catalog.Model{
		ID: "second-upstream", ModelPrice: catalog.ModelPrice{Input: &catInput, Output: &catOutput, Cache: &catCache},
	})
	save := func(t *testing.T, ch Channel, create bool) Channel {
		t.Helper()
		saved, err := e.g.saveChannel(ch, create)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	first := testChannel("https://openrouter.ai/api")
	first.Priority, first.UpstreamModel, first.CredentialEnv = 20, "first-upstream", primaryKey
	first.RateCard = &pricing.RateCard{
		Currency: "usd", InputMicrodollarsPer1M: int64Ptr(1_500_000), OutputMicrodollarsPer1M: int64Ptr(4_000_000),
		CacheReadMicrodollarsPer1M: int64Ptr(0), CacheWriteMicrodollarsPer1M: int64Ptr(2_250_000),
	}
	save(t, first, true)
	second := testChannel("https://openrouter.ai/api")
	second.ID, second.Priority, second.UpstreamModel, second.CredentialEnv = "west", 10, "second-upstream", standbyKey
	second = save(t, second, true)

	models := func(t *testing.T, key string) map[string]any {
		t.Helper()
		return portalPriceTestCard(t, e, key, "team-code")
	}
	primary := map[string]any{
		"currency": "USD", "input": 1.5, "output": 4.0, "cache_read": 0.0, "cache_write": 2.25,
	}
	backup := map[string]any{
		"currency": "USD", "input": 7.0, "output": 8.0, "cache_read": 0.25, "cache_write": nil,
	}
	t.Run("rate card and exact allowlist", func(t *testing.T) {
		want := map[string]any{
			"id": "team-code", "name": "team-code", "model_type": "chat", "availability": "ready",
			"client_protocols": []any{"openai-chat", "anthropic", "openai-responses", "gemini"}, "price": primary,
		}
		if got := models(t, "kb"); !reflect.DeepEqual(got, want) {
			t.Fatalf("managed card = %#v, want %#v", got, want)
		}
	})
	t.Run("member without grant", func(t *testing.T) {
		if got := models(t, "kc"); got != nil {
			t.Fatalf("unentitled member saw managed card: %v", got)
		}
	})
	t.Run("missing credentials", func(t *testing.T) {
		t.Setenv(primaryKey, "")
		if got := models(t, "kb")["price"]; !reflect.DeepEqual(got, backup) {
			t.Errorf("price with unconfigured primary = %#v, want %#v", got, backup)
		}
		t.Setenv(standbyKey, "")
		if got, exists := models(t, "kb")["price"]; !exists || got != nil {
			t.Fatalf("no configured route must return null price, got %#v (present: %v)", got, exists)
		}
	})
	t.Run("priority change selects catalog price with missing cache write", func(t *testing.T) {
		second.Priority = 30
		second = save(t, second, false)
		if got := models(t, "kb")["price"]; !reflect.DeepEqual(got, backup) {
			t.Fatalf("price after priority change = %#v, want %#v", got, backup)
		}
	})
	t.Run("disabled higher priority", func(t *testing.T) {
		second.Priority, second.Enabled = 30, false
		save(t, second, false)
		if got := models(t, "kb")["price"]; !reflect.DeepEqual(got, primary) {
			t.Fatalf("enabled route price = %#v, want %#v", got, primary)
		}
	})
	t.Run("unpriced primary does not inherit standby price", func(t *testing.T) {
		unpriced := testChannel("https://no-rates.example")
		unpriced.ID, unpriced.Priority, unpriced.CredentialEnv = "north", first.Priority+1, ""
		save(t, unpriced, true)
		if got, exists := models(t, "kb")["price"]; !exists || got != nil {
			t.Fatalf("unpriced primary must return null price, got %#v (present: %v)", got, exists)
		}
	})
}

func TestPortalModelPricesFromStaticManifest(t *testing.T) {
	e := setup(t)
	card := portalPriceTestCard(t, e, "kb", "mock/echo")
	want := map[string]any{
		"currency": "USD", "input": 1.0, "output": 2.0, "cache_read": nil, "cache_write": nil,
	}
	if got := card["price"]; !reflect.DeepEqual(got, want) {
		t.Errorf("static manifest price = %#v, want %#v", got, want)
	}
	base := e.g.plugin("model-mock")
	freeInput, output := 0.0, 2.0
	for _, tc := range []struct {
		name          string
		input, output *float64
	}{
		{name: "missing input", output: &output},
		{name: "missing output", input: &freeInput},
	} {
		t.Run(tc.name, func(t *testing.T) {
			partial := *base
			partial.Meter = []manifest.MeterDim{
				{Dim: "tokens", Price: manifest.Price{Currency: "CNY", InputPerMTok: tc.input, OutputPerMTok: tc.output}},
			}
			e.g.SetPlugins([]*manifest.Manifest{&partial})
			card := portalPriceTestCard(t, e, "kb", "mock/echo")
			if got, exists := card["price"]; !exists || got != nil {
				t.Fatalf("partial static rates must return null price, got %#v (present: %v)", got, exists)
			}
		})
	}
}

func portalPriceTestCard(t *testing.T, e *env, key, id string) map[string]any {
	t.Helper()
	code, doc, raw := e.do(http.MethodGet, "/portal/api/models", key, nil)
	models, ok := doc["models"].([]any)
	if code != http.StatusOK || !ok {
		t.Fatalf("GET /portal/api/models = %d, %s", code, raw)
	}
	for _, item := range models {
		card := item.(map[string]any)
		if card["id"] == id {
			return card
		}
	}
	return nil
}

// The portal displays only the gateway's reply field. Exercise extraction at
// that boundary, including provider fields that must never enter the reply.
func TestExtractTryReplyText(t *testing.T) {
	for _, tc := range []struct {
		protocol string
		raw      string
		want     string
	}{
		{"openai-responses", `{"output":[
			{"type":"reasoning","content":[{"type":"reasoning_text","text":"internal reasoning"}]},
			{"type":"function_call","arguments":"{\"text\":\"tool input\"}"},
			{"type":"message","role":"user","content":[
				{"type":"input_text","text":"original input"},{"type":"output_text","text":"echo"}
			]},
			{"type":"reasoning","role":"assistant","content":[{"type":"output_text","text":"private"}]},
			{"type":"message","role":"assistant","content":[
				{"type":"reasoning_text","text":"unpublished"},
				{"type":"output_text","text":"Ready."},
				{"type":"refusal","refusal":" Unable to proceed.","text":"private"}
			]}
		]}`, "Ready. Unable to proceed."},
		{"anthropic", `{"content":[
			{"type":"thinking","thinking":"internal reasoning","text":"private extension field"},
			{"type":"tool_use","input":{"text":"tool argument"}},
			{"type":"text","text":"Ready."}
		]}`, "Ready."},
		{"openai-chat", `{"choices":[
			{"message":{"role":"assistant","content":"Ready.","reasoning_content":"unpublished"}},
			{"message":{"role":"assistant","content":"another choice"}}
		]}`, "Ready."},
		{"gemini", `{"candidates":[
			{"content":{"parts":[
				{"text":"unpublished","thought":true},{"text":"Hello "},
				{"functionCall":{"args":{"text":"tool argument"}}},{"text":"world"}
			]}},
			{"content":{"parts":[{"text":"another candidate"}]}}
		]}`, "Hello world"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			if got := extractTryReplyText(tc.protocol, []byte(tc.raw)); got != tc.want {
				t.Errorf("reply = %q, want %q", got, tc.want)
			}
			for _, invalid := range []string{"{}", tc.raw + "trailing data"} {
				if got := extractTryReplyText(tc.protocol, []byte(invalid)); got != "" {
					t.Errorf("invalid response produced reply %q", got)
				}
			}
		})
	}
}

func TestPortalTryEndpoint(t *testing.T) {
	e := setup(t)

	// Happy path against mock/echo.
	code, resp, raw := e.do("POST", "/portal/api/try", "kb", map[string]any{
		"model":    "mock/echo",
		"protocol": "openai-chat",
		"prompt":   "hello portal",
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200 from /portal/api/try, got %d: %s", code, raw)
	}
	if resp["ok"] != true || resp["model"] != "mock/echo" || resp["protocol"] != "openai-chat" || resp["request_id"] == "" {
		t.Fatalf("unexpected /portal/api/try response: %v", resp)
	}
	if reply, _ := resp["reply"].(string); !strings.Contains(reply, "hello portal") {
		t.Fatalf("expected mock echo reply, got %q", reply)
	}

	// Missing model returns 400 with request_id.
	req := httptest.NewRequest(http.MethodPost, "/portal/api/try", strings.NewReader(`{"prompt":"hi"}`))
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 400 + X-Tollarch-Request-Id, got %d", rec.Code)
	}

	// Oversized prompt (>4096 bytes) returns 400 with X-Tollarch-Request-Id.
	bigPayload := fmt.Sprintf(`{"model":"mock/echo","prompt":%q}`, strings.Repeat("a", 4097))
	bigReq := httptest.NewRequest(http.MethodPost, "/portal/api/try", strings.NewReader(bigPayload))
	bigReq.Header.Set("Authorization", "Bearer kb")
	bigReq.Header.Set("Content-Type", "application/json")
	bigRec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusBadRequest || bigRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 400 + X-Tollarch-Request-Id for oversized prompt, got %d: %s", bigRec.Code, bigRec.Body.String())
	}

	// Unentitled model returns 403 redacted error.
	ch := testChannel("https://upstream.example")
	ch.CredentialEnv = ""
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	code, errResp, errRaw := e.do("POST", "/portal/api/try", "kc", map[string]any{
		"model": "managed/team-code",
	})
	if code != http.StatusForbidden || errResp["ok"] != false || strings.Contains(errRaw, ch.BaseURL) {
		t.Fatalf("expected 403 redacted error, got %d: %s", code, errRaw)
	}
}

type failAfterRead struct {
	data []byte
	err  error
	sent bool
}

func (r *failAfterRead) Read(p []byte) (int, error) {
	if !r.sent {
		n := copy(p, r.data)
		r.data = r.data[n:]
		if len(r.data) == 0 {
			r.sent = true
		}
		return n, nil
	}
	return 0, r.err
}

func TestPortalTryBodyTooLarge(t *testing.T) {
	t.Run("normal mode", func(t *testing.T) {
		e := setup(t)
		_, hits := addPoolDeployment(t, e, "sample", chatAPI, 10, poolReply(chatAPI))
		h := e.requestHandler()
		const limit = 64 << 10
		const valid = `{"model":"pool","prompt":"hello"}`
		large := valid + strings.Repeat(" ", limit+1-len(valid))

		for _, tc := range []struct {
			name, body, lang, want string
			stream                 bool
			status                 int
		}{
			{"valid oversized en", `{"model":"pool","prompt":"` + strings.Repeat("x", limit) + `"}`, "en", "Shorten", false, http.StatusRequestEntityTooLarge},
			{"valid oversized chunked zh-CN", large, "zh-CN", "缩短输入", true, http.StatusRequestEntityTooLarge},
			{"invalid oversized", strings.Repeat("z", limit+1), "en", "Shorten", false, http.StatusRequestEntityTooLarge},
			{"invalid oversized chunked", strings.Repeat("z", limit+1), "en", "Shorten", true, http.StatusRequestEntityTooLarge},
			{"invalid at limit", strings.Repeat("z", limit), "en", "invalid request body", false, http.StatusBadRequest},
			{"invalid at limit chunked", strings.Repeat("z", limit), "en", "invalid request body", true, http.StatusBadRequest},
			{"valid at limit", "{}" + strings.Repeat(" ", limit-2), "en", "model is required", false, http.StatusBadRequest},
			{"invalid short JSON", "{", "en", "invalid request body", false, http.StatusBadRequest},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPost, "/portal/api/try", strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer kb")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Accept-Language", tc.lang)
				if tc.stream {
					r.ContentLength = -1
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)

				if tc.status == http.StatusRequestEntityTooLarge {
					errObj := readActionable(t, w, tc.status, "request_too_large")
					if errObj["type"] != "request_too_large" {
						t.Fatalf("error.type = %v, want request_too_large", errObj["type"])
					}
					if !slices.Contains(w.Header().Values("Vary"), "Accept-Language") {
						t.Fatalf("expected Vary: Accept-Language, got %v", w.Header().Values("Vary"))
					}
					if w.Header().Get(retryHeader) != "false" {
						t.Fatalf("expected %s: false, got %v", retryHeader, w.Header())
					}
				}
				var result struct {
					OK *bool `json:"ok"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.OK == nil || *result.OK ||
					w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" ||
					w.Header().Get("X-Tollarch-Request-Id") == "" || !strings.Contains(w.Body.String(), tc.want) {
					t.Fatalf("status=%d header=%v body=%s", w.Code, w.Header(), w.Body)
				}
			})
		}

		for _, tc := range []struct {
			name string
			data string
			err  error
		}{
			{"unexpected EOF mid-JSON", `{"model":"pool","prompt":"hi`, io.ErrUnexpectedEOF},
			{"deadline exceeded after invalid JSON", "{", os.ErrDeadlineExceeded},
		} {
			t.Run("upload failure/"+tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPost, "/portal/api/try", &failAfterRead{data: []byte(tc.data), err: tc.err})
				r.Header.Set("Authorization", "Bearer kb")
				r.Header.Set("Content-Type", "application/json")
				r.ContentLength = -1
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)

				reqID := w.Header().Get("X-Tollarch-Request-Id")
				var resp struct {
					OK    *bool             `json:"ok"`
					ID    string            `json:"request_id"`
					Error map[string]string `json:"error"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || resp.OK == nil || *resp.OK ||
					w.Code != http.StatusRequestTimeout || reqID == "" || resp.ID != reqID || resp.Error["type"] != "upload_incomplete" {
					t.Fatalf("expected 408 upload_incomplete with request ID, got %d %v %s", w.Code, w.Header(), w.Body)
				}
				e.g.Bus.Wait()
				rows, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: reqID})
				if err != nil || len(rows) != 1 || rows[0].Status != "error" {
					t.Fatalf("expected 1 recorded upload error row for %s, got %+v err=%v", reqID, rows, err)
				}
			})
		}
		if hits.Load() != 0 {
			t.Fatalf("upstream received %d trials", hits.Load())
		}
	})

	t.Run("public demo mode keeps 256 KiB limit", func(t *testing.T) {
		e := setup(t)
		_, hits := addPoolDeployment(t, e, "sample", chatAPI, 10, poolReply(chatAPI))
		statsSession(t, e)
		e.g.PublicDemo = &PublicDemo{}
		h := e.g.Handler()
		login := httptest.NewRecorder()
		setSession(e.g, login, "bob", time.Hour)
		cookie := login.Result().Cookies()[0]

		const demoLimit = 256 << 10
		for _, tc := range []struct {
			name, body string
			stream     bool
			status     int
		}{
			{"100 KiB invalid declared", strings.Repeat("z", 100<<10), false, http.StatusBadRequest},
			{"100 KiB invalid chunked", strings.Repeat("z", 100<<10), true, http.StatusBadRequest},
			{"over 256 KiB invalid declared", strings.Repeat("z", demoLimit+1), false, http.StatusRequestEntityTooLarge},
			{"over 256 KiB invalid chunked", strings.Repeat("z", demoLimit+1), true, http.StatusRequestEntityTooLarge},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := httptest.NewRequest(http.MethodPost, "/portal/api/try", strings.NewReader(tc.body))
				r.Header.Set("Origin", e.g.Cfg.PublicURL)
				r.Header.Set("Content-Type", "application/json")
				r.AddCookie(cookie)
				if tc.stream {
					r.ContentLength = -1
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != tc.status {
					t.Fatalf("got %d, want %d: %s", w.Code, tc.status, w.Body)
				}
				if tc.status == http.StatusRequestEntityTooLarge {
					readActionable(t, w, tc.status, "request_too_large")
				}
			})
		}
		if hits.Load() != 0 {
			t.Fatalf("upstream received %d trials", hits.Load())
		}
	})
}

func TestOpenStandardRoutesMountedInHandler(t *testing.T) {
	e := setup(t)
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://tollarch.test"})
	if err != nil {
		t.Fatal(err)
	}
	e.g.Auth = mgr
	h := e.g.Handler()

	// 1. /.well-known/agent-skills/index.json rejects anonymous & OIDC cookie, allows Bearer key, supports HEAD.
	anonReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	anonRec := httptest.NewRecorder()
	h.ServeHTTP(anonRec, anonReq)
	if anonRec.Code != http.StatusUnauthorized || !strings.Contains(anonRec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("expected 401 no-store for anonymous well-known skills, got %d (%q)", anonRec.Code, anonRec.Header().Get("Cache-Control"))
	}

	keyReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent-skills/index.json", nil)
	keyReq.Header.Set("Authorization", "Bearer ka")
	keyRec := httptest.NewRecorder()
	h.ServeHTTP(keyRec, keyReq)
	if keyRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for GET /.well-known/agent-skills/index.json, got %d: %s", keyRec.Code, keyRec.Body.String())
	}
	var idx struct {
		Skills []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
			URL    string `json:"url"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(keyRec.Body.Bytes(), &idx); err != nil || len(idx.Skills) == 0 || !strings.HasPrefix(idx.Skills[0].Digest, "sha256:") {
		t.Fatalf("unexpected well-known skills payload: %s (%v)", keyRec.Body.String(), err)
	}

	headReq := httptest.NewRequest(http.MethodHead, "/.well-known/agent-skills/index.json", nil)
	headReq.Header.Set("Authorization", "Bearer ka")
	headRec := httptest.NewRecorder()
	h.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 {
		t.Fatalf("expected 200 empty body for HEAD /.well-known/agent-skills/index.json, got %d len=%d", headRec.Code, headRec.Body.Len())
	}

	// 2. /v1/me/limits rejects OIDC cookie with 401 + X-Tollarch-Request-Id, allows Bearer key.
	cookieRec := httptest.NewRecorder()
	setSession(e.g, cookieRec, "alice", time.Hour)
	cookieReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	for _, ck := range cookieRec.Result().Cookies() {
		cookieReq.AddCookie(ck)
	}
	limCookieRec := httptest.NewRecorder()
	h.ServeHTTP(limCookieRec, cookieReq)
	if limCookieRec.Code != http.StatusUnauthorized || limCookieRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 401 + X-Tollarch-Request-Id for cookie on /v1/me/limits, got %d", limCookieRec.Code)
	}

	limKeyReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	limKeyReq.Header.Set("Authorization", "Bearer kb")
	limKeyRec := httptest.NewRecorder()
	h.ServeHTTP(limKeyRec, limKeyReq)
	if limKeyRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for Bearer key on /v1/me/limits, got %d: %s", limKeyRec.Code, limKeyRec.Body.String())
	}
}

// One account often serves a model on both Chat and Messages endpoints. Both
// routes describe the same catalog record, so members still see its facts.
func TestMultiProtocolRoutesKeepCatalogCapabilities(t *testing.T) {
	e := setup(t)
	yes := true
	const upstream = "private-upstream-model"
	e.g.Catalog.SetModels("alibaba-cn", catalog.Model{ID: upstream, Context: 1000000, ToolCall: &yes, Reasoning: &yes,
		Modalities: &catalog.Modalities{Input: []string{"text", "image"}}})
	const host = "https://workspace.cn-beijing.maas.aliyuncs.com"
	for protocol, base := range map[string]string{"openai-chat": host + "/compatible-mode/v1", "anthropic": host + "/apps/anthropic"} {
		c := testChannel(host)
		c.ID, c.Protocol = "route-"+protocol, protocol
		c.BaseURL, c.UpstreamModel, c.CredentialEnv = base, upstream, ""
		if _, err := e.g.saveChannel(c, true); err != nil {
			t.Fatal(err)
		}
	}
	_, me, _ := e.do("GET", "/portal/api/me", "kb", nil)
	profile, _ := capByID(t, me, "model:managed/team-code")["model_profile"].(map[string]any)
	if profile["multiple_routes"] != true || profile["tool_call"] != true || profile["reasoning"] != true ||
		profile["context"] != float64(1000000) || !reflect.DeepEqual(profile["catalog_inputs"], []any{"text", "image"}) {
		t.Fatalf("multi-protocol routes lost catalog capabilities: %v", profile)
	}
	code, resp, _ := e.do("GET", "/portal/api/models", "kb", nil)
	if code != 200 {
		t.Fatalf("models directory: %d", code)
	}
	var card map[string]any
	for _, m := range resp["models"].([]any) {
		if row := m.(map[string]any); row["id"] == "team-code" {
			card = row
		}
	}
	if card["tool_call"] != true || card["context"] != float64(1000000) {
		t.Fatalf("directory card lost catalog capabilities: %v", card)
	}
}

func TestSeededProviderCatalogMetadataPopulatesChannelStatusWithoutInventingPrice(t *testing.T) {
	e := setup(t)
	yes := true
	inPrice, outPrice := 0.8, 4.0
	e.g.Catalog.SetModels("demo-anthropic", catalog.Model{
		ID: "claude-haiku-4-5-demo", Name: "Demo Claude Haiku 4.5", Family: "claude",
		Context: 200_000, MaxOutput: 8192, ModelPrice: catalog.ModelPrice{Input: &inPrice, Output: &outPrice}, ToolCall: &yes, Reasoning: &yes, StructuredOutput: &yes,
	})
	pid := "demo-anthropic"
	frontierIn, frontierOut := int64(3_000_000), int64(15_000_000)
	fastIn, fastOut := int64(400_000), int64(1_600_000)
	conn := Connection{
		ID: "demo-anthropic", ProviderID: &pid, Name: "Demo Anthropic Primary",
		BaseURL: "http://127.0.0.1:19999/primary", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &frontierIn, OutputMicrodollarsPer1M: &frontierOut},
		Deployments: []Deployment{{
			ID: "dep-demo-haiku", Name: "Demo Claude Haiku 4.5", Protocol: "anthropic",
			PublicModel: "demo-haiku-4-5", UpstreamModel: "claude-haiku-4-5-demo",
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &fastIn, OutputMicrodollarsPer1M: &fastOut},
			Enabled:  false,
		}},
	}
	if _, err := e.g.saveConnection(conn, true); err != nil {
		t.Fatal(err)
	}
	code, data, _ := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != 200 {
		t.Fatalf("channels status: %d", code)
	}
	status := data["channel_status"].(map[string]any)["dep-demo-haiku"].(map[string]any)
	cm, ok := status["catalog_model"].(map[string]any)
	if !ok {
		t.Fatalf("expected catalog_model on seeded provider route, got %v", status)
	}
	if cm["id"] != "claude-haiku-4-5-demo" || cm["context"] != float64(200_000) || cm["max_output"] != float64(8192) || cm["tool_call"] != true {
		t.Fatalf("unexpected catalog_model specs: %v", cm)
	}
	if cm["input_per_mtok"] != nil || cm["output_per_mtok"] != nil {
		t.Fatalf("unverified endpoint must not attach catalog list prices: %v", cm)
	}
}

// The page needs the type to leave out the output price of a model that returns no tokens.
func TestPortalModelsSendTheModelType(t *testing.T) {
	e := setup(t)
	amount := func(v float64) *float64 { return &v }
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", catalog.Model{
		ID: "text-embedding-3-small", ModelType: catalog.ModelTypeEmbedding,
		ModelPrice: catalog.ModelPrice{Input: amount(0.02), Output: amount(0)},
	})
	for _, model := range []string{"text-embedding-3-small", "in-no-catalog"} {
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", Channel{
			ID: "type-" + model, Name: "type", Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1",
			PublicModel: model, UpstreamModel: model, Enabled: true,
		}); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", model, code, raw)
		}
	}
	code, _, raw := e.do("GET", "/portal/api/models", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /portal/api/models: %d %s", code, raw)
	}
	var directory struct {
		Models []struct {
			ID   string  `json:"id"`
			Type *string `json:"model_type"`
		} `json:"models"`
	}
	if err := json.Unmarshal([]byte(raw), &directory); err != nil {
		t.Fatal(err)
	}
	types := make(map[string]*string)
	for _, m := range directory.Models {
		types[m.ID] = m.Type
	}
	if got := types["text-embedding-3-small"]; got == nil || *got != catalog.ModelTypeEmbedding {
		t.Errorf("the type of the embedding model = %v, want %q: %s", got, catalog.ModelTypeEmbedding, raw)
	}
	if got, listed := types["in-no-catalog"]; !listed || got != nil {
		t.Errorf("a model that no catalog lists has the type %v (listed %v), want none", got, listed)
	}
}

func TestPortalModelsCodexWebSearchCapability(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	eng := g.Cfg.Groups["eng"]
	eng.Allow = []string{"model:managed/*", "model:mock/*"}
	g.Cfg.Groups["eng"] = eng

	rate := int64(2_000_000)
	searchFee := int64(10_000)
	usdCard := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}
	relayPricedCard := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate, SearchPerCallMicrodollars: &searchFee}
	cnySearchCard := &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &searchFee}

	channels := []Channel{
		{ID: "ws-openai", Name: "OpenAI Direct", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1", PublicModel: "openai-direct", UpstreamModel: "gpt-5.4", Enabled: true, RateCard: usdCard},
		{ID: "ws-deepseek", Name: "DeepSeek Direct", Protocol: "openai-responses", BaseURL: "https://api.deepseek.com/v1", PublicModel: "deepseek-direct", UpstreamModel: "deepseek-reasoner", Enabled: true, RateCard: usdCard},
		{ID: "ws-anthropic", Name: "Anthropic Direct", Protocol: "anthropic", BaseURL: "https://api.anthropic.com", PublicModel: "anthropic-direct", UpstreamModel: "claude-sonnet-4-5", Enabled: true, RateCard: usdCard},
		{ID: "ws-relay-unpriced", Name: "Unpriced Relay", Protocol: "openai-responses", BaseURL: "https://relay.example/v1", PublicModel: "relay-unpriced", UpstreamModel: "gpt-5.4", Enabled: true, RateCard: usdCard},
		{ID: "ws-relay-priced", Name: "Priced Relay", Protocol: "openai-responses", BaseURL: "https://relay.example/v1", PublicModel: "relay-priced", UpstreamModel: "gpt-5.4", Enabled: true, RateCard: relayPricedCard},
		{ID: "ws-auto-search", Name: "Auto Search", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1", PublicModel: "auto-search", UpstreamModel: "gpt-5-search-api", Enabled: true, RateCard: usdCard},
		{ID: "ws-public-auto", Name: "Public Auto Alias", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1", PublicModel: "gpt-5-search-api", UpstreamModel: "gpt-5.4", Enabled: true, RateCard: usdCard},
		{ID: "ws-mixed-good", Name: "Mixed Good", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1", PublicModel: "mixed-route", UpstreamModel: "gpt-5.4", Enabled: true, RateCard: usdCard},
		{ID: "ws-mixed-chat", Name: "Mixed Chat", Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1", PublicModel: "mixed-route", UpstreamModel: "gpt-5.4", Enabled: true, RateCard: usdCard},
	}
	for _, ch := range channels {
		if _, err := g.saveChannel(ch, true); err != nil {
			t.Fatalf("saveChannel %s: %v", ch.ID, err)
		}
	}
	// Static openrouter/fusion model must be rejected even though upstream name alone ("fusion") does not match.
	tokPrice := 1.0
	g.plugins = append(g.plugins, &manifest.Manifest{
		ID: "openrouter-fusion", Kind: manifest.KindModel,
		Catalog:  &manifest.Catalog{Provider: "openrouter"},
		Models:   []string{"fusion"},
		Upstream: manifest.Upstream{Protocol: "openai-responses", URL: "https://openrouter.ai/api/v1"},
		Meter:    []manifest.MeterDim{{Dim: "input_tokens", Price: manifest.Price{Currency: "USD", InputPerMTok: &tokPrice}}, {Dim: "output_tokens", Price: manifest.Price{Currency: "USD", OutputPerMTok: &tokPrice}}},
	})
	eng.Allow = append(eng.Allow, "model:openrouter/fusion")
	g.Cfg.Groups["eng"] = eng
	// Save b5-mismatch via a connection with USD token rates and a CNY search-only override.
	if _, err := g.saveConnection(Connection{
		ID: "ws-b5-conn", Name: "B5 Mismatch Conn", BaseURL: "https://api.openai.com/v1", Proxy: "direct",
		RateCard: usdCard,
		Deployments: []Deployment{{
			ID: "ws-b5-mismatch", Name: "CNY Search Relay", Protocol: "openai-responses",
			PublicModel: "b5-mismatch", UpstreamModel: "gpt-5.4",
			RateCard: cnySearchCard, Enabled: false,
		}},
	}, true); err != nil {
		t.Fatalf("saveConnection ws-b5-conn: %v", err)
	}
	b5 := g.channels.snapshot()
	var b5Ch Channel
	for _, ch := range b5 {
		if ch.ID == "ws-b5-mismatch" {
			b5Ch = ch
			break
		}
	}
	b5Ch.Enabled = true
	if _, err := g.saveChannel(b5Ch, false); err != nil {
		t.Fatalf("enable ws-b5-mismatch: %v", err)
	}

	putAdmin := func(path, body string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
		r.Header.Set("Origin", connectTestURL)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(alice)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT %s status=%d body=%s", path, w.Code, w.Body.String())
		}
	}
	if _, err := g.saveChannel(Channel{ID: "ws-disabled-fallback", Name: "Disabled Fallback", Protocol: "openai-responses", BaseURL: "https://api.openai.com/v1", PublicModel: "disabled-fallback", UpstreamModel: "gpt-5.4", Enabled: false, RateCard: usdCard}, true); err != nil {
		t.Fatalf("saveChannel ws-disabled-fallback: %v", err)
	}
	putAdmin(adminSlotsPath, `{"name":"tollarch/openai-only","primary_model":"openai-direct","revision":0}`)
	putAdmin(adminSlotsPath, `{"name":"tollarch/mixed-slot","primary_model":"openai-direct","fallback_models":["anthropic-direct"],"revision":0}`)
	putAdmin(adminSlotsPath, `{"name":"tollarch/sonar","primary_model":"openai-direct","revision":0}`)
	putAdmin(adminSlotsPath, `{"name":"tollarch/missing-fallback","primary_model":"openai-direct","fallback_models":["disabled-fallback"],"revision":0}`)

	checkPortal := func(label string, hide bool) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/portal/api/models", nil)
		r.AddCookie(bob)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s GET /portal/api/models status=%d body=%s", label, w.Code, w.Body.String())
		}
		raw := w.Body.String()
		if hide && (strings.Contains(raw, "api.openai.com") || strings.Contains(raw, "api.deepseek.com") || strings.Contains(raw, "relay.example")) {
			t.Fatalf("%s leaked upstream URLs: %s", label, raw)
		}
		var dir struct {
			Models []map[string]any `json:"models"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &dir); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, m := range dir.Models {
			id, _ := m["id"].(string)
			got[id] = m["codex_web_search"] == true
		}
		wants := map[string]bool{
			"openai-direct":             true,
			"deepseek-direct":           true,
			"anthropic-direct":          false,
			"relay-unpriced":            false,
			"relay-priced":              true,
			"b5-mismatch":               false,
			"auto-search":               false,
			"gpt-5-search-api":          false,
			"mixed-route":               false,
			"tollarch/openai-only":      true,
			"tollarch/mixed-slot":       false,
			"tollarch/sonar":            false,
			"tollarch/missing-fallback": false,
		}
		if !hide {
			wants["openrouter/fusion"] = false
		}
		for id, want := range wants {
			if _, ok := got[id]; !ok {
				t.Errorf("%s: model %q missing from directory (got %v)", label, id, got)
				continue
			}
			if got[id] != want {
				t.Errorf("%s: %s codex_web_search=%t, want %t", label, id, got[id], want)
			}
		}
	}

	checkPortal("show_providers=true", false)
	putAdmin("/admin/api/settings/member-visibility", `{"show_providers":false,"revision":0}`)
	checkPortal("show_providers=false", true)

	// Verify POST /connect/exchange propagates codex_web_search accurately for bounded, non-bounded, and slot selections.
	exchangeModel := func(peer, modelName string) connectExchangeResponse {
		t.Helper()
		issue := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
		var issued struct{ Code string }
		if issue.Code != http.StatusCreated || json.Unmarshal(issue.Body.Bytes(), &issued) != nil {
			t.Fatalf("issue connect code: %d %s", issue.Code, issue.Body.String())
		}
		payload, _ := json.Marshal(connectExchangeInput{Code: issued.Code, Hostname: "laptop", Client: "codex", Model: modelName})
		req := httptest.NewRequest(http.MethodPost, "/connect/exchange", strings.NewReader(string(payload)))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = peer + ":1234"
		t.Cleanup(func() {
			connectAttempts.Lock()
			delete(connectAttempts.peers, peer)
			connectAttempts.Unlock()
		})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /connect/exchange (%s): %d %s", modelName, rec.Code, rec.Body.String())
		}
		var ex connectExchangeResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &ex); err != nil {
			t.Fatal(err)
		}
		return ex
	}

	exBounded := exchangeModel("192.0.2.55", "openai-direct")
	if strings.Contains(exBounded.Codex.Snippet, "web_search") {
		t.Fatalf("bounded connect exchange codex.snippet should omit web_search:\n%s", exBounded.Codex.Snippet)
	}
	foundOpenAI := false
	for _, m := range exBounded.Models {
		if m.ID == "openai-direct" {
			foundOpenAI = true
			if !m.CodexWebSearch {
				t.Errorf("connect exchange openai-direct CodexWebSearch=false, want true")
			}
		}
		if (m.ID == "relay-unpriced" || m.ID == "gpt-5-search-api" || m.ID == "tollarch/sonar") && m.CodexWebSearch {
			t.Errorf("connect exchange %s CodexWebSearch=true, want false", m.ID)
		}
	}
	if !foundOpenAI {
		t.Fatalf("openai-direct missing from connect exchange models: %+v", exBounded.Models)
	}

	exUnbounded := exchangeModel("192.0.2.56", "relay-unpriced")
	if !strings.Contains(exUnbounded.Codex.Snippet, `web_search = "disabled"`) {
		t.Fatalf("unbounded connect exchange codex.snippet must disable web_search:\n%s", exUnbounded.Codex.Snippet)
	}
	exSlot := exchangeModel("192.0.2.57", "tollarch/openai-only")
	if strings.Contains(exSlot.Codex.Snippet, "web_search") {
		t.Fatalf("bounded slot connect exchange codex.snippet should omit web_search:\n%s", exSlot.Codex.Snippet)
	}
	exSonarSlot := exchangeModel("192.0.2.58", "tollarch/sonar")
	if !strings.Contains(exSonarSlot.Codex.Snippet, `web_search = "disabled"`) {
		t.Fatalf("sonar slot connect exchange codex.snippet must disable web_search:\n%s", exSonarSlot.Codex.Snippet)
	}
}
