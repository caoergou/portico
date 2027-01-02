package category

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

func searchVendor(id string, priority int) *manifest.Manifest {
	return &manifest.Manifest{
		ID: id, Kind: manifest.KindTool, Category: "web-search@1",
		Adapter: "mock-search", Priority: priority,
	}
}

func checkVendor(t *testing.T, want, vendor string, a Attempt, err error) {
	t.Helper()
	if err != nil || a.Err != nil || a.Plugin == nil {
		t.Fatalf("want %s: attempt=%+v err=%v", want, a, err)
	}
	if vendor != want || a.Plugin.ID != want {
		t.Fatalf("response vendor=%q usage vendor=%q, want %q", vendor, a.Plugin.ID, want)
	}
}

func TestVendorsFilterAndPreservePriorityTies(t *testing.T) {
	missing := searchVendor("missing", 1)
	missing.Adapter = "tavily"
	missing.APIKeyEnv = new(string)
	missing.Supply = map[string]any{"api_key": map[string]any{"secret": true}}
	otherKind := searchVendor("model", 1)
	otherKind.Kind = manifest.KindModel
	otherCategory := searchVendor("image", 1)
	otherCategory.Category = "image-generation@1"

	first, last := searchVendor("first", 2), searchVendor("last", 4)
	plugins := []*manifest.Manifest{last, missing, otherKind, otherCategory}
	want := []*manifest.Manifest{first}
	// Keep enough ties to expose an unstable sort, in reverse ID order.
	for i := 16; i > 0; i-- {
		v := searchVendor(fmt.Sprintf("peer-%02d", i), 3)
		plugins = append(plugins, v)
		want = append(want, v)
	}
	plugins = append(plugins, first)
	want = append(want, last)
	got := NewRouter().Vendors(plugins, "web-search")
	if len(got) != len(want) {
		t.Fatalf("got %d vendors, want %d", len(got), len(want))
	}
	for i, v := range got {
		if v.ID != want[i].ID {
			t.Fatalf("vendor[%d] = %q, want %q", i, v.ID, want[i].ID)
		}
	}
}

func TestSearchRestsFailedVendorAndRecovers(t *testing.T) {
	r := NewRouter()
	primary := searchVendor("primary", 1)
	standby := searchVendor("standby", 2)
	only := []*manifest.Manifest{primary}
	if _, _, err := r.Search(t.Context(), only, SearchRequest{Query: "#fail"}); err == nil || errors.Is(err, ErrNoVendor) {
		t.Fatalf("expected a vendor failure, got %v", err)
	}
	req := SearchRequest{Query: "example", MaxResults: 2}
	if _, _, err := r.Search(t.Context(), only, req); !errors.Is(err, ErrNoVendor) {
		t.Fatalf("only vendor resting: got %v, want ErrNoVendor", err)
	}
	plugins := []*manifest.Manifest{standby, primary}
	check := func(want *manifest.Manifest) {
		t.Helper()
		resp, a, err := r.Search(t.Context(), plugins, req)
		checkVendor(t, want.ID, resp.Vendor, a, err)
		if len(resp.Results) != 2 || !maps.Equal(a.Usage, pricing.Usage{"call": 1}) {
			t.Fatalf("results=%d usage=%v", len(resp.Results), a.Usage)
		}
	}
	check(standby)
	r.mu.Lock()
	r.resting[primary.ID] = time.Time{} // Expire the cooldown without waiting.
	r.mu.Unlock()
	check(primary)
}

func TestGenerateFallsBackAndAttributesUsage(t *testing.T) {
	r := NewRouter()
	primary := &manifest.Manifest{
		ID: "primary", Kind: manifest.KindTool, Category: "image-generation@1",
		Adapter: "seedream", Priority: 1, APIKeyEnv: new(string),
		Upstream: manifest.Upstream{URL: "://invalid"}, // Fails request construction before any I/O.
	}
	standby := &manifest.Manifest{
		ID: "standby", Kind: manifest.KindTool, Category: "image-generation@1",
		Adapter: "mock-image", Priority: 2,
	}
	plugins := []*manifest.Manifest{primary, standby}
	if got := r.Vendors(plugins, "image-generation"); len(got) != 2 || got[0].ID != primary.ID || got[1].ID != standby.ID {
		t.Fatalf("before fallback: want primary then standby, got %v", got)
	}
	req := ImageRequest{Prompt: "example", Size: "640x480", N: 2}
	resp, a, err := r.Generate(t.Context(), plugins, req)
	checkVendor(t, standby.ID, resp.Vendor, a, err)
	if len(resp.Images) != 2 || !maps.Equal(a.Usage, pricing.Usage{"output_image": 2, "pixels": 640 * 480}) {
		t.Fatalf("images=%d usage=%v", len(resp.Images), a.Usage)
	}
	if got := r.Vendors(plugins, "image-generation"); len(got) != 1 || got[0].ID != standby.ID {
		t.Fatalf("expected only standby after fallback, got %d vendors", len(got))
	}
	if _, _, err := r.Generate(t.Context(), []*manifest.Manifest{primary}, req); !errors.Is(err, ErrNoVendor) {
		t.Fatalf("only vendor resting: got %v, want ErrNoVendor", err)
	}
}

func TestVendorsExcludesUnregisteredAdapterAndOpenAIImageHandlesB64JSON(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	r := NewRouter()
	unregistered := &manifest.Manifest{
		ID: "broken-no-adapter", Kind: manifest.KindTool, Category: "image-generation@1",
		Adapter: "", Priority: 1,
	}
	if got := r.Vendors([]*manifest.Manifest{unregistered}, "image-generation"); len(got) != 0 {
		t.Fatalf("expected unregistered adapter to be excluded, got %v", got)
	}

	var receivedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if err := json.NewDecoder(req.Body).Decode(&receivedBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"aGVsbG8="}],"output_format":"webp","usage":{"input_tokens":45,"output_tokens":1024}}`))
	}))
	defer srv.Close()

	openaiManifest := &manifest.Manifest{
		ID: "image-openai", Kind: manifest.KindTool, Category: "image-generation@1",
		Adapter: "openai-image", Priority: 10,
		Upstream: manifest.Upstream{
			URL:   srv.URL,
			Model: "gpt-image-2",
			Fixed: map[string]any{"response_format": "b64_json"},
		},
	}
	resp, att, err := r.Generate(t.Context(), []*manifest.Manifest{openaiManifest}, ImageRequest{
		Prompt: "a lighthouse", Size: "1024x1024", OutputFormat: "webp",
	})
	if err != nil {
		t.Fatalf("openai-image generate failed: %v", err)
	}
	if _, hasRespFmt := receivedBody["response_format"]; hasRespFmt {
		t.Fatalf("gpt-image-* request must strip unsupported response_format field: %+v", receivedBody)
	}
	if len(resp.Images) != 1 || !strings.HasPrefix(resp.Images[0].URL, "data:image/webp;base64,aGVsbG8=") {
		t.Fatalf("expected data:image/webp URL from b64_json, got %+v", resp.Images)
	}
	if att.Usage["input_tokens"] != 45 || att.Usage["output_tokens"] != 1024 || att.Usage["output_image"] != 1 {
		t.Fatalf("unexpected usage from openai-image: %+v", att.Usage)
	}
}

func TestCategoryVendorsBlockLoopbackByDefaultAndRejectRedirects(t *testing.T) {
	var redirectTargetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectTargetHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"answer":"redirected","results":[]}`))
	}))
	defer redirectTarget.Close()

	redirectOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
	}))
	defer redirectOrigin.Close()

	// 1. Default production posture blocks loopback SSRF before connecting.
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "")
	m := &manifest.Manifest{
		ID: "search-tavily", Kind: manifest.KindTool, Category: "web-search@1",
		Adapter: "tavily", Priority: 1,
		Upstream: manifest.Upstream{URL: redirectOrigin.URL},
	}
	if _, _, err := NewRouter().Search(t.Context(), []*manifest.Manifest{m}, SearchRequest{Query: "ssrf"}); err == nil {
		t.Fatal("expected loopback category upstream to be blocked when TOLLARCH_ALLOW_LOOPBACK_EGRESS is unset")
	}

	// 2. Even when loopback is allowed for local testing, HTTP redirects are never followed.
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	if _, _, err := NewRouter().Search(t.Context(), []*manifest.Manifest{m}, SearchRequest{Query: "redirect"}); err == nil {
		t.Fatal("expected 302 redirect from category upstream to fail closed without following")
	}
	if got := redirectTargetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d requests; expected 0", got)
	}
}

func TestTavilyRejectsInvalidInputBeforeEgress(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[],"usage":{"credits":1}}`))
	}))
	t.Cleanup(srv.Close)
	m := &manifest.Manifest{
		ID: "search-tavily", Kind: manifest.KindTool, Category: "web-search@1",
		Adapter: "tavily", Priority: 1,
		Upstream: manifest.Upstream{URL: srv.URL},
	}
	r := NewRouter()
	for _, req := range []SearchRequest{
		{Query: "   "},
		{Query: "q", MaxResults: -1},
		{Query: "q", MaxResults: 21},
		{Query: "q", Depth: "deep"},
		{Query: "q", TimeRange: "all"},
	} {
		if _, _, err := r.Search(t.Context(), []*manifest.Manifest{m}, req); !errors.Is(err, ErrSearchInput) || !errors.Is(err, model.ErrProviderNotReached) {
			t.Errorf("invalid Tavily options %+v: got %v, want ErrSearchInput + ErrProviderNotReached", req, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("unexpected egress for invalid Tavily input: %d requests", hits.Load())
	}
	reply, at, err := r.Search(t.Context(), []*manifest.Manifest{m}, SearchRequest{Query: "valid", MaxResults: 5, Depth: "basic", TimeRange: "week"})
	checkVendor(t, m.ID, reply.Vendor, at, err)
	if hits.Load() != 1 {
		t.Errorf("valid follow-up after invalid input: hits=%d, want 1", hits.Load())
	}
}

func TestSearchBackupInputErrorPreservesPrimaryFailure(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_SECRET_SEARCH_EXA_API_KEY", "fixture-marker")
	t.Setenv("TOLLARCH_SECRET_SEARCH_BOCHA_API_KEY", "fixture-marker")
	exaM, err := manifest.LoadFile("../../plugins/tool/exa.yaml")
	if err != nil {
		t.Fatal(err)
	}
	bochaM, err := manifest.LoadFile("../../plugins/tool/bocha.yaml")
	if err != nil {
		t.Fatal(err)
	}
	exaM.Priority, exaM.ProxyProfile = 1, "direct"
	bochaM.Priority, bochaM.ProxyProfile = 2, "direct"

	var exaHits, bochaHits, tavilyHits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case "api.exa.ai":
			exaHits.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprint(w, `{"requestId":"r1","error":"overloaded","tag":"SERVICE_OVERLOADED"}`)
		case "api.bocha.cn":
			bochaHits.Add(1)
			fmt.Fprint(w, `{"code":200,"log_id":"l1","msg":null,"data":{"webPages":{"value":[]}}}`)
		default:
			t.Errorf("unexpected host %s", r.Host)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	t.Cleanup(model.RedirectDirectEgressForTest(srv.Listener.Addr().String(), cfg))

	// 1. Primary Exa 503 + backup Bocha (rejects depth=advanced) preserves ErrSearchRefused without resting Bocha.
	r := NewRouter()
	_, _, err = r.Search(t.Context(), []*manifest.Manifest{exaM, bochaM}, SearchRequest{Query: "q", Depth: "advanced"})
	if !errors.Is(err, ErrSearchRefused) || errors.Is(err, ErrSearchInput) {
		t.Fatalf("got %v, want ErrSearchRefused (not ErrSearchInput)", err)
	}
	if exaHits.Load() != 1 || bochaHits.Load() != 0 {
		t.Fatalf("hits exa=%d bocha=%d, want 1/0", exaHits.Load(), bochaHits.Load())
	}
	reply, at, err := r.Search(t.Context(), []*manifest.Manifest{exaM, bochaM}, SearchRequest{Query: "q", Depth: "basic"})
	checkVendor(t, bochaM.ID, reply.Vendor, at, err)
	if bochaHits.Load() != 1 {
		t.Fatalf("bocha should not be rested: hits=%d", bochaHits.Load())
	}

	// 2. Primary Exa 503 + incompatible Bocha + compatible Tavily skips Bocha and succeeds on Tavily.
	tavilySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tavilyHits.Add(1)
		fmt.Fprint(w, `{"results":[],"usage":{"credits":2}}`)
	}))
	t.Cleanup(tavilySrv.Close)
	tavilyM := &manifest.Manifest{
		ID: "search-tavily", Kind: manifest.KindTool, Category: "web-search@1",
		Adapter: "tavily", Priority: 3, Upstream: manifest.Upstream{URL: tavilySrv.URL},
	}
	r2 := NewRouter()
	bochaHits.Store(0)
	reply, at, err = r2.Search(t.Context(), []*manifest.Manifest{exaM, bochaM, tavilyM}, SearchRequest{Query: "q", Depth: "advanced"})
	checkVendor(t, tavilyM.ID, reply.Vendor, at, err)
	if bochaHits.Load() != 0 || tavilyHits.Load() != 1 {
		t.Fatalf("hits bocha=%d tavily=%d, want 0/1", bochaHits.Load(), tavilyHits.Load())
	}
}
