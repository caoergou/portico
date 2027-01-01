package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/provider"
)

func qualifiedChat(e *env, key, model, prefs string) *httptest.ResponseRecorder {
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]%s}`, model, prefs)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	return w
}

func qualifiedError(t *testing.T, w *httptest.ResponseRecorder) (code, message string) {
	t.Helper()
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("invalid error response %d: %s", w.Code, w.Body)
	}
	return body.Error.Code, body.Error.Message
}

func TestResolveModelRefAndProviderQualifiedAuthorization(t *testing.T) {
	e := setup(t)
	_, first := addPoolDeployment(t, e, "first", chatAPI, 20, poolReply(chatAPI))
	_, second := addPoolDeployment(t, e, "second", chatAPI, 10, poolReply(chatAPI))
	_, other := addPoolDeployment(t, e, "other", chatAPI, 0, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"first": "named-relay", "second": "named-relay", "other": "other-relay"})

	for _, tc := range []struct{ asked, public, supplier string }{
		{"pool", "pool", ""},
		{"managed/pool", "managed/pool", ""},
		{"named-relay/pool", "pool", "named-relay"},
		{"unknown-relay/pool", "unknown-relay/pool", ""},
		{"mock/echo", "mock/echo", ""},
	} {
		public, supplier := e.g.resolveModelRef(tc.asked)
		if public != tc.public || supplier != tc.supplier {
			t.Errorf("resolveModelRef(%q) = (%q, %q), want (%q, %q)", tc.asked, public, supplier, tc.public, tc.supplier)
		}
	}

	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	for _, prefs := range []ProviderPrefs{{}, {Only: []string{"other-relay", "named-relay"}}} {
		cands, err := e.g.candidates(p, "named-relay/pool", prefs, "")
		if err != nil || len(cands) != 2 {
			t.Fatalf("qualified candidates = %+v, %v", cands, err)
		}
		for _, c := range cands {
			if c.providerID != "named-relay" || c.id != "managed/pool" {
				t.Errorf("candidate escaped named supplier or public model: %+v", c)
			}
		}
	}

	deniedBare := qualifiedChat(e, "kc", "pool", "")
	deniedQualified := qualifiedChat(e, "kc", "named-relay/pool", "")
	bareCode, bareMessage := qualifiedError(t, deniedBare)
	qualifiedCode, qualifiedMessage := qualifiedError(t, deniedQualified)
	if deniedBare.Code != http.StatusForbidden || deniedQualified.Code != deniedBare.Code || bareCode != "not_entitled" || qualifiedCode != bareCode || qualifiedMessage != bareMessage {
		t.Fatalf("qualified authorization differs: bare=%d %q %q qualified=%d %q %q", deniedBare.Code, bareCode, bareMessage, deniedQualified.Code, qualifiedCode, qualifiedMessage)
	}
	if first.Load()+second.Load()+other.Load() != 0 {
		t.Fatal("authorization refusal reached an upstream")
	}

	unknownSupplier := qualifiedChat(e, "kb", "unknown-relay/pool", "")
	unknownModel := qualifiedChat(e, "kb", "unknown-relay/not-real", "")
	unknownSupplierCode, unknownSupplierMessage := qualifiedError(t, unknownSupplier)
	unknownModelCode, unknownModelMessage := qualifiedError(t, unknownModel)
	// Each answer repeats the name that was asked for. Nothing else may differ.
	unknownSupplierMessage = strings.Replace(unknownSupplierMessage, "unknown-relay/pool", "unknown-relay/not-real", 1)
	if unknownSupplier.Code != http.StatusBadRequest || unknownModel.Code != unknownSupplier.Code || unknownSupplierCode != unknownModelCode || unknownSupplierMessage != unknownModelMessage {
		t.Fatalf("unknown qualified model is distinguishable: %d %q %q vs %d %q %q", unknownSupplier.Code, unknownSupplierCode, unknownSupplierMessage, unknownModel.Code, unknownModelCode, unknownModelMessage)
	}

	code, _, raw := e.do(http.MethodGet, "/v1/models", "kb", nil)
	if code != http.StatusOK || strings.Count(raw, `"id": "pool"`) != 1 || strings.Contains(raw, "named-relay/pool") {
		t.Fatalf("qualified name leaked into model list: %d %s", code, raw)
	}
	_, _, raw = e.do(http.MethodGet, "/v1/models", "kc", nil)
	if strings.Contains(raw, `"id": "pool"`) {
		t.Fatalf("unentitled model listed but refused on call: %s", raw)
	}

	for _, prefs := range []string{`,"provider":{"only":["other-relay"]}`, `,"provider":{"ignore":["named-relay"]}`} {
		w := qualifiedChat(e, "kb", "named-relay/pool", prefs)
		code, _ := qualifiedError(t, w)
		if w.Code != http.StatusBadRequest || code != "provider_conflict" || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("empty supplier intersection: status=%d code=%q body=%s", w.Code, code, w.Body)
		}
	}
	if first.Load()+second.Load()+other.Load() != 0 {
		t.Fatal("provider conflict reached an upstream")
	}

	w := qualifiedChat(e, "kb", "named-relay/pool", "")
	if w.Code != http.StatusOK || first.Load()+second.Load() != 1 || other.Load() != 0 {
		t.Fatalf("qualified call: status=%d hits=%d/%d/%d body=%s", w.Code, first.Load(), second.Load(), other.Load(), w.Body)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
	if len(rows) != 1 || rows[0].RequestedModel != "named-relay/pool" || rows[0].Capability != "model:managed/pool" {
		t.Fatalf("qualified ledger identity changed: %+v", rows)
	}

	code, _, raw = e.do(http.MethodPost, "/portal/api/try", "kb", map[string]any{
		"model": "named-relay/pool", "protocol": "openai-chat", "prompt": "portal",
	})
	if code != http.StatusOK || other.Load() != 0 {
		t.Fatalf("portal test did not use qualified resolver: %d %s", code, raw)
	}
	barePortalStatus, barePortalResponse, _ := e.do(http.MethodPost, "/portal/api/try", "kc", map[string]any{"model": "pool"})
	qualifiedPortalStatus, qualifiedPortalResponse, _ := e.do(http.MethodPost, "/portal/api/try", "kc", map[string]any{"model": "named-relay/pool"})
	if barePortalStatus != http.StatusForbidden || qualifiedPortalStatus != barePortalStatus || !reflect.DeepEqual(qualifiedPortalResponse["error"], barePortalResponse["error"]) {
		t.Fatalf("portal authorization differs: bare=%d %v qualified=%d %v", barePortalStatus, barePortalResponse, qualifiedPortalStatus, qualifiedPortalResponse)
	}
}

func TestProviderQualifiedRefusalsRecordRawModel(t *testing.T) {
	e := setup(t)
	addPoolDeployment(t, e, "first", chatAPI, 10, poolReply(chatAPI))
	addPoolDeployment(t, e, "second", chatAPI, 0, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"first": "named-relay", "second": "other-relay"})
	assertRaw := func(user, want string) {
		t.Helper()
		rows := mustLedgerRecent(t, e.g.Ledger, user, 1)
		if len(rows) != 1 || rows[0].RequestedModel != want || rows[0].Capability != "model:managed/pool" {
			t.Fatalf("refusal lost raw model %q: %+v", want, rows)
		}
	}

	if w := qualifiedChat(e, "kc", "named-relay/pool", ""); w.Code != http.StatusForbidden {
		t.Fatalf("denied status = %d", w.Code)
	}
	assertRaw("carol", "named-relay/pool")

	if w := qualifiedChat(e, "kb", "named-relay/pool", `,"provider":{"only":["other-relay"]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("conflict status = %d", w.Code)
	}
	assertRaw("bob", "named-relay/pool")

	pin := memberPin(t, e, "kb", "pool", "first")
	body := strings.Replace(pinChat, `"pool"`, `"other-relay/pool"`, 1)
	if w := pinCall(e, "kb", "/v1/chat/completions", body, map[string]string{sessionPinHeader: pin}); w.Code != http.StatusBadRequest {
		t.Fatalf("pin refusal status = %d", w.Code)
	}
	assertRaw("bob", "other-relay/pool")
}

func TestProviderQualifiedFailoverStaysWithinSupplier(t *testing.T) {
	withoutUsage := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
	}
	withUsage := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited"},"usage":{"prompt_tokens":9,"completion_tokens":2}}`)
	}
	serverError := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }

	for _, tc := range []struct {
		name       string
		first      http.HandlerFunc
		second     http.HandlerFunc
		prefs      string
		wantStatus int
		wantFirst  int32
		wantSecond int32
	}{
		{"same_supplier_429_without_usage", withoutUsage, poolReply(chatAPI), "", http.StatusOK, 1, 1},
		{"allow_fallbacks_false", withoutUsage, poolReply(chatAPI), `,"provider":{"allow_fallbacks":false}`, http.StatusTooManyRequests, 1, 0},
		{"same_supplier_429_with_usage", withUsage, poolReply(chatAPI), "", http.StatusTooManyRequests, 1, 0},
		{"managed_5xx_acceptance_unknown", serverError, poolReply(chatAPI), "", http.StatusInternalServerError, 1, 0},
		{"never_another_supplier", withoutUsage, withoutUsage, `,"provider":{"allow_fallbacks":true}`, http.StatusTooManyRequests, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			_, first := addPoolDeployment(t, e, "first", chatAPI, 30, tc.first)
			_, second := addPoolDeployment(t, e, "second", chatAPI, 20, tc.second)
			_, other := addPoolDeployment(t, e, "other", chatAPI, 10, poolReply(chatAPI))
			setPoolProviders(t, e, map[string]string{"first": "named-relay", "second": "named-relay", "other": "other-relay"})

			w := qualifiedChat(e, "kb", "named-relay/pool", tc.prefs)
			if w.Code != tc.wantStatus || first.Load() != tc.wantFirst || second.Load() != tc.wantSecond || other.Load() != 0 {
				t.Fatalf("unexpected failover: status=%d want=%d hits=%d/%d/%d body=%s", w.Code, tc.wantStatus, first.Load(), second.Load(), other.Load(), w.Body)
			}
			if tc.name == "same_supplier_429_with_usage" && w.Header().Get("X-Should-Retry") != "false" {
				t.Fatal("metered rejection invited a client retry")
			}
		})
	}
}

func TestProviderQualifiedSessionPinStaysWithinSupplier(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, chatAPI)
	pin := memberPin(t, e, "kb", "pool", "west-deployment")
	body := strings.Replace(pinChat, `"pool"`, `"west-relay/pool"`, 1)
	if w := pinCall(e, "kb", "/v1/chat/completions", body, map[string]string{sessionPinHeader: pin}); w.Code != http.StatusOK || west.Load() != 1 || east.Load() != 0 {
		t.Fatalf("matching supplier and pin failed: %d west=%d east=%d %s", w.Code, west.Load(), east.Load(), w.Body)
	}

	reference := pinCall(e, "kb", "/v1/chat/completions", `{"model":"pool","messages":[{"role":"user","content":"hi"}],"provider":{"only":["east-relay"]}}`, map[string]string{sessionPinHeader: pin})
	conflict := pinCall(e, "kb", "/v1/chat/completions", strings.Replace(pinChat, `"pool"`, `"east-relay/pool"`, 1), map[string]string{sessionPinHeader: pin})
	referenceCode, referenceMessage := qualifiedError(t, reference)
	conflictCode, conflictMessage := qualifiedError(t, conflict)
	if reference.Code != http.StatusBadRequest || conflict.Code != reference.Code || referenceCode != "invalid_session_pin" || conflictCode != referenceCode || conflictMessage != referenceMessage || west.Load() != 1 || east.Load() != 0 {
		t.Fatalf("foreign supplier pin was not uniformly refused: reference=%d %q %q conflict=%d %q %q west=%d east=%d", reference.Code, referenceCode, referenceMessage, conflict.Code, conflictCode, conflictMessage, west.Load(), east.Load())
	}
}

func TestProviderQualifiedStaticNameCollisionRejectedOnSave(t *testing.T) {
	e := setup(t)
	deployment := Deployment{ID: "echo", Name: "Echo", Protocol: "openai-chat", PublicModel: "echo", UpstreamModel: "echo"}
	account := Connection{ID: "custom", Name: "Custom", BaseURL: "https://custom.example/v1", ProviderID: strPtrOrNil("mock"), Deployments: []Deployment{deployment}}
	if _, err := e.g.saveConnection(account, true); err == nil || !strings.Contains(err.Error(), "mock/echo") {
		t.Fatalf("account collision was not named and rejected: %v", err)
	}
	if len(e.g.listConnections()) != 0 {
		t.Fatal("rejected account was published")
	}

	account.Deployments = []Deployment{}
	created, err := e.g.saveConnection(account, true)
	if err != nil {
		t.Fatal(err)
	}
	created.Deployments = []Deployment{deployment}
	if _, err := e.g.saveConnection(created, false); err == nil || !strings.Contains(err.Error(), "mock/echo") {
		t.Fatalf("route collision was not named and rejected: %v", err)
	}
	if got := e.g.listConnections(); len(got) != 1 || len(got[0].Deployments) != 0 {
		t.Fatalf("rejected route was published: %+v", got)
	}

	legacy := Channel{ID: "legacy", Name: "mock", Protocol: "openai-chat", BaseURL: "https://legacy.example/v1", PublicModel: "echo", UpstreamModel: "echo"}
	if _, err := e.g.saveChannel(legacy, true); err == nil || !strings.Contains(err.Error(), "mock/echo") {
		t.Fatalf("legacy route collision was not named and rejected: %v", err)
	}
}

func TestProviderQualifiedCollisionCheckedWhenChannelOtherwiseValid(t *testing.T) {
	e := setup(t)
	dynamic := &manifest.Manifest{ID: "model-dynamic", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "mock", Source: "models.dev"}, Upstream: manifest.Upstream{Protocol: "mock"}}
	e.g.SetPlugins([]*manifest.Manifest{dynamic})
	e.g.Catalog.SetModels("mock", catalog.Model{ID: "echo"})
	row := Channel{ID: "valid", Name: "Valid", Protocol: "openai-chat", BaseURL: "https://relay.example/v1", PublicModel: "echo", UpstreamModel: "echo", providerID: "mock"}
	if err := e.g.validateChannel(row); err != nil {
		t.Fatalf("fixture must pass ordinary channel validation: %v", err)
	}
	if err := e.g.validateChannelWrite(row); err == nil || !strings.Contains(err.Error(), "mock/echo") {
		t.Fatalf("qualified collision bypassed write validation: %v", err)
	}
}

func TestProviderQualifiedPersistedCollisionPrefersStaticModel(t *testing.T) {
	e := setup(t)
	managedHits := make(chan struct{}, 1)
	managed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case managedHits <- struct{}{}:
		default:
		}
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(managed.Close)
	e.g.SetPlugins(nil)
	var persistedFirst Connection
	for _, id := range []string{"first", "second"} {
		baseURL := "https://" + id + ".example/v1"
		if id == "first" {
			baseURL = managed.URL + "/v1"
		}
		account := Connection{ID: id, Name: id, BaseURL: baseURL, ProviderID: strPtrOrNil("mock"), Deployments: []Deployment{{
			ID: id, Name: id, Protocol: "openai-chat", PublicModel: "echo", UpstreamModel: "echo",
		}}}
		created, err := e.g.saveConnection(account, true)
		if err != nil {
			t.Fatalf("save fixture account %s: %v", id, err)
		}
		if id == "first" {
			created.Deployments[0].Enabled = true
			persistedFirst, err = e.g.saveConnection(created, false)
			if err != nil {
				t.Fatalf("enable fixture route: %v", err)
			}
		}
	}
	dynamic := &manifest.Manifest{ID: "model-dynamic", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "mock", Source: "models.dev"}, Upstream: manifest.Upstream{Protocol: "mock"}}
	e.g.SetPlugins([]*manifest.Manifest{dynamic})
	e.g.Catalog.SetModels("mock", catalog.Model{ID: "echo"})

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if err := e.g.LoadChannels(); err != nil {
		t.Fatalf("qualified collision must not prevent startup: %v", err)
	}
	if got := len(e.g.channels.snapshot()); got != 2 {
		t.Fatalf("loaded routes = %d, want 2", got)
	}
	output := logs.String()
	if strings.Count(output, "provider-qualified model collision on load") != 1 || !strings.Contains(output, "managed_model=managed/echo") || !strings.Contains(output, "static_model=mock/echo") {
		t.Fatalf("missing or duplicate collision warning: %s", output)
	}

	if w := qualifiedChat(e, "kb", "mock/echo", ""); w.Code != http.StatusOK || len(managedHits) != 0 {
		t.Fatalf("persisted collision did not use static plugin: status=%d managed_hits=%d body=%s", w.Code, len(managedHits), w.Body)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
	if len(rows) != 1 || rows[0].RequestedModel != "mock/echo" || rows[0].Capability != "model:mock/echo" {
		t.Fatalf("persisted collision ledger used managed capability: %+v", rows)
	}

	persistedFirst.Deployments[0].Enabled = false
	if _, err := e.g.saveConnection(persistedFirst, false); err != nil {
		t.Fatalf("disable persisted collision: %v", err)
	}
	unrelated := Connection{ID: "unrelated", Name: "Unrelated", BaseURL: "https://unrelated.example/v1", ProviderID: strPtrOrNil("other-relay"), Deployments: []Deployment{{
		ID: "unrelated-route", Name: "Unrelated", Protocol: "openai-chat", PublicModel: "other", UpstreamModel: "other",
	}}}
	if _, err := e.g.saveConnection(unrelated, true); err != nil {
		t.Fatalf("unrelated save rejected by persisted collision: %v", err)
	}
	unrelated.ID, unrelated.Deployments[0].ID, unrelated.ProviderID = "new-collision", "new-collision-route", strPtrOrNil("mock")
	unrelated.Deployments[0].PublicModel = "echo"
	if _, err := e.g.saveConnection(unrelated, true); err == nil || !strings.Contains(err.Error(), "mock/echo") {
		t.Fatalf("new qualified collision was not rejected: %v", err)
	}
}

func TestProviderQualifiedLegacyEndpointUpdateChecksNewProvider(t *testing.T) {
	e := setup(t)
	e.g.SetPlugins(nil)
	legacy := Channel{ID: "legacy", Name: "custom", Protocol: "openai-chat", BaseURL: "https://legacy.example/v1", PublicModel: "echo", UpstreamModel: "echo"}
	legacy, err := e.g.saveChannel(legacy, true)
	if err != nil {
		t.Fatal(err)
	}
	static := &manifest.Manifest{ID: "model-deepseek", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "deepseek"}, Models: []string{"echo"}, Upstream: manifest.Upstream{Protocol: "mock"}}
	e.g.SetPlugins([]*manifest.Manifest{static})
	legacy.BaseURL = "https://api.deepseek.com/v1"
	if _, err := e.g.saveChannel(legacy, false); err == nil || !strings.Contains(err.Error(), "deepseek/echo") {
		t.Fatalf("legacy update validated stored provider instead of new endpoint: %v", err)
	}
}

func TestProviderQualifiedNativeProtocolHappyPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		api  modelAPI
		path string
		body map[string]any
	}{
		{"anthropic_messages", messagesAPI, "/v1/messages", map[string]any{"model": "named-relay/pool", "max_tokens": 32, "messages": []map[string]string{{"role": "user", "content": "hi"}}}},
		{"openai_responses", responsesAPI, "/v1/responses", map[string]any{"model": "named-relay/pool", "input": "hi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			_, named := addPoolDeployment(t, e, "named", tc.api, 10, poolReply(tc.api))
			_, other := addPoolDeployment(t, e, "other", tc.api, 20, poolReply(tc.api))
			setPoolProviders(t, e, map[string]string{"named": "named-relay", "other": "other-relay"})
			code, _, raw := e.do(http.MethodPost, tc.path, "kb", tc.body)
			e.g.Bus.Wait()
			if code != http.StatusOK || named.Load() != 1 || other.Load() != 0 {
				t.Fatalf("qualified native call: status=%d hits=%d/%d body=%s", code, named.Load(), other.Load(), raw)
			}
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
			if len(rows) != 1 || rows[0].RequestedModel != "named-relay/pool" || rows[0].Capability != "model:managed/pool" {
				t.Fatalf("qualified native ledger identity changed: %+v", rows)
			}
		})
	}
}

func TestProviderConflictErrorType(t *testing.T) {
	e := setup(t)
	addPoolDeployment(t, e, "first", chatAPI, 1, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"first": "named-relay"})
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.g.candidates(p, "named-relay/pool", ProviderPrefs{Only: []string{"other-relay"}}, "")
	var policyErr *provider.RoutingPolicyError
	if !errors.As(err, &policyErr) || policyErr.Code != "provider_conflict" {
		t.Fatalf("conflict did not retain its structured error: %v", err)
	}
}

func grantQualifiedPool(t *testing.T, e *env) {
	t.Helper()
	code, pending, _ := e.do(http.MethodPost, "/portal/api/requests", "kc", map[string]any{"capability": "model:managed/pool", "reason": "qualified late revoke"})
	if code != http.StatusCreated {
		t.Fatalf("create access request: %d", code)
	}
	if code, _, _ := e.do(http.MethodPost, "/admin/api/requests/"+pending["id"].(string), "ka", map[string]bool{"approve": true}); code != http.StatusOK {
		t.Fatalf("grant qualified public model: %d", code)
	}
}

func TestProviderQualifiedGrantRevokedDuringReservation(t *testing.T) {
	e := setup(t)
	_, first := addPoolDeployment(t, e, "first", chatAPI, 10, poolReply(chatAPI))
	_, second := addPoolDeployment(t, e, "second", chatAPI, 10, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"first": "named-relay", "second": "named-relay"})
	grantQualifiedPool(t, e)

	e.g.Bus.On(hooks.QuotaReserve, "test/revoke-qualified-reservation", 0, func(_ context.Context, payload any) (any, error) {
		call, ok := payload.(*Call)
		if !ok || call.Principal == nil || call.Principal.User != "carol" {
			return nil, nil
		}
		revoked, err := revokeGrant(e, "carol", "model:managed/pool")
		if err != nil || !revoked {
			return nil, fmt.Errorf("revoke qualified grant: revoked=%v err=%w", revoked, err)
		}
		return nil, nil
	})

	w := qualifiedChat(e, "kc", "named-relay/pool", "")
	if w.Code != http.StatusForbidden || first.Load()+second.Load() != 0 {
		t.Fatalf("reservation-time revocation: status=%d hits=%d/%d body=%s", w.Code, first.Load(), second.Load(), w.Body)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "carol", 1)
	if len(rows) != 1 || rows[0].Status != "denied" || rows[0].RequestedModel != "named-relay/pool" || len(rows[0].Attempts) != 0 {
		t.Fatalf("reservation-time revocation trace: %+v", rows)
	}
}

func TestProviderQualifiedGrantRevokedBeforeSecondAttempt(t *testing.T) {
	e := setup(t)
	_, first := addPoolDeployment(t, e, "first", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
		revoked, err := revokeGrant(e, "carol", "model:managed/pool")
		if err != nil || !revoked {
			t.Errorf("revoke during first upstream response: revoked=%v err=%v", revoked, err)
		}
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
	})
	_, second := addPoolDeployment(t, e, "second", chatAPI, 10, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"first": "named-relay", "second": "named-relay"})
	grantQualifiedPool(t, e)

	w := qualifiedChat(e, "kc", "named-relay/pool", "")
	if w.Code != http.StatusTooManyRequests || first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("second attempt after revocation: status=%d hits=%d/%d body=%s", w.Code, first.Load(), second.Load(), w.Body)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "carol", 1)
	if len(rows) != 1 || len(rows[0].Attempts) != 1 || len(rows[0].Skipped) != 1 {
		t.Fatalf("second-attempt revocation trace: %+v", rows)
	}
}

// 即便使用 <供应商>/<模型> 指定单个部署的供应商，只要对外模型存在多个部署且携带绑定历史，仍必须提供会话固定令牌。
func TestProviderQualifiedBoundHistoryRequiresSessionPin(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, messagesAPI)
	body := `{"model":"east-relay/pool","max_tokens":32,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"working","signature":"fixture"}]},{"role":"user","content":"next"}]}`

	w := pinCall(e, "kb", "/v1/messages", body, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session_pin_required") || !strings.Contains(w.Body.String(), sessionPinHeader) || west.Load()+east.Load() != 0 {
		t.Fatalf("qualified bound history bypassed session_pin_required: status=%d west=%d east=%d body=%s", w.Code, west.Load(), east.Load(), w.Body)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
	if len(rows) != 1 || rows[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") || rows[0].RequestedModel != "east-relay/pool" || rows[0].Capability != "model:managed/pool" || len(rows[0].Attempts) != 0 {
		t.Fatalf("qualified session_pin_required trace mismatch: %+v", rows)
	}

	pinned := pinCall(e, "kb", "/v1/messages", body, map[string]string{sessionPinHeader: memberPin(t, e, "kb", "pool", "east-deployment")})
	if pinned.Code != http.StatusOK || west.Load() != 0 || east.Load() != 1 {
		t.Fatalf("pinned qualified bound history failed: status=%d west=%d east=%d body=%s", pinned.Code, west.Load(), east.Load(), pinned.Body)
	}
}

func TestSlotSwitchKeepsInFlightTarget(t *testing.T) {
	for _, show := range []bool{true, false} {
		t.Run(fmt.Sprintf("show=%t", show), func(t *testing.T) {
			e := limitsFixture(t)
			e.g.setVisibilityCache(e.g.Access.SQLiteStore(), show, 1)
			entered, release := make(chan struct{}, 2), make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			hits := make(chan string, 8)
			for i, name := range []string{"alpha", "beta"} {
				wire := []modelAPI{messagesAPI, responsesAPI}[i]
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var payload struct{ Model string }
					if json.NewDecoder(r.Body).Decode(&payload) != nil || payload.Model != name {
						t.Errorf("wrong upstream model %q for %s", payload.Model, name)
					}
					hits <- name
					if i == 0 {
						entered <- struct{}{}
						select {
						case <-release:
						case <-ctx.Done():
							return
						}
					}
					poolReply(wire)(w, r)
				}))
				t.Cleanup(upstream.Close)
				ch := slotChannel(name)
				ch.Protocol, ch.BaseURL = string(wire), upstream.URL
				if i == 1 {
					ch.BaseURL += "/v1"
				}
				if _, err := e.g.saveChannel(ch, true); err != nil {
					t.Fatal(err)
				}
			}
			defer cancel()
			limitsRequest(t, e, "PUT", "/admin/api/model-access/alpha", "alice", "", `{"groups":["design"],"revision":0}`, 200)
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
			const slot = "tollarch/coding"
			if public, supplier := e.g.resolveModelRef(slot); public != "alpha" || supplier != "" {
				t.Fatalf("slot split as supplier: %s %s", public, supplier)
			}
			const msg = `{"model":"tollarch/coding","max_tokens":32,"messages":[{"role":"user","content":"test"}]}`
			const resp = `{"model":"tollarch/coding","max_output_tokens":32,"input":"test","store":false}`
			check := func(w *httptest.ResponseRecorder, target string, rev int64) {
				t.Helper()
				if w.Code != 200 || w.Header().Get("X-Tollarch-Slot") != slot {
					t.Fatalf("slot call %d %s", w.Code, w.Body)
				}
				row := limitsLedgerEvent(t, e, w)
				if row.Capability != "model:managed/"+target || row.RequestedModel != slot || row.SlotRevision != rev || row.Status != "ok" || row.AttemptsJSON == "[]" {
					t.Fatalf("wrong slot assignment: %+v", row)
				}
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- limitsResponse(e, "POST", "/v1/messages", "", "kc", msg) }()
			select {
			case <-entered:
			case w := <-done:
				t.Fatalf("request never reached A: %d %s", w.Code, w.Body)
			case <-time.After(10 * time.Second):
				t.Fatal("first request did not reach A")
			}
			// The replacement cannot silently remove the design group's access.
			blocked := getSlotDecision(t, e, updateCoding)
			if blocked.Allowed || blocked.Checks["access"] != "incompatible" {
				t.Fatalf("missing grant change: %v %v", blocked.Checks, blocked.Reasons)
			}
			saveReviewedSlot(t, e, updateCoding, blocked, 409)
			limitsRequest(t, e, "PUT", "/admin/api/model-access/beta", "alice", "", `{"groups":["design"],"revision":0}`, 200)
			saveReviewedSlot(t, e, updateCoding, getSlotDecision(t, e, updateCoding), 200)
			limitsRequest(t, e, "PUT", "/admin/api/model-access/beta", "alice", "", `{"groups":[],"revision":1}`, 200)
			check(limitsResponse(e, "POST", "/v1/responses", "", "kb", resp), "beta", 2)
			denied := limitsRequest(t, e, "POST", "/v1/responses", "", "kc", resp, 403)
			row := limitsLedgerEvent(t, e, denied)
			if strings.Contains(denied.Body.String()+fmt.Sprint(denied.Header()), "beta") || row.SlotRevision != 2 || row.RequestedModel != slot || row.Capability != "model:managed/beta" || row.Status != "denied" || row.CostPending || row.Microdollars == nil || *row.Microdollars != 0 || row.AttemptsJSON != "[]" {
				t.Fatalf("incorrect denied slot assignment: %+v", row)
			}
			close(release)
			old := <-done
			check(old, "alpha", 1)
			pin := old.Header().Get(sessionPinHeader)
			if pin == "" {
				t.Fatal("missing original pin")
			}
			stale := pinCall(e, "kb", "/v1/responses", resp, map[string]string{sessionPinHeader: pin})
			if stale.Code != 400 || !strings.Contains(stale.Body.String(), "invalid_session_pin") {
				t.Fatalf("stale pin: %d %s", stale.Code, stale.Body)
			}
			bound := strings.Replace(resp, `"input"`, `"previous_response_id":"fixture","input"`, 1)
			w := limitsResponse(e, "POST", "/v1/responses", "", "kb", bound)
			if w.Code != 400 || !strings.Contains(w.Body.String(), "session_pin_required") {
				t.Fatalf("unbound continuation: %d %s", w.Code, w.Body)
			}
			const restore = `{"name":"tollarch/coding","primary_model":"alpha","revision":2}`
			limitsRequest(t, e, "PUT", "/admin/api/model-access/beta", "alice", "", `{"groups":["design"],"revision":2}`, 200)
			saveReviewedSlot(t, e, restore, getSlotDecision(t, e, restore), 200)
			check(limitsResponse(e, "POST", "/v1/messages", "", "kc", msg), "alpha", 3)
			if len(hits) != 3 || <-hits != "alpha" || <-hits != "beta" || <-hits != "alpha" {
				t.Fatal("unexpected egress during slot switch")
			}
		})
	}
}
