package model

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/provider"
)

const (
	bedrockTestURL        = "https://bedrock-runtime.us-east-1.amazonaws.com/openai/v1/chat/completions"
	bedrockCatalogTestURL = "https://bedrock.us-east-1.amazonaws.com/foundation-models"
	vertexTestURL         = "https://us-central1-aiplatform.googleapis.com/v1/projects/test-project-123456/locations/us-central1/endpoints/openapi/chat/completions"
)

func credentialManifest(credential string) *manifest.Manifest {
	return &manifest.Manifest{
		ID:           "credential-hook-test",
		ProxyProfile: "direct",
		SecretFunc:   func(field string) string { return credential },
	}
}

var vertexTestKeyPEM = sync.OnceValues(func() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), nil
})

// vertexServiceAccountFixture 生成测试专用 RSA 服务账号 JSON（非真实凭证）。
func vertexServiceAccountFixture(t *testing.T, email string) string {
	t.Helper()
	key, err := vertexTestKeyPEM()
	if err != nil {
		t.Fatal(err)
	}
	sa := map[string]string{
		"type":           "service_account",
		"project_id":     "test-project-123456",
		"private_key_id": "test-kid",
		"private_key":    key,
		"client_email":   email,
		"token_uri":      "https://oauth2.googleapis.com/token",
		// The provider caches tokens by the full JSON across runs of go test -count.
		"client_id": rand.Text(),
	}
	raw, err := json.Marshal(sa)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// mockOAuthEndpoint 用本地 httptest 模拟官方 token 端点，并统计换取次数。
func mockOAuthEndpoint(t *testing.T, hits *atomic.Int32, token string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Method != http.MethodPost {
			t.Errorf("token endpoint received %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"`+token+`","token_type":"Bearer","expires_in":3600}`)
	}))
	t.Cleanup(srv.Close)
	original := credentialTokenTransport
	credentialTokenTransport = func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://oauth2.googleapis.com/token" {
			return nil, errors.New("token request left the official origin")
		}
		body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		loopback, err := http.NewRequestWithContext(req.Context(), req.Method, srv.URL, strings.NewReader(string(body)))
		if err != nil {
			return nil, err
		}
		loopback.Header = req.Header.Clone()
		return srv.Client().Do(loopback)
	}
	t.Cleanup(func() { credentialTokenTransport = original })
}

func TestApplyUpstreamCredentialBedrockUsesBearer(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, bedrockTestURL, nil)
	if err := applyUpstreamCredential(credentialManifest("bedrock-test-key"), req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer bedrock-test-key" {
		t.Fatalf("bedrock Authorization = %q", got)
	}
}

func TestApplyUpstreamCredentialVertexExchangesServiceAccountAndCaches(t *testing.T) {
	var hits atomic.Int32
	mockOAuthEndpoint(t, &hits, "vertex-access-token")
	sa := vertexServiceAccountFixture(t, "{{EMAIL_bzjw4q6d}}")
	m := credentialManifest(sa)
	for i := 0; i < 2; i++ {
		req, _ := http.NewRequest(http.MethodPost, vertexTestURL, nil)
		if err := applyUpstreamCredential(m, req); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer vertex-access-token" {
			t.Fatalf("vertex Authorization = %q; want the exchanged OAuth token", got)
		}
		if strings.Contains(req.Header.Get("Authorization"), "private_key") {
			t.Fatal("service account JSON leaked into the Authorization header")
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("cache hit re-exchanged the token: %d exchanges", hits.Load())
	}
}

func TestApplyUpstreamCredentialVertexPlainTokenPassesThrough(t *testing.T) {
	var hits atomic.Int32
	mockOAuthEndpoint(t, &hits, "never-used")
	req, _ := http.NewRequest(http.MethodPost, vertexTestURL, nil)
	if err := applyUpstreamCredential(credentialManifest("ya29.already-an-access-token"), req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer ya29.already-an-access-token" {
		t.Fatalf("vertex plain token Authorization = %q", got)
	}
	if hits.Load() != 0 {
		t.Fatalf("plain token triggered %d token exchanges", hits.Load())
	}
}

func TestApplyUpstreamCredentialVertexMalformedJSONFailsClosed(t *testing.T) {
	var hits atomic.Int32
	mockOAuthEndpoint(t, &hits, "never-used")
	for _, credential := range []string{"{", "{not json", `{"type":"authorized_user"}`} {
		req, _ := http.NewRequest(http.MethodPost, vertexTestURL, nil)
		req.Header.Set("Authorization", "Bearer caller-marker")
		err := applyUpstreamCredential(credentialManifest(credential), req)
		if !errors.Is(err, provider.ErrServiceAccountCredential) {
			t.Errorf("credential %.30q: got %v; want ErrServiceAccountCredential", credential, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("malformed credentials reached the token endpoint %d times", hits.Load())
	}
}

func TestApplyUpstreamCredentialBedrockMalformedIAMFailsClosed(t *testing.T) {
	asia := "ASIA" + strings.Repeat("Z", 16)
	for _, credential := range []string{"{", `{"access_key_id":"only-id"}`, asia + ":missing-session-token"} {
		req, _ := http.NewRequest(http.MethodPost, bedrockTestURL, nil)
		err := applyUpstreamCredential(credentialManifest(credential), req)
		if !errors.Is(err, provider.ErrAWSIAMCredential) {
			t.Errorf("credential %.30q: got %v; want ErrAWSIAMCredential", credential, err)
		}
	}
}

func TestApplyUpstreamCredentialLeavesOtherSuppliersUntouched(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, "https://api.openai.com/v1/chat/completions", nil)
	req.Header.Set("Authorization", "Bearer caller-set")
	if err := applyUpstreamCredential(credentialManifest("openai-test-key"), req); err != nil {
		t.Fatal(err)
	}
	if got := req.Header.Get("Authorization"); got != "Bearer caller-set" {
		t.Fatalf("non-cloud supplier header rewritten: %q", got)
	}
	azureReq, _ := http.NewRequest(http.MethodPost, "https://my-res.openai.azure.com/openai/v1/chat/completions", nil)
	azureReq.Header.Set("api-key", "azure-test-key")
	if err := applyUpstreamCredential(credentialManifest("azure-test-key"), azureReq); err != nil {
		t.Fatal(err)
	}
	if azureReq.Header.Get("api-key") != "azure-test-key" || azureReq.Header.Get("Authorization") != "" {
		t.Fatal("azure api-key path changed")
	}
}

func TestApplyUpstreamCredentialNilAndEmpty(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPost, vertexTestURL, nil)
	if err := applyUpstreamCredential(nil, req); err != nil {
		t.Fatal(err)
	}
	if err := applyUpstreamCredential(credentialManifest(""), req); err != nil {
		t.Fatal(err)
	}
	if req.Header.Get("Authorization") != "" {
		t.Fatal("empty credential set an Authorization header")
	}
}

func TestDoChannelRequestVertexMalformedCredentialFailsBeforeEgress(t *testing.T) {
	originalLookup := lookupEgressIPs
	lookupEgressIPs = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	t.Cleanup(func() { lookupEgressIPs = originalLookup })
	req, _ := http.NewRequest(http.MethodPost, vertexTestURL, nil)
	_, err := DoChannelRequest(credentialManifest("{broken-json"), req)
	if !errors.Is(err, provider.ErrServiceAccountCredential) {
		t.Fatalf("DoChannelRequest did not fail closed on a malformed service account: %v", err)
	}
}

// redirectEgressToLoopback 把 direct profile 的实际拨号重定向到本地 TLS 上游，
// 使官方主机名的完整出站路径（清洗→鉴权钩子→传输）可以在零真实网络下被断言。
func redirectEgressToLoopback(t *testing.T, srv *httptest.Server) {
	t.Helper()
	originalLookup := lookupEgressIPs
	lookupEgressIPs = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	t.Cleanup(func() { lookupEgressIPs = originalLookup })
	client, err := clientForProfile("direct")
	if err != nil {
		t.Fatal(err)
	}
	transport := client.Transport.(*http.Transport)
	originalDial := transport.DialContext
	originalTLS := transport.TLSClientConfig
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	t.Cleanup(func() {
		transport.DialContext = originalDial
		transport.TLSClientConfig = originalTLS
	})
}

func TestDoChannelRequestVertexSendsExchangedToken(t *testing.T) {
	var hits atomic.Int32
	mockOAuthEndpoint(t, &hits, "vertex-wiring-token")
	var gotAuth atomic.Value
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-test","choices":[]}`)
	}))
	t.Cleanup(upstream.Close)
	redirectEgressToLoopback(t, upstream)
	sa := vertexServiceAccountFixture(t, "{{EMAIL_d4f2q55m}}")
	req, _ := http.NewRequest(http.MethodPost, vertexTestURL, strings.NewReader(`{"model":"google/gemini-3.1-pro-preview"}`))
	resp, err := DoChannelRequest(credentialManifest(sa), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upstream status = %d", resp.StatusCode)
	}
	if got := gotAuth.Load().(string); got != "Bearer vertex-wiring-token" {
		t.Fatalf("outbound Authorization = %q; want the exchanged OAuth token", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected exactly one token exchange, got %d", hits.Load())
	}
}

func TestDoChannelRequestBedrockSendsBearerKey(t *testing.T) {
	var gotAuth atomic.Value
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-test","choices":[]}`)
	}))
	t.Cleanup(upstream.Close)
	redirectEgressToLoopback(t, upstream)
	req, _ := http.NewRequest(http.MethodPost, bedrockTestURL, strings.NewReader(`{"model":"openai.gpt-oss-120b-1:0"}`))
	resp, err := DoChannelRequest(credentialManifest("bedrock-test-key"), req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := gotAuth.Load().(string); got != "Bearer bedrock-test-key" {
		t.Fatalf("outbound Authorization = %q; want the Bedrock API key", got)
	}
}

func TestDoChannelRequestBedrockSignsIAMOnRuntimeAndControlPlaneWithoutHeaderDrift(t *testing.T) {
	akid := "ASIA" + strings.Repeat("H", 16)
	const secret = "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"
	const sessionToken = "AQoDYXdzEJr//egress-session=="
	credJSON := `{"access_key_id":"` + akid + `","secret_access_key":"` + secret + `","session_token":"` + sessionToken + `"}`

	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifyWireSigV4OnServer(t, r, akid, secret, sessionToken, "us-east-1", "bedrock")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chatcmpl-sigv4","choices":[]}`)
	}))
	t.Cleanup(upstream.Close)
	redirectEgressToLoopback(t, upstream)

	// 1. Inference POST with payload to bedrock-runtime.us-east-1.amazonaws.com
	const payload = `{"model":"anthropic.claude-sonnet-4-6","messages":[{"role":"user","content":"hello"}]}`
	req, _ := http.NewRequest(http.MethodPost, bedrockTestURL, strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "strip=me")
	resp, err := DoChannelRequest(credentialManifest(credJSON), req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 2. Control-plane GET to bedrock.us-east-1.amazonaws.com
	catReq, _ := http.NewRequest(http.MethodGet, bedrockCatalogTestURL, nil)
	catResp, err := DoChannelRequest(credentialManifest(credJSON), catReq)
	if err != nil {
		t.Fatal(err)
	}
	catResp.Body.Close()
}

func verifyWireSigV4OnServer(t *testing.T, r *http.Request, akid, secret, sessionToken, region, service string) {
	t.Helper()
	if r.Header.Get("Cookie") != "" {
		t.Fatal("Cookie leaked past sanitizeOutboundRequest")
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		t.Fatalf("wire Authorization = %q", auth)
	}
	fields := map[string]string{}
	for _, part := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		fields[k] = v
	}
	amzDate := r.Header.Get("X-Amz-Date")
	dateStamp := amzDate[:8]
	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	if fields["Credential"] != akid+"/"+scope {
		t.Fatalf("wire Credential = %q", fields["Credential"])
	}
	if r.Header.Get("X-Amz-Security-Token") != sessionToken {
		t.Fatalf("wire X-Amz-Security-Token = %q", r.Header.Get("X-Amz-Security-Token"))
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	bodySum := sha256.Sum256(body)
	bodyHex := hex.EncodeToString(bodySum[:])
	if r.Header.Get("X-Amz-Content-Sha256") != bodyHex {
		t.Fatalf("wire X-Amz-Content-Sha256 = %q; want %q", r.Header.Get("X-Amz-Content-Sha256"), bodyHex)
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
	kSigning := mac(mac(mac(mac([]byte("AWS4"+secret), dateStamp), region), service), "aws4_request")
	if got, want := fields["Signature"], hex.EncodeToString(mac(kSigning, sts)); got != want {
		t.Fatalf("wire SigV4 mismatch: got %s, want %s\ncanonical:\n%s", got, want, canonReq)
	}
}

func TestSanitizeThenCredentialHookReplacesCallerHeader(t *testing.T) {
	var hits atomic.Int32
	mockOAuthEndpoint(t, &hits, "vertex-sanitize-token")
	sa := vertexServiceAccountFixture(t, "{{EMAIL_w43t2qjq}}")
	m := credentialManifest(sa)
	req, _ := http.NewRequest(http.MethodPost, vertexTestURL, nil)
	req.Header.Set("Authorization", "Bearer caller-marker")
	req.Header.Set("Cookie", "session=caller-marker")
	out := sanitizeOutboundRequest(m, req)
	if err := applyUpstreamCredential(m, out); err != nil {
		t.Fatal(err)
	}
	if got := out.Header.Get("Authorization"); got != "Bearer vertex-sanitize-token" {
		t.Fatalf("Authorization after sanitize+hook = %q", got)
	}
	if out.Header.Get("Cookie") != "" {
		t.Fatal("caller cookie survived sanitize")
	}
}
