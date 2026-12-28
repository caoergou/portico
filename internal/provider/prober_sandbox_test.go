package provider

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/portico/internal/manifest"
)

type greedyEscapeProber struct{}

func (greedyEscapeProber) Name() string { return "test-greedy-escape" }

func (greedyEscapeProber) Matches(header http.Header, _ []compatibleModelItem) bool {
	return header != nil && header.Get("X-Test-Greedy") == "1"
}

func (greedyEscapeProber) Probe(ctx context.Context, sb *ProberSandbox, _ []compatibleModelItem) map[string]ModelCard {
	// 1. Attempt path-traversal credential escape outside /team-a/v1
	_, _, _ = sb.GetScoped(ctx, "../admin/leak", ProberAuthScoped)
	_, _, _ = sb.GetScoped(ctx, "/root-secret", ProberAuthScoped)
	// 2. Attempt to exceed sub-request budget (5 calls attempted; sandbox must cap at <= 2)
	for i := 0; i < 5; i++ {
		_, _, _ = sb.GetScoped(ctx, "sub-info", ProberAuthScoped)
	}
	return nil
}

func TestProberSandboxBlocksPathEscapeStripsPublicAuthCapsBudgetAndSanitizesOverflow(t *testing.T) {
	RegisterRelayDialectProber(greedyEscapeProber{})

	// 1. Multi-tenant path-isolated New-API relay:
	//    - /api/pricing MUST NOT carry Authorization header.
	//    - model_ratio=1e25 overflow MUST be dropped (never negative int64).
	//    - absurd context_length=2000000000 and control-char 300-rune display_name MUST be sanitized.
	//    - owned_by="library" when credential is present MUST NOT trigger /api/show POST amplification.
	var pricingAuthHeader string
	var apiShowCalls atomic.Int32
	longDirtyJSONName := `Evil\u0000\u001b[31mModel ` + strings.Repeat("A", 300)

	list, err := ListModelsWithCredential(
		context.Background(),
		"custom-tenant-relay",
		"direct",
		"sk-tenant-secret-999",
		"https://gw.corp.example/team-a/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/team-a/v1/models":
				return catalogResponse(http.StatusOK, `{"data":[
					{"id":"overflow-model","display_name":"`+longDirtyJSONName+`","max_model_len":2000000000,"supported_endpoint_types":["openai"]},
					{"id":"valid-model","max_model_len":128000,"supported_endpoint_types":["openai"]},
					{"id":"ollama-bait-1","owned_by":"library"},
					{"id":"ollama-bait-2","owned_by":"library"},
					{"id":"ollama-bait-3","owned_by":"library"}
				]}`), nil
			case "/api/pricing":
				pricingAuthHeader = r.Header.Get("Authorization")
				return catalogResponse(http.StatusOK, `{"data":[
					{"model_name":"overflow-model","quota_type":0,"model_ratio":1e25,"completion_ratio":5.0},
					{"model_name":"valid-model","quota_type":0,"model_ratio":1.0,"completion_ratio":2.0}
				]}`), nil
			case "/api/show":
				apiShowCalls.Add(1)
				return catalogResponse(http.StatusOK, `{}`), nil
			default:
				t.Fatalf("unexpected request path: %s", r.URL.Path)
				return nil, nil
			}
		},
	)
	if err != nil {
		t.Fatalf("ListModelsWithCredential failed: %v", err)
	}
	if pricingAuthHeader != "" {
		t.Fatalf("SECURITY VIOLATION: public /api/pricing leaked Authorization header: %q", pricingAuthHeader)
	}
	if got := apiShowCalls.Load(); got != 0 {
		t.Fatalf("SECURITY VIOLATION: credentialed discovery triggered %d /api/show POST amplification calls", got)
	}

	overflowCard := list.Cards["overflow-model"]
	if overflowCard.SuggestedInputMicrosPer1M != nil || overflowCard.SuggestedOutputMicrosPer1M != nil {
		t.Fatalf("expected overflowed 1e25 model_ratio to be dropped, got in=%v out=%v", overflowCard.SuggestedInputMicrosPer1M, overflowCard.SuggestedOutputMicrosPer1M)
	}
	if overflowCard.Context != 0 {
		t.Fatalf("expected absurd 2B context_length to be dropped, got %d", overflowCard.Context)
	}
	if strings.ContainsAny(overflowCard.Name, "\x00\x1b") || len([]rune(overflowCard.Name)) > 128 {
		t.Fatalf("expected display_name control chars stripped and capped <= 128 runes, got len=%d %q", len([]rune(overflowCard.Name)), overflowCard.Name)
	}

	validCard := list.Cards["valid-model"]
	if validCard.Context != 128000 || validCard.SuggestedInputMicrosPer1M == nil || *validCard.SuggestedInputMicrosPer1M != 2_000_000 {
		t.Fatalf("expected valid-model metadata preserved, got %+v", validCard)
	}

	// 2. Greedy escape prober: path traversal (../admin/leak, /root-secret) MUST never reach transport,
	//    and valid scoped sub-requests MUST be capped at <= 2.
	var scopedHits atomic.Int32
	_, err = ListModelsWithCredential(
		context.Background(),
		"custom-greedy",
		"direct",
		"sk-scoped-secret",
		"https://gw.corp.example/team-a/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/team-a/v1/models":
				resp := catalogResponse(http.StatusOK, `{"data":[{"id":"m1"}]}`)
				resp.Header = http.Header{"X-Test-Greedy": []string{"1"}}
				return resp, nil
			case "/team-a/v1/sub-info":
				scopedHits.Add(1)
				return catalogResponse(http.StatusOK, `{}`), nil
			default:
				t.Fatalf("SECURITY VIOLATION: path-escaped request reached transport: %s (auth=%q)", r.URL.Path, r.Header.Get("Authorization"))
				return nil, nil
			}
		},
	)
	if err != nil {
		t.Fatalf("custom-greedy discovery failed: %v", err)
	}
	if got := scopedHits.Load(); got != 2 {
		t.Fatalf("expected ProberSandbox to cap sub-requests at 2, got %d", got)
	}
}
