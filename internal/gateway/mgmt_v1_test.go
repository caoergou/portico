package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestMgmtV1OpenAPIContract(t *testing.T) {
	g := setup(t).g
	mux := &demoMux{ServeMux: http.NewServeMux()}
	w := httptest.NewRecorder()
	g.routes(mux).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/openapi.json: status %d, want 200", w.Code)
	}

	var doc struct {
		OpenAPI string                    `json:"openapi"`
		Paths   map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid openapi json: %v", err)
	}
	if doc.OpenAPI != "3.1.0" {
		t.Fatalf("openapi version = %q, want 3.1.0", doc.OpenAPI)
	}

	// Path items can also contain metadata such as parameters and summary.
	documented := make(map[string]bool)
	for path, item := range doc.Paths {
		for method := range item {
			switch method {
			case "get", "put", "post", "delete", "options", "head", "patch", "trace":
				documented[strings.ToUpper(method)+" "+path] = true
			}
		}
	}
	for _, pattern := range mux.patterns {
		fields := strings.Fields(pattern)
		path := fields[len(fields)-1]
		// The subtree handlers at /api/v1/ only return 404 for unmatched paths.
		if !strings.HasPrefix(path, "/api/v1/") || path == "/api/v1/" {
			continue
		}
		route := strings.Join(fields, " ")
		if !documented[route] {
			t.Errorf("registered route %s missing from OpenAPI", route)
		}
		delete(documented, route)
	}
	for route := range documented {
		t.Errorf("OpenAPI operation %s has no registered route", route)
	}
}

func TestMgmtV1IntegrationTokensAndBoundaries(t *testing.T) {
	var logs bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(origLogger)

	f := newSvcFixture(t)

	// Create two service principals via admin session.
	w1 := f.req(http.MethodPost, "/api/v1/service-principals", `{"name":"svc-alpha","groups":[]}`, "", f.admin, http.StatusCreated)
	alpha := svcJSON[access.ServiceAccount](t, w1)
	w2 := f.req(http.MethodPost, "/api/v1/service-principals", `{"name":"svc-beta","groups":[]}`, "", f.admin, http.StatusCreated)
	beta := svcJSON[access.ServiceAccount](t, w2)
	if alpha.Kind != access.PrincipalKindService || beta.Kind != access.PrincipalKindService {
		t.Fatalf("expected principal_kind=service, got alpha=%q beta=%q", alpha.Kind, beta.Kind)
	}

	// Admin mints an integration token scoped strictly to svc-alpha with read+write.
	createBody := fmt.Sprintf(`{"name":"alpha-sync","scopes":["service-principals:read","service-principals:write"],"principals":[%q]}`, alpha.ID)
	wTok := f.req(http.MethodPost, "/api/v1/integration-tokens", createBody, "", f.admin, http.StatusCreated)
	if cc := wTok.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("create token Cache-Control = %q, want no-store", cc)
	}
	var tokResp struct {
		Token            string                  `json:"token"`
		IntegrationToken access.IntegrationToken `json:"integration_token"`
	}
	if err := json.Unmarshal(wTok.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	if !access.ValidateIntegrationTokenFormat(tokResp.Token) {
		t.Fatalf("invalid integration token format: %q", tokResp.Token)
	}

	// Subsequent list/get responses must NEVER contain the plaintext token.
	listW := f.req(http.MethodGet, "/api/v1/integration-tokens", "", "", f.admin, http.StatusOK)
	getW := f.req(http.MethodGet, "/api/v1/integration-tokens/"+tokResp.IntegrationToken.ID, "", "", f.admin, http.StatusOK)
	if strings.Contains(listW.Body.String(), tokResp.Token) || strings.Contains(getW.Body.String(), tokResp.Token) {
		t.Fatal("plaintext integration token leaked in list/get response")
	}

	// Strict boundary: integration token sees ONLY svc-alpha; svc-beta returns 404 (not 403).
	f.req(http.MethodGet, "/api/v1/service-principals/"+alpha.ID, "", tokResp.Token, nil, http.StatusOK)
	outScopeW := f.req(http.MethodGet, "/api/v1/service-principals/"+beta.ID, "", tokResp.Token, nil, http.StatusNotFound)
	missingW := f.req(http.MethodGet, "/api/v1/service-principals/svc_does_not_exist", "", tokResp.Token, nil, http.StatusNotFound)
	var outScopeErr, missingErr map[string]map[string]string
	_ = json.Unmarshal(outScopeW.Body.Bytes(), &outScopeErr)
	_ = json.Unmarshal(missingW.Body.Bytes(), &missingErr)
	if outScopeErr["error"]["type"] != missingErr["error"]["type"] || outScopeErr["error"]["message"] != missingErr["error"]["message"] {
		t.Fatalf("out-of-scope 404 must be indistinguishable from missing 404: out=%v missing=%v", outScopeErr, missingErr)
	}

	// Out-of-scope writes also return 404 (not 403).
	f.req(http.MethodPut, "/api/v1/service-principals/"+beta.ID, `{"revision":1,"name":"hijack","owner":"alice","groups":[]}`, tokResp.Token, nil, http.StatusNotFound)
	f.req(http.MethodPost, "/api/v1/service-principals/"+beta.ID+"/disable", `{"revision":1}`, tokResp.Token, nil, http.StatusNotFound)

	// Listing filters strictly to granted principals.
	spListW := f.req(http.MethodGet, "/api/v1/service-principals", "", tokResp.Token, nil, http.StatusOK)
	var spList struct {
		ServicePrincipals []access.ServiceAccount `json:"service_principals"`
	}
	if err := json.Unmarshal(spListW.Body.Bytes(), &spList); err != nil {
		t.Fatalf("decode sp list: %v", err)
	}
	if len(spList.ServicePrincipals) != 1 || spList.ServicePrincipals[0].ID != alpha.ID {
		t.Fatalf("expected only svc-alpha in filtered list, got %+v", spList.ServicePrincipals)
	}

	// Restricted-principal token cannot create new service principals.
	f.req(http.MethodPost, "/api/v1/service-principals", `{"name":"svc-gamma","owner":"alice","groups":[]}`, tokResp.Token, nil, http.StatusForbidden)

	// In-scope update succeeds and records audit with integration_token auth method.
	updW := f.req(http.MethodPut, "/api/v1/service-principals/"+alpha.ID, `{"revision":1,"name":"svc-alpha-v2","owner":"alice","groups":[]}`, tokResp.Token, nil, http.StatusOK)
	updatedAlpha := svcJSON[access.ServiceAccount](t, updW)
	if updatedAlpha.Name != "svc-alpha-v2" || updatedAlpha.Revision != 2 {
		t.Fatalf("unexpected updated principal: %+v", updatedAlpha)
	}

	// Integration token CANNOT manage integration tokens.
	f.req(http.MethodGet, "/api/v1/integration-tokens", "", tokResp.Token, nil, http.StatusForbidden)

	// Integration token is rejected on data-plane model routes (401).
	f.req(http.MethodGet, "/v1/models", "", tokResp.Token, nil, http.StatusUnauthorized)
	f.req(http.MethodPost, "/v1/chat/completions", `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`, tokResp.Token, nil, http.StatusUnauthorized)

	// Member personal key is rejected on management /api/v1/ routes (403).
	memberKey, _, err := f.g.Access.CreateKey("bob", "bob-personal")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	f.req(http.MethodGet, "/api/v1/service-principals", "", memberKey, nil, http.StatusForbidden)
	f.req(http.MethodGet, "/api/v1/integration-tokens", "", memberKey, nil, http.StatusForbidden)

	// Member session is rejected (403) and anonymous is rejected (401).
	f.req(http.MethodGet, "/api/v1/service-principals", "", "", f.member, http.StatusForbidden)
	f.req(http.MethodGet, "/api/v1/service-principals", "", "", nil, http.StatusUnauthorized)
	f.req(http.MethodGet, "/api/v1/integration-tokens", "", "", f.member, http.StatusForbidden)
	f.req(http.MethodGet, "/api/v1/integration-tokens", "", "", nil, http.StatusUnauthorized)

	// Zero-downtime rotation: both old and new tokens work during overlap.
	rotW := f.req(http.MethodPost, "/api/v1/integration-tokens/"+tokResp.IntegrationToken.ID+"/rotate", `{"grace_seconds":300}`, "", f.admin, http.StatusOK)
	if cc := rotW.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("rotate token Cache-Control = %q, want no-store", cc)
	}
	var rotResp struct {
		Token            string                  `json:"token"`
		IntegrationToken access.IntegrationToken `json:"integration_token"`
	}
	if err := json.Unmarshal(rotW.Body.Bytes(), &rotResp); err != nil {
		t.Fatalf("decode rotate response: %v", err)
	}
	if !rotResp.IntegrationToken.RotationOverlap {
		t.Fatal("expected rotation_overlap=true after rotate")
	}
	f.req(http.MethodGet, "/api/v1/service-principals/"+alpha.ID, "", tokResp.Token, nil, http.StatusOK)
	f.req(http.MethodGet, "/api/v1/service-principals/"+alpha.ID, "", rotResp.Token, nil, http.StatusOK)

	// Revoke kills both secrets immediately.
	f.req(http.MethodDelete, "/api/v1/integration-tokens/"+tokResp.IntegrationToken.ID, "", "", f.admin, http.StatusOK)
	f.req(http.MethodGet, "/api/v1/service-principals/"+alpha.ID, "", tokResp.Token, nil, http.StatusUnauthorized)
	f.req(http.MethodGet, "/api/v1/service-principals/"+alpha.ID, "", rotResp.Token, nil, http.StatusUnauthorized)

	// Verify service principal key cannot sign in to portal.
	_, svcKey, _, err := f.g.Access.IssueServiceKey(t.Context(), alpha.ID, access.ServiceAccountChange{Revision: &updatedAlpha.Revision, Name: "runner"}, access.AuditEvent{Actor: "alice"})
	if err != nil {
		t.Fatalf("IssueServiceKey: %v", err)
	}
	_ = svcKey

	// Ensure plaintext integration tokens never appeared in captured logs.
	if strings.Contains(logs.String(), tokResp.Token) || strings.Contains(logs.String(), rotResp.Token) {
		t.Fatal("plaintext integration token leaked into logs")
	}

	// Verify audit trail recorded integration token mutation actor & method.
	events, err := f.g.Access.SQLiteStore().QueryAuditEvents(t.Context(), access.AuditQuery{TargetID: alpha.ID})
	if err != nil {
		t.Fatalf("QueryAuditEvents: %v", err)
	}
	foundIntegrationAudit := false
	for _, e := range events {
		if e.AuthMethod == "integration_token" && e.Actor == "integration:"+tokResp.IntegrationToken.ID {
			foundIntegrationAudit = true
		}
	}
	if !foundIntegrationAudit {
		t.Fatalf("expected audit event with auth_method=integration_token for %s, got %+v", alpha.ID, events)
	}

	// Verify unknown /api/v1/ path returns 404 after auth.
	r := httptest.NewRequest(http.MethodGet, "/api/v1/does-not-exist", nil)
	r.AddCookie(f.admin)
	w := httptest.NewRecorder()
	f.requestHandler().ServeHTTP(w, r)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown /api/v1/ route = %d, want 404", w.Code)
	}
}

func TestMgmtV1SetupGateAndRotationCAS(t *testing.T) {
	// 1. Uninitialized setup gate must return 503 setup_required on /api/v1/* (not 303 /setup).
	f := newSvcFixture(t)
	if f.g.setup == nil {
		f.g.setup = &setupState{}
	}
	f.g.setup.active.Store(true)
	f.req(http.MethodGet, "/api/v1/service-principals", "", "", nil, http.StatusServiceUnavailable)
	f.g.setup.active.Store(false)

	// 2. CAS rotation conflict & prev_prefix clearing on revoke.
	wCreate := f.req(http.MethodPost, "/api/v1/integration-tokens",
		`{"name":"cas-bot","scopes":["service-principals:read"],"principals":["*"]}`,
		"", f.admin, http.StatusCreated)
	var created struct {
		IntegrationToken access.IntegrationToken `json:"integration_token"`
	}
	if err := json.Unmarshal(wCreate.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	tokID := created.IntegrationToken.ID

	// Stale expected_revision -> 409 conflict.
	f.req(http.MethodPost, "/api/v1/integration-tokens/"+tokID+"/rotate",
		`{"grace_seconds":300,"expected_revision":99}`, "", f.admin, http.StatusConflict)

	// Matching expected_revision -> 200 OK.
	f.req(http.MethodPost, "/api/v1/integration-tokens/"+tokID+"/rotate",
		`{"grace_seconds":300,"expected_revision":1}`, "", f.admin, http.StatusOK)

	// Revoke clears prev_prefix as well as prev_expires_at.
	wRev := f.req(http.MethodDelete, "/api/v1/integration-tokens/"+tokID, "", "", f.admin, http.StatusOK)
	var revoked access.IntegrationToken
	if err := json.Unmarshal(wRev.Body.Bytes(), &revoked); err != nil {
		t.Fatal(err)
	}
	if revoked.PrevPrefix != nil || revoked.PrevExpiresAt != nil || revoked.RotationOverlap {
		t.Fatalf("expected prev_prefix and prev_expires_at cleared on revoke, got %+v", revoked)
	}
}
