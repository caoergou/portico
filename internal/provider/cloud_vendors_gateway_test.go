package provider_test

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/seal"
)

func TestCloudVendorPresetsListedInPortal(t *testing.T) {
	g := gateway.New(qwenTestConfig(), nil, nil, catalog.NewEmbedded())
	w := qwenRequest(g.Handler(), http.MethodGet, "/admin/api/channels", "Bearer FAKE-TEST-MARKER-admin", "")
	var data struct {
		Presets   []provider.Definition
		Protocols []struct {
			ID       string
			Examples []provider.Endpoint
		}
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil {
		t.Fatalf("could not read portal presets: HTTP %d", w.Code)
	}
	for _, id := range []string{"amazon-bedrock", "google-vertex"} {
		i := slices.IndexFunc(data.Presets, func(d provider.Definition) bool { return d.ID == id })
		if i < 0 {
			t.Fatalf("%s missing from portal presets", id)
		}
		preset := data.Presets[i]
		if preset.CredentialEnv != "" || !preset.ModelCatalog || len(preset.Deployments) == 0 || len(preset.Regions) == 0 {
			t.Errorf("%s preset shape wrong: %+v", id, preset)
		}
		for _, deployment := range preset.Deployments {
			if deployment.CredentialEnv != "" {
				t.Errorf("%s deployment exposes a shared credential env: %+v", id, deployment)
			}
		}
		found := false
		for _, protocol := range data.Protocols {
			if protocol.ID != "openai-chat" {
				continue
			}
			for _, example := range protocol.Examples {
				if example.Provider == preset.Name {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("%s missing from openai-chat protocol examples", id)
		}
	}
}

func TestCloudVendorModelCatalogFallback(t *testing.T) {
	g := gateway.New(qwenTestConfig(), nil, nil, catalog.NewEmbedded())
	for _, tc := range []struct {
		id        string
		wantModel string
	}{
		{"amazon-bedrock", "anthropic.claude-sonnet-4-6"},
		{"google-vertex", "gemini-3.1-pro-preview"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			w := qwenRequest(g.Handler(), http.MethodPost, "/admin/api/provider-models/"+tc.id, "Bearer FAKE-TEST-MARKER-admin", `{"proxy":"direct"}`)
			var data struct {
				Models     []string `json:"models"`
				Truncated  bool     `json:"truncated"`
				ModelCards []struct {
					ID                  string `json:"id"`
					ProviderID          string `json:"provider_id"`
					RecommendedProtocol string `json:"recommended_protocol"`
				} `json:"model_cards"`
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil {
				t.Fatalf("catalog fallback for %s: HTTP %d: %s", tc.id, w.Code, w.Body)
			}
			if len(data.Models) == 0 || len(data.ModelCards) != len(data.Models) {
				t.Fatalf("%s fallback returned no models: %+v", tc.id, data)
			}
			if !slices.Contains(data.Models, tc.wantModel) {
				t.Errorf("%s fallback missing %q", tc.id, tc.wantModel)
			}
			for _, card := range data.ModelCards {
				if card.ProviderID != tc.id || card.RecommendedProtocol != "openai-chat" {
					t.Errorf("%s card wrong: %+v", tc.id, card)
				}
			}
		})
	}
}

func TestCloudVendorCatalogOverrideRequiresCredential(t *testing.T) {
	g := gateway.New(qwenTestConfig(), nil, nil, catalog.NewEmbedded())
	for _, tc := range []struct{ id, base string }{
		{"amazon-bedrock", "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"},
		{"google-vertex", "https://us-central1-aiplatform.googleapis.com/v1/projects/test-project-123456/locations/us-central1/endpoints/openapi"},
	} {
		body := `{"proxy":"direct","base_url":"` + tc.base + `"}`
		w := qwenRequest(g.Handler(), http.MethodPost, "/admin/api/provider-models/"+tc.id, "Bearer FAKE-TEST-MARKER-admin", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s override without credential should return HTTP 400: HTTP %d: %s", tc.id, w.Code, w.Body)
		}
	}
}

func setGatewayTestSealKey(t *testing.T) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 7)
	}
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(key))
}

func newGatewayTestEnv(t *testing.T) *gateway.Gateway {
	t.Helper()
	setGatewayTestSealKey(t)
	g := gateway.New(qwenTestConfig(), nil, nil, catalog.NewEmbedded())
	if err := g.Access.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	var err error
	g.Ledger, err = meter.NewWithStore(g.Access.SQLiteStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		g.Bus.Wait()
		_ = g.Ledger.Close()
		_ = g.Access.Close()
	})
	return g
}

func verifyGatewayWireSigV4(t *testing.T, r *http.Request, akid, secret, sessionToken, wantRegion, wantService string) []byte {
	t.Helper()
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		t.Fatalf("expected SigV4 Authorization, got %q", auth)
	}
	fields := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		fields[k] = v
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if len(amzDate) < 8 {
		t.Fatalf("missing X-Amz-Date: %q", amzDate)
	}
	dateStamp := amzDate[:8]
	scope := dateStamp + "/" + wantRegion + "/" + wantService + "/aws4_request"
	if fields["Credential"] != akid+"/"+scope {
		t.Fatalf("Credential = %q; want %q", fields["Credential"], akid+"/"+scope)
	}
	if r.Header.Get("X-Amz-Security-Token") != sessionToken {
		t.Fatalf("X-Amz-Security-Token = %q; want %q", r.Header.Get("X-Amz-Security-Token"), sessionToken)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	bodySum := sha256.Sum256(body)
	bodyHex := hex.EncodeToString(bodySum[:])
	if r.Header.Get("X-Amz-Content-Sha256") != bodyHex {
		t.Fatalf("X-Amz-Content-Sha256 = %q; want %q", r.Header.Get("X-Amz-Content-Sha256"), bodyHex)
	}
	var canonHeaders strings.Builder
	for _, h := range strings.Split(fields["SignedHeaders"], ";") {
		var val string
		if h == "host" {
			val = r.Host
		} else {
			val = strings.Join(r.Header.Values(h), ",")
		}
		canonHeaders.WriteString(h + ":" + strings.TrimSpace(val) + "\n")
	}
	canonReq := strings.Join([]string{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, canonHeaders.String(), fields["SignedHeaders"], bodyHex}, "\n")
	reqSum := sha256.Sum256([]byte(canonReq))
	sts := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(reqSum[:])}, "\n")
	mac := func(k []byte, s string) []byte {
		m := hmac.New(sha256.New, k)
		_, _ = m.Write([]byte(s))
		return m.Sum(nil)
	}
	kSigning := mac(mac(mac(mac([]byte("AWS4"+secret), dateStamp), wantRegion), wantService), "aws4_request")
	if got, want := fields["Signature"], hex.EncodeToString(mac(kSigning, sts)); got != want {
		t.Fatalf("SigV4 signature mismatch on %s %s: got %s, want %s\ncanonical:\n%s", r.Method, r.URL, got, want, canonReq)
	}
	return body
}

func TestGatewayBedrockIAMLiveCatalogSyncProbeAndSigV4Inference(t *testing.T) {
	akid := "ASIA" + strings.Repeat("J", 16)
	const secret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	const sessionToken = "AQoDYXdzEJr//gateway-e2e-session=="
	iamJSON, _ := json.Marshal(map[string]string{
		"access_key_id":     akid,
		"secret_access_key": secret,
		"session_token":     sessionToken,
	})

	var fmHits, ipHits, chatHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := verifyGatewayWireSigV4(t, r, akid, secret, sessionToken, "us-east-1", "bedrock")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Host == "bedrock.us-east-1.amazonaws.com" && r.URL.Path == "/foundation-models":
			fmHits.Add(1)
			_, _ = io.WriteString(w, `{"modelSummaries":[{"modelId":"anthropic.claude-sonnet-4-6","modelName":"Claude Sonnet 4.6","inputModalities":["TEXT"],"outputModalities":["TEXT"],"inferenceTypesSupported":["ON_DEMAND"],"modelLifecycle":{"status":"ACTIVE"}}]}`)
		case r.Host == "bedrock.us-east-1.amazonaws.com" && r.URL.Path == "/inference-profiles":
			ipHits.Add(1)
			_, _ = io.WriteString(w, `{"inferenceProfileSummaries":[{"inferenceProfileId":"us.anthropic.claude-sonnet-4-6","inferenceProfileName":"US Claude Sonnet 4.6","status":"ACTIVE"}]}`)
		case r.Host == "bedrock-runtime.us-east-1.amazonaws.com" && r.URL.Path == "/openai/v1/chat/completions":
			chatHits.Add(1)
			if !strings.Contains(string(body), `"anthropic.claude-sonnet-4-6"`) {
				t.Errorf("unexpected inference body: %s", body)
			}
			_, _ = io.WriteString(w, `{"id":"chatcmpl-bedrock-1","object":"chat.completion","model":"anthropic.claude-sonnet-4-6","choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`)
		default:
			t.Fatalf("unexpected request host=%s path=%s", r.Host, r.URL.Path)
		}
	}))
	t.Cleanup(upstream.Close)
	restore := model.RedirectDirectEgressForTest(upstream.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	t.Cleanup(restore)

	g := newGatewayTestEnv(t)
	h := g.Handler()
	const adminAuth = "Bearer FAKE-TEST-MARKER-admin"
	const bedrockRuntimeBase = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1"

	// Refuses IAM JSON on a non-Bedrock provider.
	badConnBody, _ := json.Marshal(map[string]any{
		"id": "wrong-provider", "name": "Wrong", "provider": "openai", "base_url": "https://api.openai.com/v1",
		"proxy": "direct", "api_key": string(iamJSON), "deployments": []any{},
	})
	if w := qwenRequest(h, http.MethodPost, "/admin/api/connections", adminAuth, string(badConnBody)); w.Code != http.StatusBadRequest {
		t.Fatalf("expected non-Bedrock provider to reject IAM JSON, got HTTP %d: %s", w.Code, w.Body)
	}

	// 1. Add Bedrock connection with IAM credentials.
	createBody, _ := json.Marshal(map[string]any{
		"id":          "bedrock-prod",
		"name":        "AWS Bedrock Prod",
		"provider":    "amazon-bedrock",
		"base_url":    bedrockRuntimeBase,
		"proxy":       "direct",
		"api_key":     string(iamJSON),
		"deployments": []any{},
	})
	wCreate := qwenRequest(h, http.MethodPost, "/admin/api/connections", adminAuth, string(createBody))
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create bedrock connection: HTTP %d: %s", wCreate.Code, wCreate.Body)
	}
	if strings.Contains(wCreate.Body.String(), secret) || strings.Contains(wCreate.Body.String(), sessionToken) {
		t.Fatal("connection response leaked IAM secret or session token")
	}

	// 2. List live models using saved connection_id (paired bedrock-runtime -> bedrock control plane in us-east-1).
	wModels := qwenRequest(h, http.MethodPost, "/admin/api/provider-models/amazon-bedrock", adminAuth,
		`{"proxy":"direct","connection_id":"bedrock-prod"}`)
	if wModels.Code != http.StatusOK {
		t.Fatalf("provider-models with saved connection_id: HTTP %d: %s", wModels.Code, wModels.Body)
	}
	var catalogData struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(wModels.Body.Bytes(), &catalogData); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(catalogData.Models, []string{"anthropic.claude-sonnet-4-6", "us.anthropic.claude-sonnet-4-6"}) {
		t.Fatalf("unexpected live models: %v", catalogData.Models)
	}

	// Cross-region base_url override with us-east-1 connection_id must be rejected (origin guard).
	wCrossRegion := qwenRequest(h, http.MethodPost, "/admin/api/provider-models/amazon-bedrock", adminAuth,
		`{"proxy":"direct","connection_id":"bedrock-prod","base_url":"https://bedrock-runtime.us-west-2.amazonaws.com/openai/v1"}`)
	if wCrossRegion.Code != http.StatusBadRequest {
		t.Fatalf("expected cross-region override rejection, got HTTP %d: %s", wCrossRegion.Code, wCrossRegion.Body)
	}

	// 3. Sync connection upstream directory snapshot.
	wSync := qwenRequest(h, http.MethodPost, "/admin/api/connections/bedrock-prod/sync", adminAuth, `{}`)
	if wSync.Code != http.StatusOK {
		t.Fatalf("connection sync: HTTP %d: %s", wSync.Code, wSync.Body)
	}

	// 4. Batch-publish (probes via SigV4 and enables) then run member /v1/chat/completions inference signed with SigV4.
	wPublish := qwenRequest(h, http.MethodPost, "/admin/api/connections/bedrock-prod/publish", adminAuth,
		`{"models":["anthropic.claude-sonnet-4-6"],"revision":1}`)
	if wPublish.Code != http.StatusOK || !strings.Contains(wPublish.Body.String(), `"status": "enabled"`) {
		t.Fatalf("batch publish + probe: HTTP %d: %s", wPublish.Code, wPublish.Body)
	}
	wInfer := qwenRequest(h, http.MethodPost, "/v1/chat/completions", "Bearer FAKE-TEST-MARKER-member",
		`{"model":"anthropic.claude-sonnet-4-6","messages":[{"role":"user","content":"ping"}]}`)
	g.Bus.Wait()
	if wInfer.Code != http.StatusOK || !strings.Contains(wInfer.Body.String(), `"pong"`) {
		t.Fatalf("SigV4 inference failed: HTTP %d: %s", wInfer.Code, wInfer.Body)
	}
	if fmHits.Load() < 2 || ipHits.Load() < 2 || chatHits.Load() < 2 {
		t.Fatalf("expected catalog + probe + inference hits, got fm=%d ip=%d chat=%d", fmHits.Load(), ipHits.Load(), chatHits.Load())
	}
}

func TestGatewayVertexLiveModelCatalogOAuthAndPagination(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	saJSON, err := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "vertex-e2e-project",
		"private_key_id": "kid-1",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "vertex-e2e@vertex-e2e-project.iam.gserviceaccount.com",
		"token_uri":      "https://oauth2.googleapis.com/token",
	})
	if err != nil {
		t.Fatal(err)
	}

	var tokenHits, listHits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Host == "oauth2.googleapis.com" && r.URL.Path == "/token":
			tokenHits.Add(1)
			_, _ = io.WriteString(w, `{"access_token":"ya29.vertex-gateway-e2e","token_type":"Bearer","expires_in":3600}`)
		case r.Host == "us-central1-aiplatform.googleapis.com" && r.URL.Path == "/v1beta1/publishers/google/models":
			listHits.Add(1)
			if r.Header.Get("Authorization") != "Bearer ya29.vertex-gateway-e2e" {
				t.Fatalf("unexpected Vertex catalog Authorization: %q", r.Header.Get("Authorization"))
			}
			if r.URL.Query().Get("pageToken") == "" {
				_, _ = io.WriteString(w, `{"publisherModels":[{"name":"publishers/google/models/gemini-3-flash-preview"}],"nextPageToken":"p2"}`)
			} else {
				_, _ = io.WriteString(w, `{"publisherModels":[{"name":"publishers/google/models/gemini-3.1-pro-preview"}]}`)
			}
		default:
			t.Fatalf("unexpected request host=%s path=%s", r.Host, r.URL.Path)
		}
	}))
	t.Cleanup(upstream.Close)
	restore := model.RedirectDirectEgressForTest(upstream.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	t.Cleanup(restore)

	g := newGatewayTestEnv(t)
	h := g.Handler()
	const adminAuth = "Bearer FAKE-TEST-MARKER-admin"
	const vertexRegionalBase = "https://us-central1-aiplatform.googleapis.com/v1/projects/vertex-e2e-project/locations/us-central1/endpoints/openapi"

	createBody, _ := json.Marshal(map[string]any{
		"id":          "vertex-prod",
		"name":        "Vertex Prod",
		"provider":    "google-vertex",
		"base_url":    vertexRegionalBase,
		"proxy":       "direct",
		"api_key":     string(saJSON),
		"deployments": []any{},
	})
	if w := qwenRequest(h, http.MethodPost, "/admin/api/connections", adminAuth, string(createBody)); w.Code != http.StatusCreated {
		t.Fatalf("create vertex connection: HTTP %d: %s", w.Code, w.Body)
	}

	wModels := qwenRequest(h, http.MethodPost, "/admin/api/provider-models/google-vertex", adminAuth,
		`{"proxy":"direct","connection_id":"vertex-prod"}`)
	if wModels.Code != http.StatusOK {
		t.Fatalf("vertex provider-models: HTTP %d: %s", wModels.Code, wModels.Body)
	}
	var resp struct {
		Models     []string `json:"models"`
		ModelCards []struct {
			ID         string `json:"id"`
			ProviderID string `json:"provider_id"`
			Context    int    `json:"context"`
		} `json:"model_cards"`
	}
	if err := json.Unmarshal(wModels.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	wantModels := []string{"google/gemini-3-flash-preview", "google/gemini-3.1-pro-preview"}
	if !slices.Equal(resp.Models, wantModels) || len(resp.ModelCards) != 2 {
		t.Fatalf("unexpected vertex live models: %+v", resp)
	}
	if resp.ModelCards[0].ID != "google/gemini-3-flash-preview" || resp.ModelCards[0].ProviderID != "google-vertex" || resp.ModelCards[0].Context == 0 {
		t.Fatalf("expected google/gemini-3-flash-preview card enriched from google-vertex catalog, got %+v", resp.ModelCards[0])
	}
	if tokenHits.Load() != 1 || listHits.Load() != 2 {
		t.Fatalf("expected 1 OAuth exchange and 2 paginated list calls, got token=%d list=%d", tokenHits.Load(), listHits.Load())
	}
}
