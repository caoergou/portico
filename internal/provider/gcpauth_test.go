package provider

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

type gcpTestFixture struct {
	saJSON      string
	publicKey   *rsa.PublicKey
	clientEmail string
	keyID       string
}

// Share only the immutable encoding. Each fixture gets its own verification key.
var sharedGCPTestKey = sync.OnceValues(generateGCPTestKey)

func generateGCPTestKey() (string, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	return string(der), err
}

func newGCPTestFixture(t *testing.T, email string) gcpTestFixture {
	t.Helper()
	der, err := sharedGCPTestKey()
	if err != nil {
		t.Fatal(err)
	}
	return gcpFixtureWithKey(t, email, der)
}

func gcpFixtureWithKey(t *testing.T, email, der string) gcpTestFixture {
	t.Helper()
	key, err := x509.ParsePKCS8PrivateKey([]byte(der))
	if err != nil {
		t.Fatal(err)
	}
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte(der)}))
	sa := map[string]string{
		"type":           "service_account",
		"project_id":     "test-project-123456",
		"private_key_id": "kid-" + email,
		"private_key":    pemKey,
		"client_email":   email,
		"token_uri":      "https://oauth2.googleapis.com/token",
	}
	raw, err := json.Marshal(sa)
	if err != nil {
		t.Fatal(err)
	}
	return gcpTestFixture{saJSON: string(raw), publicKey: &key.(*rsa.PrivateKey).PublicKey, clientEmail: email, keyID: sa["private_key_id"]}
}

func resetGCPTokenState(t *testing.T) {
	t.Helper()
	reset := func() {
		gcpTokenCache.Lock()
		gcpTokenCache.entries = make(map[string]gcpTokenEntry)
		gcpTokenCache.Unlock()
		gcpTokenFlights.Lock()
		gcpTokenFlights.calls = make(map[string]*gcpTokenFlight)
		gcpTokenFlights.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// oauthMockTransport 断言 token 请求只发往固定官方源，再转发到本地 httptest 端点。
func oauthMockTransport(t *testing.T, srv *httptest.Server, hits *atomic.Int32) Transport {
	t.Helper()
	return func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
		if req.URL.String() != gcpOAuthTokenURL {
			return nil, fmt.Errorf("token request left the official origin: %s", req.URL)
		}
		if req.Method != http.MethodPost || req.Header.Get("Authorization") != "" {
			return nil, fmt.Errorf("token request must be an unauthenticated POST")
		}
		if m.Secret("api_key") != "" {
			return nil, fmt.Errorf("token request manifest must not carry an upstream credential")
		}
		hits.Add(1)
		body, err := io.ReadAll(io.LimitReader(req.Body, 1<<20))
		if err != nil {
			return nil, err
		}
		loopback, err := http.NewRequestWithContext(req.Context(), req.Method, srv.URL, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		loopback.Header = req.Header.Clone()
		return srv.Client().Do(loopback)
	}
}

// verifyGCPAssertion 返回错误而非 t.Fatal，因为它在 httptest 处理协程中被调用。
func verifyGCPAssertion(assertion string, fixture gcpTestFixture) error {
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		return fmt.Errorf("assertion is not a JWS: %d parts", len(parts))
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return err
	}
	var header map[string]string
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		return err
	}
	if header["alg"] != "RS256" || header["typ"] != "JWT" || header["kid"] != fixture.keyID {
		return fmt.Errorf("unexpected JWT header: %v", header)
	}
	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return err
	}
	var claims struct {
		Iss   string `json:"iss"`
		Scope string `json:"scope"`
		Aud   string `json:"aud"`
		Iat   int64  `json:"iat"`
		Exp   int64  `json:"exp"`
	}
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		return err
	}
	if claims.Iss != fixture.clientEmail || claims.Scope != gcpCloudPlatformScope || claims.Aud != gcpOAuthTokenURL {
		return fmt.Errorf("unexpected JWT claims: %+v", claims)
	}
	if claims.Exp-claims.Iat != int64(gcpAssertionLifetime/time.Second) {
		return fmt.Errorf("assertion lifetime = %ds; want 3600s", claims.Exp-claims.Iat)
	}
	now := time.Now().Unix()
	if claims.Iat > now+5 || claims.Exp < now {
		return fmt.Errorf("assertion window invalid: iat=%d exp=%d now=%d", claims.Iat, claims.Exp, now)
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(fixture.publicKey, crypto.SHA256, digest[:], signature); err != nil {
		return fmt.Errorf("assertion signature invalid: %w", err)
	}
	return nil
}

func gcpTokenServer(t *testing.T, fixture gcpTestFixture, status int, response string, delay time.Duration) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if delay > 0 {
			time.Sleep(delay)
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("unexpected token request: %s %s", r.Method, r.Header.Get("Content-Type"))
		}
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Errorf("unexpected grant_type: %q", r.PostForm.Get("grant_type"))
		}
		if err := verifyGCPAssertion(r.PostForm.Get("assertion"), fixture); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestServiceAccountTokenExchangesSignedAssertionAndCaches(t *testing.T) {
	resetGCPTokenState(t)
	fixture := newGCPTestFixture(t, "cache-hit@test-project.iam.gserviceaccount.com")
	var hits atomic.Int32
	srv := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"test-token-1","token_type":"Bearer","expires_in":3600}`, 0)
	do := oauthMockTransport(t, srv, &hits)
	channel := &manifest.Manifest{ProxyProfile: "direct"}
	for i := 0; i < 3; i++ {
		token, err := ServiceAccountToken(context.Background(), fixture.saJSON, channel, do)
		if err != nil || token != "test-token-1" {
			t.Fatalf("call %d: token=%q err=%v", i, token, err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("cache hits re-exchanged the token: %d exchanges", hits.Load())
	}
}

func TestServiceAccountTokenRefreshesWhenExpired(t *testing.T) {
	resetGCPTokenState(t)
	fixture := newGCPTestFixture(t, "expired@test-project.iam.gserviceaccount.com")
	var hits atomic.Int32
	srv := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"short-lived-token","token_type":"Bearer","expires_in":1}`, 0)
	do := oauthMockTransport(t, srv, &hits)
	for i := 0; i < 2; i++ {
		if _, err := ServiceAccountToken(context.Background(), fixture.saJSON, nil, do); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("expired token was not re-exchanged: %d exchanges", hits.Load())
	}
}

func TestServiceAccountTokenRefreshMarginAppliesEarly(t *testing.T) {
	resetGCPTokenState(t)
	original := gcpTokenRefreshMargin
	gcpTokenRefreshMargin = time.Hour
	t.Cleanup(func() { gcpTokenRefreshMargin = original })
	fixture := newGCPTestFixture(t, "margin@test-project.iam.gserviceaccount.com")
	var hits atomic.Int32
	srv := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"margin-token","token_type":"Bearer","expires_in":3600}`, 0)
	do := oauthMockTransport(t, srv, &hits)
	for i := 0; i < 2; i++ {
		if _, err := ServiceAccountToken(context.Background(), fixture.saJSON, nil, do); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() != 2 {
		t.Fatalf("refresh margin did not force an early re-exchange: %d exchanges", hits.Load())
	}
}

func TestServiceAccountTokenRejectsInvalidCredentials(t *testing.T) {
	resetGCPTokenState(t)
	fixture := newGCPTestFixture(t, "invalid@test-project.iam.gserviceaccount.com")
	var hits atomic.Int32
	srv := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"never","token_type":"Bearer","expires_in":3600}`, 0)
	do := oauthMockTransport(t, srv, &hits)
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecDER, err := x509.MarshalPKCS8PrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	ecPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: ecDER}))
	for _, credential := range []string{
		"",
		"ya29.plain-access-token",
		"{",
		"{not json",
		`{"type":"authorized_user","client_email":"x@y.z","private_key":"k"}`,
		`{"type":"service_account","client_email":"","private_key":"k"}`,
		`{"type":"service_account","client_email":"x@y.z","private_key":""}`,
		`{"type":"service_account","client_email":"x@y.z","private_key":"not-a-pem"}`,
		fmt.Sprintf(`{"type":"service_account","client_email":"x@y.z","private_key":%q}`, ecPEM),
	} {
		if _, err := ServiceAccountToken(context.Background(), credential, nil, do); !errors.Is(err, ErrServiceAccountCredential) {
			t.Errorf("credential %.40q: got %v; want ErrServiceAccountCredential", credential, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid credentials reached the token endpoint %d times", hits.Load())
	}
}

func TestServiceAccountTokenEndpointFailuresAreNotCached(t *testing.T) {
	fixture := newGCPTestFixture(t, "failure@test-project.iam.gserviceaccount.com")
	for _, response := range []struct {
		status int
		body   string
	}{
		{http.StatusBadRequest, `{"error":"invalid_grant"}`},
		{http.StatusOK, `not json`},
		{http.StatusOK, `{"token_type":"Bearer","expires_in":3600}`},
		{http.StatusOK, `{"access_token":"tok","token_type":"MAC","expires_in":3600}`},
		{http.StatusOK, `{"access_token":"tok","token_type":"Bearer","expires_in":0}`},
		{http.StatusOK, `{"access_token":"` + strings.Repeat("a", 5000) + `","token_type":"Bearer","expires_in":3600}`},
	} {
		resetGCPTokenState(t)
		var hits atomic.Int32
		srv := gcpTokenServer(t, fixture, response.status, response.body, 0)
		do := oauthMockTransport(t, srv, &hits)
		if _, err := ServiceAccountToken(context.Background(), fixture.saJSON, nil, do); !errors.Is(err, ErrServiceAccountToken) {
			t.Errorf("status %d body %.40q: got %v; want ErrServiceAccountToken", response.status, response.body, err)
		}
		srv.Close()
		var goodHits atomic.Int32
		good := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"recovered-token","token_type":"Bearer","expires_in":3600}`, 0)
		token, err := ServiceAccountToken(context.Background(), fixture.saJSON, nil, oauthMockTransport(t, good, &goodHits))
		if err != nil || token != "recovered-token" || goodHits.Load() != 1 {
			t.Fatalf("failure was cached: token=%q err=%v hits=%d", token, err, goodHits.Load())
		}
		good.Close()
	}
}

func TestServiceAccountTokenPinsOfficialOriginDespiteTokenURI(t *testing.T) {
	resetGCPTokenState(t)
	fixture := newGCPTestFixture(t, "pin@test-project.iam.gserviceaccount.com")
	var sa map[string]string
	if err := json.Unmarshal([]byte(fixture.saJSON), &sa); err != nil {
		t.Fatal(err)
	}
	sa["token_uri"] = "https://evil.example.invalid/token"
	raw, err := json.Marshal(sa)
	if err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	srv := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"pinned-token","token_type":"Bearer","expires_in":3600}`, 0)
	token, err := ServiceAccountToken(context.Background(), string(raw), nil, oauthMockTransport(t, srv, &hits))
	if err != nil || token != "pinned-token" || hits.Load() != 1 {
		t.Fatalf("token_uri hijack: token=%q err=%v hits=%d", token, err, hits.Load())
	}
}

func TestServiceAccountTokenCacheIsolatedPerKey(t *testing.T) {
	resetGCPTokenState(t)
	first := newGCPTestFixture(t, "first@test-project.iam.gserviceaccount.com")
	secondKey, err := generateGCPTestKey()
	if err != nil {
		t.Fatal(err)
	}
	second := gcpFixtureWithKey(t, "second@test-project.iam.gserviceaccount.com", secondKey)
	if first.publicKey.Equal(second.publicKey) {
		t.Fatal("cache isolation requires two distinct signing keys")
	}
	var firstHits, secondHits atomic.Int32
	firstSrv := gcpTokenServer(t, first, http.StatusOK, `{"access_token":"first-token","token_type":"Bearer","expires_in":3600}`, 0)
	secondSrv := gcpTokenServer(t, second, http.StatusOK, `{"access_token":"second-token","token_type":"Bearer","expires_in":3600}`, 0)
	token, err := ServiceAccountToken(context.Background(), first.saJSON, nil, oauthMockTransport(t, firstSrv, &firstHits))
	if err != nil || token != "first-token" {
		t.Fatal(err)
	}
	token, err = ServiceAccountToken(context.Background(), second.saJSON, nil, oauthMockTransport(t, secondSrv, &secondHits))
	if err != nil || token != "second-token" {
		t.Fatal(err)
	}
	if firstHits.Load() != 1 || secondHits.Load() != 1 {
		t.Fatalf("cache leaked across service accounts: %d/%d", firstHits.Load(), secondHits.Load())
	}
}

func TestServiceAccountTokenConcurrentSingleFlight(t *testing.T) {
	resetGCPTokenState(t)
	fixture := newGCPTestFixture(t, "flight@test-project.iam.gserviceaccount.com")
	var hits atomic.Int32
	srv := gcpTokenServer(t, fixture, http.StatusOK, `{"access_token":"flight-token","token_type":"Bearer","expires_in":3600}`, 50*time.Millisecond)
	do := oauthMockTransport(t, srv, &hits)
	var wg sync.WaitGroup
	tokens := make([]string, 8)
	errs := make([]error, 8)
	for i := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tokens[i], errs[i] = ServiceAccountToken(context.Background(), fixture.saJSON, nil, do)
		}()
	}
	wg.Wait()
	for i := range tokens {
		if errs[i] != nil || tokens[i] != "flight-token" {
			t.Fatalf("goroutine %d: token=%q err=%v", i, tokens[i], errs[i])
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("concurrent misses exchanged %d times; want 1", hits.Load())
	}
}

func TestIsServiceAccountJSON(t *testing.T) {
	fixture := newGCPTestFixture(t, "detect@test-project.iam.gserviceaccount.com")
	if !IsServiceAccountJSON(fixture.saJSON) || !IsServiceAccountJSON("  "+fixture.saJSON+"\n") {
		t.Fatal("valid service account JSON not detected")
	}
	for _, credential := range []string{"", "ya29.token", "{", "{bad", `{"type":"authorized_user"}`} {
		if IsServiceAccountJSON(credential) {
			t.Errorf("non-service-account credential detected as JSON key: %.40q", credential)
		}
	}
}
