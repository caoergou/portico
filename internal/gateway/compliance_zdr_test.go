package gateway

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestGatewayHasNoTestOnlyComplianceHooks(t *testing.T) {
	gwType := reflect.TypeOf((*Gateway)(nil))
	for _, name := range []string{"SetCompliancePolicy", "CompliancePolicy", "SetDeploymentCompliance", "DeploymentCompliance"} {
		if _, ok := gwType.MethodByName(name); ok {
			t.Errorf("(*Gateway).%s must not be exposed without a production entry point", name)
		}
	}
}

func TestZDRComplianceFilterLiveRoutingAndBlocks(t *testing.T) {
	e := limitsFixture(t)

	var nonZDRHits, claimedHits, zdrHits atomic.Int32
	var failZDR atomic.Bool

	upNonZDR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonZDRHits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upNonZDR.Close)

	upClaimed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claimedHits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upClaimed.Close)

	upZDR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failZDR.Load() {
			w.Header().Set("Retry-After", "10")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"zdr rate limited"}}`))
			return
		}
		zdrHits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upZDR.Close)

	plugins := slices.Clone(e.g.Plugins())
	addStatic := func(id, pub string, protocol modelAPI, priority int, url string, supply map[string]any) {
		plugins = append(plugins, &manifest.Manifest{
			ID:       id,
			Kind:     manifest.KindModel,
			Priority: priority,
			Catalog:  &manifest.Catalog{Provider: id},
			Models:   []string{pub},
			Supply:   supply,
			Upstream: manifest.Upstream{Protocol: string(protocol), URL: url},
		})
	}
	// Mixed static pool on "zdr-mix": short_retention (20) -> zdr_claimed (10) -> zdr_verified (5).
	addStatic("zdr-mix-standard", "zdr-mix", chatAPI, 20, upNonZDR.URL, map[string]any{
		"retention_policy": "short_retention",
		"training_policy":  "no_training",
		"data_region":      "US",
	})
	addStatic("zdr-mix-claimed", "zdr-mix", chatAPI, 10, upClaimed.URL, map[string]any{
		"retention_policy": "zdr_claimed",
		"training_policy":  "no_training",
		"data_region":      "US",
	})
	addStatic("zdr-mix-verified", "zdr-mix", chatAPI, 5, upZDR.URL, map[string]any{
		"retention_policy": "zdr_verified",
		"training_policy":  "no_training",
		"data_region":      "US",
	})
	// Whitespace-only retention_policy must not shadow zdr_verified: true.
	addStatic("zdr-bool-model", "zdr-bool", chatAPI, 5, upZDR.URL, map[string]any{
		"retention_policy": "   ",
		"zdr_verified":     true,
	})
	// in_house satisfies ZDR qualification.
	addStatic("zdr-in-house-model", "zdr-in-house", chatAPI, 5, upZDR.URL, map[string]any{
		"retention_policy": "in_house",
	})
	// Static model with no ZDR metadata.
	addStatic("non-zdr-only-model", "non-zdr-only", chatAPI, 5, upNonZDR.URL, nil)
	e.g.SetPlugins(plugins)

	// Managed channel with no ZDR metadata (channels cannot currently declare ZDR).
	chManaged := geminiPairChannel(string(chatAPI), upNonZDR.URL, "managed-only", "up-managed-only")
	if _, err := e.g.saveChannel(chManaged, true); err != nil {
		t.Fatal(err)
	}

	// 1. Without header and with explicit false/0, higher-priority standard deployment serves "zdr-mix".
	for _, hdr := range []map[string]string{nil, {RequireZDRHeader: "false"}, {RequireZDRHeader: "0"}} {
		wNormal := pinCall(e, "kb", "/v1/chat/completions", `{"model":"zdr-mix","messages":[{"role":"user","content":"normal"}]}`, hdr)
		if wNormal.Code != http.StatusOK {
			t.Fatalf("normal request failed (%v): %d %s", hdr, wNormal.Code, wNormal.Body)
		}
	}
	if nonZDRHits.Load() != 3 || claimedHits.Load() != 0 || zdrHits.Load() != 0 {
		t.Fatalf("normal request routing unexpected: nonZDR=%d claimed=%d zdr=%d", nonZDRHits.Load(), claimedHits.Load(), zdrHits.Load())
	}

	// 2. With X-Tollarch-Require-ZDR: true / 1, both short_retention and zdr_claimed are filtered out.
	for _, val := range []string{"true", "1", "true", "1"} {
		wZDR := pinCall(e, "kb", "/v1/chat/completions", `{"model":"zdr-mix","messages":[{"role":"user","content":"sensitive"}]}`, map[string]string{RequireZDRHeader: val})
		if wZDR.Code != http.StatusOK {
			t.Fatalf("ZDR request (%s) failed: %d %s", val, wZDR.Code, wZDR.Body)
		}
	}
	if nonZDRHits.Load() != 3 || claimedHits.Load() != 0 || zdrHits.Load() != 4 {
		t.Fatalf("ZDR filter leaked: nonZDR=%d claimed=%d zdr=%d", nonZDRHits.Load(), claimedHits.Load(), zdrHits.Load())
	}

	// 3. Both zdr_verified boolean fallback (with whitespace retention_policy) and in_house qualify.
	for _, modelName := range []string{"zdr-bool", "zdr-in-house"} {
		w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"`+modelName+`","messages":[{"role":"user","content":"sensitive"}]}`, map[string]string{RequireZDRHeader: "true"})
		if w.Code != http.StatusOK {
			t.Fatalf("expected %s to satisfy ZDR: %d %s", modelName, w.Code, w.Body)
		}
	}
	if zdrHits.Load() != 6 {
		t.Fatalf("expected zdrHits=6 after zdr-bool and zdr-in-house, got %d", zdrHits.Load())
	}

	// 4. Models with zero ZDR-qualified candidates return 403 zdr_policy_blocked with zero egress and a denied ledger row.
	beforeNonZDR := nonZDRHits.Load()
	for _, tc := range []struct {
		model string
		val   string
	}{
		{"non-zdr-only", "true"},
		{"non-zdr-only", "1"},
		{"managed-only", "true"},
	} {
		wBlocked := pinCall(e, "kb", "/v1/chat/completions", `{"model":"`+tc.model+`","messages":[{"role":"user","content":"confidential"}]}`, map[string]string{RequireZDRHeader: tc.val})
		readActionable(t, wBlocked, http.StatusForbidden, "zdr_policy_blocked")
		reqID := wBlocked.Header().Get("X-Tollarch-Request-Id")
		rows := ledgerRecords(t, e.g)
		if len(rows) == 0 || rows[len(rows)-1].RequestID != reqID || rows[len(rows)-1].Status != "denied" || rows[len(rows)-1].ErrorCode != "zdr_policy_blocked" {
			t.Fatalf("expected denied zdr_policy_blocked ledger row for %s (%s), got %+v", tc.model, reqID, rows[len(rows)-1:])
		}
	}
	if nonZDRHits.Load() != beforeNonZDR {
		t.Fatal("non-ZDR model reached upstream under X-Tollarch-Require-ZDR")
	}

	// 5. Invalid header value fails with 400 invalid_request and zero egress.
	wBad := pinCall(e, "kb", "/v1/chat/completions", `{"model":"zdr-mix","messages":[{"role":"user","content":"bad header"}]}`, map[string]string{RequireZDRHeader: "maybe"})
	readActionable(t, wBad, http.StatusBadRequest, "invalid_request")
	if nonZDRHits.Load() != beforeNonZDR || claimedHits.Load() != 0 || zdrHits.Load() != 6 {
		t.Fatalf("invalid header reached upstream: nonZDR=%d claimed=%d zdr=%d", nonZDRHits.Load(), claimedHits.Load(), zdrHits.Load())
	}

	// 6. When the sole ZDR candidate returns 429, do not fail over to short_retention or zdr_claimed.
	failZDR.Store(true)
	w429 := pinCall(e, "kb", "/v1/chat/completions", `{"model":"zdr-mix","messages":[{"role":"user","content":"trip 429"}]}`, map[string]string{RequireZDRHeader: "true"})
	if w429.Code != http.StatusTooManyRequests || nonZDRHits.Load() != beforeNonZDR || claimedHits.Load() != 0 {
		t.Fatalf("expected 429 from sole ZDR candidate without leaking: code=%d nonZDR=%d claimed=%d body=%s", w429.Code, nonZDRHits.Load(), claimedHits.Load(), w429.Body)
	}

	// 7. Count-tokens endpoints also enforce X-Tollarch-Require-ZDR: true with zero egress.
	wAnthropicCount := pinCall(e, "kb", "/v1/messages/count_tokens", `{"model":"non-zdr-only","messages":[{"role":"user","content":"hi"}]}`, map[string]string{RequireZDRHeader: "true"})
	readActionable(t, wAnthropicCount, http.StatusForbidden, "zdr_policy_blocked")
	wGeminiCount := pinCall(e, "kb", "/v1beta/models/non-zdr-only:countTokens", `{"contents":[{"parts":[{"text":"hi"}]}]}`, map[string]string{RequireZDRHeader: "true"})
	readActionable(t, wGeminiCount, http.StatusForbidden, "zdr_policy_blocked")
	if nonZDRHits.Load() != beforeNonZDR {
		t.Fatal("count_tokens reached non-ZDR upstream under X-Tollarch-Require-ZDR: true")
	}
}
