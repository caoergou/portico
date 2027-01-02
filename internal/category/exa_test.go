package category

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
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

func exaFixture(t *testing.T, handler http.HandlerFunc) *manifest.Manifest {
	t.Helper()
	m, err := manifest.LoadFile("../../plugins/tool/exa.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if m.Category != "web-search@1" || m.Adapter != "exa" || m.ID != "search-exa" || m.Credential != "org" ||
		m.Upstream.URL != "https://api.exa.ai/search" || m.Provides["rest"] != "/v1/search" || m.Supply["data_leaves_region"] != true {
		t.Fatal("unexpected Exa manifest")
	}
	t.Setenv("TOLLARCH_SECRET_SEARCH_EXA_API_KEY", "")
	if len(NewRouter().Vendors([]*manifest.Manifest{m}, "web-search")) != 0 {
		t.Fatal("Exa available without a key")
	}
	t.Setenv("TOLLARCH_SECRET_SEARCH_EXA_API_KEY", "fixture-marker")
	m.ProxyProfile = "direct"
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	cfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	t.Cleanup(model.RedirectDirectEgressForTest(srv.Listener.Addr().String(), cfg))
	return m
}

func TestExaSearchMappingAndPrices(t *testing.T) {
	type request struct {
		Query, Type, StartPublishedDate string
		NumResults                      int
		IncludeDomains                  []string
		Contents                        map[string]bool
	}
	seen := make(chan request, 2)
	m := exaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Host != "api.exa.ai" || r.URL.RequestURI() != "/search" ||
			r.Header.Get("Authorization") != "Bearer fixture-marker" || r.Header.Get("X-Api-Key") != "" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected request target, credential or content type")
		}
		var body request
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&body); err != nil {
			t.Error(err)
		}
		seen <- body
		if body.Type == "lite" {
			fmt.Fprint(w, `{"results":[]}`)
			return
		}
		hit := `{"title":"A","url":"https://example.org","highlights":["one","two"],"publishedDate":"2026-12-01T00:00:00Z"}`
		fmt.Fprint(w, `{"results":[`+strings.Repeat(hit+",", 11)+hit+`]}`)
	})
	a := []*manifest.Manifest{m}
	reply, at, err := NewRouter().Search(t.Context(), a, SearchRequest{Query: "default"})
	checkVendor(t, m.ID, reply.Vendor, at, err)
	if got := <-seen; got.Type != "lite" || got.NumResults != 10 || got.StartPublishedDate != "" || !maps.Equal(got.Contents, map[string]bool{"highlights": true}) {
		t.Errorf("default request: %+v", got)
	}
	if reply.Results == nil || len(reply.Results) != 0 || !maps.Equal(at.Usage, pricing.Usage{"lite_search": 1}) {
		t.Errorf("empty search incorrectly mapped or charged: %+v %+v", reply, at.Usage)
	}
	checkPrice := func(want int64) {
		var micros int64
		for _, dim := range pricing.Price(m, nil, "", at.Usage) {
			if dim.Currency != "USD" || dim.PriceStatus != "known" {
				t.Errorf("unpriced dimension: %+v", dim)
			}
			micros += int64(math.Round(dim.Cost * 1e6))
		}
		if micros != want {
			t.Errorf("price in microdollars = %d, want %d", micros, want)
		}
	}
	checkPrice(4000)
	since := time.Now().UTC().AddDate(0, 0, -7).Truncate(time.Second)
	reply, at, err = NewRouter().Search(t.Context(), a, SearchRequest{Query: "test", MaxResults: 13, TimeRange: "week", Depth: "advanced", IncludeDomains: []string{"example.org"}})
	checkVendor(t, m.ID, reply.Vendor, at, err)
	got := <-seen
	start, parseErr := time.Parse(time.RFC3339, got.StartPublishedDate)
	if parseErr != nil || start.Before(since) || start.After(time.Now().UTC().AddDate(0, 0, -7)) || got.Type != "auto" || got.Query != "test" || got.NumResults != 13 ||
		len(got.IncludeDomains) != 1 || got.IncludeDomains[0] != "example.org" {
		t.Errorf("filtered request: %+v", got)
	}
	want := SearchResult{Title: "A", URL: "https://example.org", Content: "one\ntwo", PublishedAt: "2026-12-01T00:00:00Z"}
	if len(reply.Results) != 12 || reply.Results[0] != want || !maps.Equal(at.Usage, pricing.Usage{"auto_search": 1, "additional_result": 2}) {
		t.Fatal("unexpected result mapping or charge")
	}
	checkPrice(9000)
}

func TestExaRejectsInvalidInputBeforeEgress(t *testing.T) {
	var hits atomic.Int32
	m := exaFixture(t, func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, `{"results":[]}`) })
	r := NewRouter()
	for _, req := range []SearchRequest{
		{Query: "q", MaxResults: 21}, {Query: "q", MaxResults: -1}, {Query: "q", Depth: "deep"}, {Query: "q", TimeRange: "all"}, {Query: " "},
		{Query: "q", IncludeDomains: make([]string, 1201)},
	} {
		if _, _, err := r.Search(t.Context(), []*manifest.Manifest{m}, req); !errors.Is(err, ErrSearchInput) || !errors.Is(err, model.ErrProviderNotReached) {
			t.Errorf("did not validate %v: %v", req, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("unexpected egress for invalid input: %d requests", hits.Load())
	}
	reply, at, err := r.Search(t.Context(), []*manifest.Manifest{m}, SearchRequest{Query: "valid"})
	checkVendor(t, m.ID, reply.Vendor, at, err)
	if hits.Load() != 1 {
		t.Errorf("valid follow-up after invalid Exa input: hits=%d, want 1", hits.Load())
	}
	hits.Store(0)
	m.Upstream.URL = "https://api.exa.ai.example.invalid/search"
	if _, _, err := r.Search(t.Context(), []*manifest.Manifest{m}, SearchRequest{Query: "q"}); err == nil {
		t.Error("accepted foreign origin")
	}
	if hits.Load() != 0 {
		t.Errorf("unexpected egress: %d requests", hits.Load())
	}
}

func TestExaConfirmedRefusalFallsBack(t *testing.T) {
	for status, tag := range map[int]string{401: "INVALID_API_KEY", 429: "RATE_LIMIT_EXCEEDED", 503: "SERVICE_OVERLOADED"} {
		t.Run(tag, func(t *testing.T) {
			var hits atomic.Int32
			m := exaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"requestId":"req","error":"fixture-marker","tag":%q}`, tag)
			})
			vendors := []*manifest.Manifest{m, searchVendor("backup", 100)}
			r := NewRouter()
			for range 2 {
				reply, at, err := r.Search(t.Context(), vendors, SearchRequest{Query: "q"})
				checkVendor(t, "backup", reply.Vendor, at, err)
			}
			if hits.Load() != 1 {
				t.Errorf("expected one refusal before cooldown, got %d", hits.Load())
			}
		})
	}
}

func TestExaUnknownAcceptanceIsNotReplayed(t *testing.T) {
	const limited = `{"requestId":"req","error":"fixture-marker","tag":"RATE_LIMIT_EXCEEDED"`
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"malformed", 200, `{"results":[`}, {"missing", 200, `{}`}, {"error", 200, `{"error":"fixture-marker","results":[]}`},
		{"echo", 200, `{"results":[{"title":"A","url":"https://example.org","highlights":["fixture-marker"]}]}`},
		{"no title", 200, `{"results":[{"url":"https://example.org"}]}`},
		{"unsafe", 200, `{"results":[{"title":"A","url":"javascript:alert(0)"}]}`},
		{"partial", 429, limited}, {"missing tag", 429, `{"error":"limited","requestId":"req"}`},
		{"duplicate", 429, limited + `,"tag":"RATE_LIMIT_EXCEEDED"}`}, {"trailing", 429, limited + `}{}`},
		{"error type", 429, `{"requestId":"req","error":null,"tag":"RATE_LIMIT_EXCEEDED"}`},
		{"cost", 429, limited + `,"costDollars":{"total":0.004}}`}, {"usage", 429, limited + `,"usage":null}`},
		{"results", 429, limited + `,"results":[]}`}, {"wrong tag", 503, limited + `}`},
		{"provider", 502, "fixture-marker"}, {"billing", 429, `{"costDollars":{"total":0.007},"error":"fixture-marker"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			m := exaFixture(t, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			_, at, err := NewRouter().Search(t.Context(), []*manifest.Manifest{m, searchVendor("backup", 100)}, SearchRequest{Query: "q"})
			if !errors.Is(err, model.ErrAcceptanceUnknown) || strings.Contains(err.Error(), "fixture-marker") || at.Plugin != m || hits.Load() != 1 {
				t.Errorf("lost or replayed attempt: %+v, %v, hits=%d", at, err, hits.Load())
			}
		})
	}
}

func TestExaDoesNotReceiveAmbiguousFallback(t *testing.T) {
	var hits atomic.Int32
	m := exaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Host != "api.tavily.com" {
			t.Error("replayed to Exa")
		}
		http.Error(w, "fixture-marker", http.StatusBadGateway)
	})
	first := &manifest.Manifest{
		ID: "primary", Kind: manifest.KindTool, Category: "web-search@1", Adapter: "tavily",
		Upstream: manifest.Upstream{URL: "https://api.tavily.com/search"}, ProxyProfile: "direct",
	}
	req := SearchRequest{Query: "test"}
	_, at, err := NewRouter().Search(t.Context(), []*manifest.Manifest{first, m}, req)
	if !errors.Is(err, model.ErrAcceptanceUnknown) || at.Plugin != first || strings.Contains(err.Error(), "fixture-marker") || hits.Load() != 1 {
		t.Errorf("unexpected attempt: %+v, %v, hits=%d", at, err, hits.Load())
	}
	// A lost receipt also stops fallback to a local vendor.
	_, at, err = NewRouter().Search(t.Context(), []*manifest.Manifest{first, searchVendor("backup", 100)}, req)
	if !errors.Is(err, model.ErrAcceptanceUnknown) || at.Plugin != first || hits.Load() != 2 {
		t.Fatalf("replayed ambiguous search: %+v %v", at, err)
	}
}
