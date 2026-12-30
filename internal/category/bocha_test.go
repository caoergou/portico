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

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

func bochaFixture(t *testing.T, handler http.HandlerFunc) *manifest.Manifest {
	t.Helper()
	m, err := manifest.LoadFile("../../plugins/tool/bocha.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, claimsRegion := m.Supply["data_leaves_region"]
	if m.ID != "search-bocha" || m.Adapter != "bocha" || m.Category != "web-search@1" || m.Credential != "org" ||
		m.Upstream.URL != "https://api.bocha.cn/v1/web-search" || m.Provides["rest"] != "/v1/search" ||
		m.Supply["egress"] != "system" || m.ProxyProfile != "" || claimsRegion {
		t.Fatal("unexpected Bocha manifest")
	}
	t.Setenv("TOLLARCH_SECRET_SEARCH_BOCHA_API_KEY", "")
	if len(NewRouter().Vendors([]*manifest.Manifest{m}, "web-search")) != 0 {
		t.Fatal("Bocha available without a key")
	}
	t.Setenv("TOLLARCH_SECRET_SEARCH_BOCHA_API_KEY", "fixture-marker")
	m.ProxyProfile = "direct"
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	cfg := srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	t.Cleanup(model.RedirectDirectEgressForTest(srv.Listener.Addr().String(), cfg))
	return m
}

const bochaEmpty = `{"code":200,"log_id":"abc","msg":null,"data":{"webPages":{"value":[]}}}`

func TestBochaSearchAndPricing(t *testing.T) {
	type request struct {
		Query, Freshness, Include string
		Summary                   bool
		Count                     int
	}
	seen := make(chan request, 2)
	m := bochaFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Host != "api.bocha.cn" || r.URL.RequestURI() != "/v1/web-search" ||
			r.Header.Get("Authorization") != "Bearer fixture-marker" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unexpected Bocha request or credential")
		}
		var body request
		d := json.NewDecoder(r.Body)
		d.DisallowUnknownFields()
		if err := d.Decode(&body); err != nil {
			t.Error(err)
		}
		seen <- body
		if body.Query == "default" {
			fmt.Fprint(w, bochaEmpty)
			return
		}
		fmt.Fprint(w, `{"code":200,"log_id":"abc","msg":null,"data":{"webPages":{"value":[
			{"name":"A","url":"https://example.org","summary":"longer","snippet":"short","datePublished":"2025-04-06T06:00:00+08:00"},
			{"name":"B","url":"https://m.example.org","snippet":"text","dateLastCrawled":"2025-04-06T06:00:00Z"}]}}}`)
	})
	if dims := pricing.Price(m, nil, "", pricing.Usage{}); len(dims) != 0 {
		t.Fatalf("inferred charge without a confirmed receipt: %+v", dims)
	}
	for _, tc := range []struct {
		input SearchRequest
		want  request
	}{
		{SearchRequest{Query: "default"}, request{"default", "noLimit", "", true, 10}},
		{SearchRequest{Query: "浙江", Depth: "basic", MaxResults: 2, TimeRange: "week", IncludeDomains: []string{"example.org", "m.example.org"}}, request{"浙江", "oneWeek", "example.org,m.example.org", true, 2}},
	} {
		reply, at, err := NewRouter().Search(t.Context(), []*manifest.Manifest{m}, tc.input)
		checkVendor(t, m.ID, reply.Vendor, at, err)
		if got := <-seen; got != tc.want {
			t.Errorf("request: %+v, want %+v", got, tc.want)
		}
		if tc.input.Query == "default" {
			if reply.Results == nil || len(reply.Results) != 0 {
				t.Error("invalid empty results")
			}
		} else if len(reply.Results) != 2 || reply.Results[0] != (SearchResult{Title: "A", URL: "https://example.org", Content: "longer", PublishedAt: "2025-04-06T06:00:00+08:00"}) || reply.Results[1].Content != "text" || reply.Results[1].PublishedAt != "" {
			t.Error("incorrect result mapping")
		}
		dims := pricing.Price(m, nil, "", at.Usage)
		if !maps.Equal(at.Usage, pricing.Usage{"call": 1}) || len(dims) != 1 || dims[0].Currency != "CNY" || dims[0].PriceStatus != "known" || int64(math.Round(dims[0].Cost*1e6)) != 36000 {
			t.Errorf("expected one CNY 0.036 call; got %+v", dims)
		}
	}
}

func TestBochaValidationAndEgress(t *testing.T) {
	var hits atomic.Int32
	m := bochaFixture(t, func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, bochaEmpty) })
	chain := []*manifest.Manifest{m, searchVendor("backup", 100)}
	r := NewRouter()
	for _, req := range []SearchRequest{
		{Query: " "}, {Query: "q", MaxResults: -1}, {Query: "q", MaxResults: 21}, {Query: "q", Depth: "advanced"}, {Query: "q", TimeRange: "anything"},
		{Query: "q", IncludeDomains: []string{"foo.cn|bar.cn"}}, {Query: "q", IncludeDomains: []string{"foo.cn,bar.cn"}}, {Query: "q", IncludeDomains: make([]string, 101)},
	} {
		if _, _, err := r.Search(t.Context(), chain, req); !errors.Is(err, ErrSearchInput) || !errors.Is(err, model.ErrProviderNotReached) {
			t.Errorf("invalid options: %v", err)
		}
	}
	reply, at, err := r.Search(t.Context(), chain, SearchRequest{Query: "valid"})
	checkVendor(t, m.ID, reply.Vendor, at, err)
	if hits.Load() != 1 {
		t.Errorf("valid follow-up after invalid Bocha input: hits=%d, want 1", hits.Load())
	}
	hits.Store(0)
	t.Setenv("TOLLARCH_CHANNEL_PROXY_BOCHA_OFFLINE", "bad-proxy")
	m.ProxyProfile = "BOCHA_OFFLINE"
	if _, _, err := r.Search(t.Context(), chain, SearchRequest{Query: "q"}); err == nil {
		t.Error("invalid proxy fell back")
	}
	m.ProxyProfile = "direct"
	m.Upstream.URL = "https://api.bocha.cn.example.invalid/v1/web-search"
	if _, _, err := NewRouter().Search(t.Context(), chain, SearchRequest{Query: "q"}); err == nil {
		t.Error("accepted foreign origin")
	}
	if hits.Load() != 0 {
		t.Errorf("unexpected egress: %d", hits.Load())
	}
}

func TestBochaFallbackNeedsConfirmedRefusal(t *testing.T) {
	const limited = `{"code":"429","message":"You have reached the request limit","log_id":"abc"`
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"limited", 429, limited + "}"}, {"unauthorized", 401, `{"code":"401","message":"Invalid API key","log_id":"abc"}`}, {"truncated", 429, limited}, {"duplicate", 429, limited + `,"code":"429"}`},
		{"wrong message", 429, `{"code":"429","message":"fixture-marker","log_id":"abc"}`},
		{"ambiguous", 200, `{"code":500,"code":200,"data":{"webPages":{"value":[]}}}`},
		{"usage", 429, limited + `,"usage":{}}`}, {"cost", 429, limited + `,"cost":0}`}, {"provider", 502, "fixture-marker"},
		{"missing", 200, `{"code":200,"data":{}}`}, {"error", 200, `{"code":500,"msg":"fixture-marker","data":{"webPages":{"value":[]}}}`},
		{"unsafe", 200, strings.Replace(bochaEmpty, "[]", `[{"name":"a","url":"javascript:alert(1)"}]`, 1)},
		{"echo", 200, strings.Replace(bochaEmpty, "[]", `[{"name":"a","url":"https://example.org","snippet":"fixture-marker"}]`, 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			m := bochaFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			reply, at, err := NewRouter().Search(t.Context(), []*manifest.Manifest{m, searchVendor("backup", 100)}, SearchRequest{Query: "q"})
			if tc.name == "limited" || tc.name == "unauthorized" {
				checkVendor(t, "backup", reply.Vendor, at, err)
			} else if !errors.Is(err, model.ErrAcceptanceUnknown) || at.Plugin != m || len(at.Usage) > 0 || strings.Contains(err.Error(), "fixture-marker") {
				t.Errorf("unexpected attempt %+v, error %v", at, err)
			}
			if hits.Load() != 1 {
				t.Errorf("got %d requests", hits.Load())
			}
		})
	}
}

func TestBochaDoesNotReplayEarlierVendor(t *testing.T) {
	var hits atomic.Int32
	m := bochaFixture(t, func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); http.Error(w, "fixture-marker", 502) })
	first := &manifest.Manifest{ID: "primary", Kind: manifest.KindTool, Category: "web-search@1", Adapter: "tavily", ProxyProfile: "direct", Upstream: manifest.Upstream{URL: "https://api.tavily.com/search"}}
	_, at, err := NewRouter().Search(t.Context(), []*manifest.Manifest{first, m}, SearchRequest{Query: "q"})
	if !errors.Is(err, model.ErrAcceptanceUnknown) || at.Plugin != first || hits.Load() != 1 {
		t.Errorf("unexpected replay: %+v %v", at, err)
	}
}
