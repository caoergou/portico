package provider

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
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
			case "/team-a/api/pricing":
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

// A relay mounted under a prefix keeps its price list under that prefix. The
// origin root belongs to another application there.
func TestNewAPIPriceListUnderPrefixAndPlaceholderRatio(t *testing.T) {
	var asked []string
	list, err := ListModelsWithCredential(context.Background(), "custom-prefixed-relay", "direct", "sk-prefixed-secret",
		"https://www.reseller.example/hub/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.Path)
			switch r.URL.Path {
			case "/hub/v1/models":
				return catalogResponse(http.StatusOK, `{"data":[{"id":"priced","supported_endpoint_types":["openai"]},{"id":"placeholder"},{"id":"placeholder-out"},{"id":"per-call"}]}`), nil
			case "/hub/api/pricing":
				assertPublicProbe(t, r, http.MethodGet)
				return catalogResponse(http.StatusOK, `{"data":[
					{"model_name":"priced","quota_type":0,"model_ratio":1.25,"completion_ratio":4},
					{"model_name":"placeholder","quota_type":0,"model_ratio":37.5,"completion_ratio":1},
					{"model_name":"placeholder-out","quota_type":0,"model_ratio":37.5,"completion_ratio":4},
					{"model_name":"per-call","quota_type":1,"model_ratio":0,"model_price":0.2}
				]}`), nil
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
				return catalogResponse(http.StatusNotFound, `{}`), nil
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/hub/v1/models", "/hub/api/pricing"}; !slices.Equal(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
	c := list.Cards["priced"]
	if c.SuggestedInputMicrosPer1M == nil || *c.SuggestedInputMicrosPer1M != 2_500_000 ||
		c.SuggestedOutputMicrosPer1M == nil || *c.SuggestedOutputMicrosPer1M != 10_000_000 || c.SuggestedRateSource != "newapi_pricing" {
		t.Fatalf("priced model: %+v", c)
	}
	for _, id := range []string{"placeholder", "placeholder-out", "per-call"} {
		if c := list.Cards[id]; c.SuggestedInputMicrosPer1M != nil || c.SuggestedOutputMicrosPer1M != nil || c.SuggestedRateSource != "" {
			t.Errorf("%s must stay unpriced, got %+v", id, c)
		}
	}
}

// The price list is asked once, under the relay's own mount. A list at the
// origin root belongs to whatever runs there, and a failed read must leave the
// sub-request of the next prober.
func TestNewAPIPriceListAsksOnlyTheRelayMount(t *testing.T) {
	const key = "sk-deep-secret"
	var asked []string
	list, err := ListModelsWithCredential(context.Background(), "custom-deep-relay", "direct", key,
		"https://gw.example/a/b/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.Path)
			switch r.URL.Path {
			case "/a/b/v1/models":
				return catalogResponse(http.StatusOK, `{"data":[{"id":"m","owned_by":"gpustack","supported_endpoint_types":["openai"]}]}`), nil
			case "/a/b/api/pricing":
				assertPublicProbe(t, r, http.MethodGet)
				return catalogResponse(http.StatusNotFound, `{}`), nil
			case "/a/b/v1/model-sets":
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Errorf("scoped request lost its credential")
				}
				return catalogResponse(http.StatusOK, `{"items":[{"name":"m","categories":["reranker"]}]}`), nil
			case "/api/pricing", "/a/api/pricing":
				t.Errorf("asked %s, outside the relay mount", r.URL.Path)
				return catalogResponse(http.StatusOK, `{"data":[{"model_name":"m","quota_type":0,"model_ratio":1,"completion_ratio":2}]}`), nil
			default:
				t.Errorf("unexpected request path: %s", r.URL.Path)
				return catalogResponse(http.StatusNotFound, `{}`), nil
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/a/b/v1/models", "/a/b/api/pricing", "/a/b/v1/model-sets"}; !slices.Equal(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
	c := list.Cards["m"]
	if c.SuggestedInputMicrosPer1M != nil || c.SuggestedRateSource != "" {
		t.Errorf("a price appeared without a price list: %+v", c)
	}
	if c.ModelType != "rerank" {
		t.Errorf("the next prober did not get its request: %+v", c)
	}
}

// Engines that serve a public path beside the API keep it under their mount too.
func TestPublicProbesStayUnderTheMount(t *testing.T) {
	for name, tc := range map[string]struct {
		key, models, want string
		answer            string
	}{
		"sglang": {"sk-sglang", `{"data":[{"id":"q","owned_by":"sglang"}]}`, "GET /hub/get_model_info", `{"is_generation":false,"context_length":32768}`},
		"ollama": {"", `{"data":[{"id":"q","owned_by":"library"}]}`, "POST /hub/api/show", `{"model_info":{"x.context_length":8192}}`},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			list, err := ListModelsWithCredential(context.Background(), "custom-mounted-"+name, "direct", tc.key, "https://h.example/hub/v1",
				func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
					call := r.Method + " " + r.URL.Path
					asked = append(asked, call)
					switch call {
					case "GET /hub/v1/models":
						return catalogResponse(http.StatusOK, tc.models), nil
					case tc.want:
						assertPublicProbe(t, r, r.Method)
						return catalogResponse(http.StatusOK, tc.answer), nil
					default:
						t.Errorf("unexpected request: %s", call)
						return catalogResponse(http.StatusNotFound, `{}`), nil
					}
				})
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"GET /hub/v1/models", tc.want}; !slices.Equal(asked, want) {
				t.Fatalf("asked %v, want %v", asked, want)
			}
			if list.Cards["q"].Context == 0 {
				t.Errorf("mounted answer not read: %+v", list.Cards["q"])
			}
		})
	}
}

func TestRelayMount(t *testing.T) {
	for in, want := range map[string]string{
		"https://h.example/v1/models":           "",
		"https://h.example/models":              "",
		"HTTPS://h.example/v1/":                 "",
		"https://h.example/hub/v1/models":       "/hub",
		"https://h.example/hub/v1/":             "/hub",
		"https://h.example/a/b/v1":              "/a/b",
		"https://h.example/v1/v1/models":        "/v1",
		"https://h.example/hub/v2ray/v1/models": "/hub/v2ray",
		"http://[::1]:8080/hub/v1/models?x=1":   "/hub",
		// not a mount: asked at the root, as before
		"https://h.example/hub/models":           "",
		"https://h.example/hub/v1team/models":    "",
		"https://h.example/hub/V1/models":        "",
		"https://h.example/hub/v2/models":        "",
		"https://h.example/hub/v1//":             "",
		"https://h.example/api/v3/models":        "",
		"https://h.example/api/paas/v4/models":   "",
		"https://h.example/team/v1beta/models":   "",
		"https://h.example/v1beta/openai/models": "",
		// a mount that cannot be rebuilt safely
		"https://h.example/team%3Fwest/v1/models": "refused",
		"https://h.example/a%2Fb/v1/models":       "refused",
		"https://h.example/a/../b/v1/models":      "refused",
		"https://h.example/a//b/v1/models":        "refused",
		"https://u:p@h.example/v1/models":         "refused",
		"ftp://h.example/v1/models":               "refused",
	} {
		_, got, ok := relayMount(in)
		if !ok {
			got = "refused"
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
	sb := newProberSandbox(directoryQuery{url: "https://h.example/team%20west/v1/models"})
	if got, err := sb.mountTarget("/api/pricing"); err != nil || got != "https://h.example/team%20west/api/pricing" {
		t.Errorf("escaping not kept: %q %v", got, err)
	}
	zone := newProberSandbox(directoryQuery{url: "http://[fe80::1%25eth0]:8000/v1/models"})
	if got, err := zone.mountTarget("/api/pricing"); err != nil || got != "http://[fe80::1%25eth0]:8000/api/pricing" {
		t.Errorf("IPv6 zone not kept: %q %v", got, err)
	}
	for _, bad := range []string{"api/pricing", "//x", "/a/../b", "/a?b", "/a%2Fb", "/a//b"} {
		if _, err := sb.mountTarget(bad); err == nil {
			t.Errorf("mountTarget accepted %q", bad)
		}
	}
}

// Public requests count like scoped ones: two with a key, four without.
func TestPublicMountCountsAgainstBudget(t *testing.T) {
	for key, limit := range map[string]int{"sk-budget": maxProberSubRequestsAuth, "": maxProberSubRequestsUnauth} {
		sent := 0
		sb := newProberSandbox(directoryQuery{url: "https://h.example/hub/v1/models", key: key,
			do: func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
				sent++
				return catalogResponse(http.StatusNotFound, `{}`), nil
			}})
		var last error
		for i := 0; i < limit+2; i++ {
			_, _, last = sb.GetPublicMount(context.Background(), "/api/pricing")
		}
		if sent != limit || last != errProberBudgetExceeded {
			t.Errorf("key=%t: sent %d requests, want %d; last error %v", key != "", sent, limit, last)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		fresh := newProberSandbox(directoryQuery{url: "https://h.example/v1/models", key: key,
			do: func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
				t.Errorf("request sent after the deadline")
				return catalogResponse(http.StatusNotFound, `{}`), nil
			}})
		if _, _, err := fresh.GetPublicMount(ctx, "/api/pricing"); err == nil || fresh.usedCalls != 0 {
			t.Errorf("ended context: err %v, used %d", err, fresh.usedCalls)
		}
	}
}

// assertPublicProbe checks what a public probe may carry: the method, no query
// and no header that could hold a credential.
func assertPublicProbe(t *testing.T, r *http.Request, method string) {
	t.Helper()
	if r.Method != method || r.URL.RawQuery != "" {
		t.Errorf("public probe was %s %s, want %s without a query", r.Method, r.URL.RequestURI(), method)
	}
	if method == http.MethodPost && r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("public POST has Content-Type %q", r.Header.Get("Content-Type"))
	}
	for name := range r.Header {
		switch name {
		case "Accept", "Content-Type":
		default:
			t.Errorf("public probe carried the header %s", name)
		}
	}
}

// Only a base that ends in /v1 below a folder moves the price list request.
// Every other base is asked where it was asked before, at the origin root.
func TestNewAPIPriceListMountOnlyBelowV1(t *testing.T) {
	for base, want := range map[string]string{
		"https://h.example/hub/v2ray/v1": "/hub/v2ray/api/pricing",
		"https://h.example/hub/v1team":   "/api/pricing",
		"https://h.example/api/v3":       "/api/pricing",
		"https://h.example/team/v1beta":  "/api/pricing",
		"https://h.example/hub/v2":       "/api/pricing",
		"https://h.example/api/paas/v4":  "/api/pricing",
		"https://h.example/v1":           "/api/pricing",
	} {
		var asked []string
		_, err := ListModelsWithCredential(context.Background(), "custom-mount-shape", "direct", "sk-mount-shape", base,
			func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
				asked = append(asked, r.URL.Path)
				if strings.HasSuffix(r.URL.Path, "/models") {
					return catalogResponse(http.StatusOK, `{"data":[{"id":"m","owned_by":"new-api"}]}`), nil
				}
				assertPublicProbe(t, r, http.MethodGet)
				return catalogResponse(http.StatusNotFound, `{}`), nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if len(asked) != 2 || asked[1] != want {
			t.Errorf("%s: asked %v, want the price list at %s", base, asked, want)
		}
	}
}

// The sandbox itself refuses a POST when a key is present, whatever a prober checks.
func TestPostLocalUnauthRefusesWithKey(t *testing.T) {
	sb := newProberSandbox(directoryQuery{url: "https://h.example/v1/models", key: "sk-post",
		do: func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
			t.Errorf("request sent although a key is present")
			return catalogResponse(http.StatusNotFound, `{}`), nil
		}})
	if _, _, err := sb.PostLocalUnauthJSON(context.Background(), "/api/show", map[string]string{"model": "m"}); err != errProberAuthForbidden || sb.usedCalls != 0 {
		t.Errorf("err %v, used %d", err, sb.usedCalls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	open := newProberSandbox(directoryQuery{url: "https://h.example/v1/models",
		do: func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
			t.Errorf("request sent after the deadline")
			return catalogResponse(http.StatusNotFound, `{}`), nil
		}})
	if _, _, err := open.PostLocalUnauthJSON(ctx, "/api/show", map[string]string{"model": "m"}); err == nil || open.usedCalls != 0 {
		t.Errorf("ended context: err %v, used %d", err, open.usedCalls)
	}
}

// The egress adds a credential from the manifest it receives. A public probe
// hands it a manifest without one and keeps the proxy; a scoped request keeps
// the account's manifest.
func TestPublicProbesCarryNoCredentialInTheManifest(t *testing.T) {
	const key = "sk-manifest-secret"
	// What a manifest without a name and without an explicit variable reads.
	t.Setenv((&manifest.Manifest{}).SecretEnv("api_key"), "sk-default-from-environment")
	seen := map[string]*manifest.Manifest{}
	_, err := ListModelsWithCredential(context.Background(), "custom-public-manifest", "office-proxy", key, "https://h.example/hub/v1",
		func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
			seen[r.URL.Path] = m
			if r.URL.Path == "/hub/v1/models" {
				return catalogResponse(http.StatusOK, `{"data":[{"id":"m","owned_by":"sglang","supported_endpoint_types":["openai"]}]}`), nil
			}
			return catalogResponse(http.StatusNotFound, `{}`), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if m := seen["/hub/v1/models"]; m == nil || m.Secret("api_key") != key {
		t.Fatalf("the listing lost its credential")
	}
	for _, public := range []string{"/hub/api/pricing", "/hub/get_model_info"} {
		m := seen[public]
		if m == nil {
			t.Fatalf("%s was not asked or had no manifest; asked %d paths", public, len(seen))
		}
		if m.Secret("api_key") != "" || m.SecretFunc != nil || m.APIKeyEnv == nil || *m.APIKeyEnv != "" {
			t.Errorf("%s: the manifest of a public probe can resolve a credential", public)
		}
		if m.ProxyProfile != "office-proxy" {
			t.Errorf("%s: proxy profile %q, want the account's", public, m.ProxyProfile)
		}
	}
}

// One model, two rows: the placeholder wins in either order.
func TestNewAPIPlaceholderInAnyRowLeavesTheModelUnpriced(t *testing.T) {
	for name, rows := range map[string]string{
		"placeholder last":  `{"model_name":"m","quota_type":0,"model_ratio":0,"completion_ratio":1},{"model_name":" m ","quota_type":0,"model_ratio":37.5,"completion_ratio":1}`,
		"placeholder first": `{"model_name":"m","quota_type":0,"model_ratio":37.5,"completion_ratio":1},{"model_name":" m ","quota_type":0,"model_ratio":1,"completion_ratio":2}`,
	} {
		list, err := ListModelsWithCredential(context.Background(), "custom-duplicate-rows", "direct", "sk-duplicate", "https://h.example/v1",
			func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/v1/models" {
					return catalogResponse(http.StatusOK, `{"data":[{"id":"m","owned_by":"new-api"},{"id":"n","owned_by":"new-api"}]}`), nil
				}
				return catalogResponse(http.StatusOK, `{"data":[`+rows+`,{"model_name":"n","quota_type":0,"model_ratio":1,"completion_ratio":2}]}`), nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if c := list.Cards["m"]; c.SuggestedInputMicrosPer1M != nil || c.SuggestedRateSource != "" {
			t.Errorf("%s: m got a price: %+v", name, c)
		}
		if c := list.Cards["n"]; c.SuggestedInputMicrosPer1M == nil || *c.SuggestedInputMicrosPer1M != 2_000_000 {
			t.Errorf("%s: n lost its price: %+v", name, c)
		}
	}
}

// A base that carries the key in its path gets no public request: the mount
// would put the key into an address that is meant to be anonymous.
func TestNoPublicProbeWithTheKeyInTheMount(t *testing.T) {
	const key = "sk-in-the-path"
	var asked []string
	_, err := ListModelsWithCredential(context.Background(), "custom-key-in-path", "direct", key, "https://h.example/"+key+"/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.Path)
			if strings.HasSuffix(r.URL.Path, "/v1/models") {
				return catalogResponse(http.StatusOK, `{"data":[{"id":"m","owned_by":"new-api"}]}`), nil
			}
			return catalogResponse(http.StatusNotFound, `{}`), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/" + key + "/v1/models"}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
}

// A public request refused for its address still takes its place in the
// budget: the prober after it gets no request that it had not before.
func TestRefusedMountKeepsItsPlaceInTheBudget(t *testing.T) {
	var asked []string
	_, err := ListModelsWithCredential(context.Background(), "custom-refused-mount", "direct", "sk-refused-mount", "https://h.example/a;b/v1",
		func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			asked = append(asked, r.URL.Path)
			if r.URL.Path == "/a;b/v1/models" {
				resp := catalogResponse(http.StatusOK, `{"data":[{"id":"m","owned_by":"gpustack","supported_endpoint_types":["openai"]}]}`)
				resp.Header = http.Header{"X-Litellm-Version": []string{"1"}}
				return resp, nil
			}
			return catalogResponse(http.StatusNotFound, `{}`), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/a;b/v1/models", "/a;b/v1/model/info"}; !slices.Equal(asked, want) {
		t.Errorf("asked %v, want %v", asked, want)
	}
}
