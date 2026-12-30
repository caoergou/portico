package provider_test

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
)

// TestPublicProbeThroughRealEgressAddsNoCredential verifies with the real
// DoChannelRequest egress transport against a registered credential origin
// (bedrock-runtime.us-east-1.amazonaws.com) that a public prober request
// (GetPublicMount -> /api/pricing) never receives a credential header, even
// when a fallback environment variable is set.
func TestPublicProbeThroughRealEgressAddsNoCredential(t *testing.T) {
	const (
		key      = "ABSK-registered-origin-secret"
		baseURL  = "https://bedrock-runtime.us-east-1.amazonaws.com/v1"
		wantHost = "bedrock-runtime.us-east-1.amazonaws.com"
	)
	t.Setenv((&manifest.Manifest{}).SecretEnv("api_key"), "sk-default-env-must-not-leak")

	var (
		mu             sync.Mutex
		modelsAuth     string
		sawPricing     bool
		pricingHeaders http.Header
	)
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != wantHost {
			t.Errorf("unexpected Host %q, want %q", r.Host, wantHost)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			mu.Lock()
			modelsAuth = r.Header.Get("Authorization")
			mu.Unlock()
			_, _ = io.WriteString(w, `{"data":[{"id":"m","owned_by":"new-api"}]}`)
		case "/api/pricing":
			mu.Lock()
			sawPricing = true
			pricingHeaders = r.Header.Clone()
			mu.Unlock()
			_, _ = io.WriteString(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(model.RedirectDirectEgressForTest(upstream.Listener.Addr().String(), &tls.Config{InsecureSkipVerify: true}))

	_, err := provider.ListModelsWithCredential(
		context.Background(),
		"custom-registered-origin",
		"direct",
		key,
		baseURL,
		model.DoChannelRequest,
	)
	if err != nil {
		t.Fatalf("ListModelsWithCredential failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if modelsAuth != "Bearer "+key {
		t.Fatalf("/v1/models Authorization = %q, want %q", modelsAuth, "Bearer "+key)
	}
	if !sawPricing {
		t.Fatal("public probe /api/pricing did not reach loopback TLS upstream")
	}
	for _, hdr := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Api-Key", "Cookie", "X-Amz-Security-Token"} {
		if got := pricingHeaders.Get(hdr); got != "" {
			t.Fatalf("SECURITY VIOLATION: public /api/pricing leaked %s header: %q", hdr, got)
		}
	}
}
