package gateway

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
)

func TestZDRComplianceFilterLiveRoutingAndBlocks(t *testing.T) {
	e := limitsFixture(t)

	var nonZDRHits, zdrHits atomic.Int32
	var failZDR atomic.Bool

	upNonZDR := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonZDRHits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upNonZDR.Close)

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

	// Mixed pool on "zdr-mix": higher-priority non-ZDR deployment + lower-priority ZDR-verified deployment.
	chStandard := geminiPairChannel(string(chatAPI), upNonZDR.URL, "zdr-mix", "up-standard")
	chStandard.ID = "id-standard-dep"
	chStandard.Name = "standard-dep"
	chStandard.Priority = 20
	savedStandard, err := e.g.saveChannel(chStandard, true)
	if err != nil {
		t.Fatal(err)
	}
	e.g.SetDeploymentCompliance(savedStandard.ID, catalog.ComplianceProfile{
		RetentionPolicy: catalog.RetentionShortRetention,
		TrainingPolicy:  catalog.TrainingNoTraining,
		DataRegion:      catalog.RegionUS,
	})

	chVerified := geminiPairChannel(string(chatAPI), upZDR.URL, "zdr-mix", "up-zdr")
	chVerified.ID = "id-zdr-dep"
	chVerified.Name = "zdr-dep"
	chVerified.Priority = 5
	savedVerified, err := e.g.saveChannel(chVerified, true)
	if err != nil {
		t.Fatal(err)
	}
	e.g.SetDeploymentCompliance(savedVerified.ID, catalog.ComplianceProfile{
		RetentionPolicy: catalog.RetentionZDRVerified,
		TrainingPolicy:  catalog.TrainingNoTraining,
		DataRegion:      catalog.RegionUS,
	})

	// Model with ONLY non-ZDR deployment ("non-zdr-only").
	chOnlyStd := geminiPairChannel(string(chatAPI), upNonZDR.URL, "non-zdr-only", "up-std-only")
	savedOnlyStd, err := e.g.saveChannel(chOnlyStd, true)
	if err != nil {
		t.Fatal(err)
	}
	e.g.SetDeploymentCompliance(savedOnlyStd.ID, catalog.ComplianceProfile{
		RetentionPolicy: catalog.RetentionUnknown,
	})

	// 1. Without ZDR required, higher-priority standard deployment serves "zdr-mix".
	wNormal := pinCall(e, "kb", "/v1/chat/completions", `{"model":"zdr-mix","messages":[{"role":"user","content":"normal"}]}`, nil)
	if wNormal.Code != http.StatusOK || nonZDRHits.Load() != 1 || zdrHits.Load() != 0 {
		t.Fatalf("normal request routing unexpected: code=%d nonZDR=%d zdr=%d", wNormal.Code, nonZDRHits.Load(), zdrHits.Load())
	}

	// 2. With X-Tollarch-Require-ZDR: true, standard deployment is filtered out; 100% routes to zdr-dep!
	for i := 0; i < 4; i++ {
		wZDR := pinCall(e, "kb", "/v1/chat/completions", `{"model":"zdr-mix","messages":[{"role":"user","content":"sensitive"}]}`, map[string]string{RequireZDRHeader: "true"})
		if wZDR.Code != http.StatusOK {
			t.Fatalf("ZDR request failed: %d %s", wZDR.Code, wZDR.Body)
		}
	}
	if nonZDRHits.Load() != 1 || zdrHits.Load() != 4 {
		t.Fatalf("ZDR filter leaked to non-ZDR upstream: nonZDR=%d zdr=%d", nonZDRHits.Load(), zdrHits.Load())
	}

	// 3. Model with zero ZDR-verified candidates returns actionable 403 zdr_policy_blocked with zero egress!
	beforeNonZDR := nonZDRHits.Load()
	wBlocked := pinCall(e, "kb", "/v1/chat/completions", `{"model":"non-zdr-only","messages":[{"role":"user","content":" confidential "}]}`, map[string]string{RequireZDRHeader: "true"})
	readActionable(t, wBlocked, http.StatusForbidden, "zdr_policy_blocked")
	if nonZDRHits.Load() != beforeNonZDR {
		t.Fatal("non-zdr-only reached upstream under X-Tollarch-Require-ZDR: true")
	}

	// 4. Gateway-wide ZDR policy also blocks non-ZDR candidates without header, and returns 503 when the sole ZDR candidate is in cooldown!
	e.g.SetCompliancePolicy(catalog.CompliancePolicy{RequireZDR: true})
	wGwBlocked := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"non-zdr-only","messages":[{"role":"user","content":"gw policy"}]}`)
	readActionable(t, wGwBlocked, http.StatusForbidden, "zdr_policy_blocked")

	failZDR.Store(true)
	// First request trips 429 cooldown on savedVerified and refuses to fail over to savedStandard; next request sees 503 rate_limited!
	w429 := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"zdr-mix","messages":[{"role":"user","content":"trip cooldown"}]}`)
	if w429.Code != http.StatusTooManyRequests || nonZDRHits.Load() != beforeNonZDR {
		t.Fatalf("expected 429 from sole ZDR candidate without leaking to non-ZDR, got %d", w429.Code)
	}
	w503 := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"zdr-mix","messages":[{"role":"user","content":"while cooling"}]}`)
	if w503.Code != http.StatusServiceUnavailable || nonZDRHits.Load() != beforeNonZDR {
		t.Fatalf("expected 503 while sole ZDR candidate cools down, got %d: %s", w503.Code, w503.Body)
	}
}
