package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestSessionPriceEvidenceValidation(t *testing.T) {
	e := limitsFixture(t)
	const endpoint = "/admin/api/channels"
	const request = `{"id":"alpha","name":"alpha","base_url":"https://alpha.example/v1","public_model":"alpha","upstream_model":"alpha","protocol":"openai-chat","rate_card":{%s}}`
	const base = `"input_microdollars_per_1m":0,"output_microdollars_per_1m":0,`
	const threshold = `"context_threshold_tokens":`
	for _, card := range []string{
		base + threshold + "0", base + threshold + "-1", base + threshold + "1.5",
		base + threshold + "9007199254740992", threshold + "1",
		`"input_microdollars_per_1m":1,` + threshold + "1",
		base + `"currency":"EURO",` + threshold + "1",
	} {
		if w := limitsResponse(e, "POST", endpoint, "alice", "", fmt.Sprintf(request, card)); w.Code != 400 {
			t.Fatalf("invalid card %s returned %d: %s", card, w.Code, w.Body)
		}
	}
	if w := limitsResponse(e, "POST", endpoint, "alice", "", fmt.Sprintf(request, base+threshold+"9007199254740991")); w.Code != 201 {
		t.Fatalf("valid free quote returned %d: %s", w.Code, w.Body)
	}
	ch := e.g.channels.snapshot()[0]
	rates := pricing.ResolveModelRates(ch.RateCard, nil, "", "")
	raw, err := json.Marshal(ch.RateCard)
	if err != nil || !strings.Contains(string(raw), threshold+"9007199254740991") ||
		rates.Source != pricing.SourceRateCard || *rates.InputMicrodollarsPer1M != 0 || *rates.OutputMicrodollarsPer1M != 0 {
		t.Fatalf("lost threshold or free rates: %s (%v)", raw, err)
	}
}

func TestSessionPriceEvidencePreservesBudgetAndSettlement(t *testing.T) {
	cat := catalog.New()
	unit := 1.0
	cat.SetModels("example", catalog.Model{ID: "alpha", ModelPrice: catalog.ModelPrice{Input: &unit, Output: &unit}, Context: 272000})
	g := &Gateway{Catalog: cat}
	c := candidate{m: slotChannel("alpha").manifest(), revision: 1, upstream: "alpha"}
	q := &modelRequest{api: chatAPI}
	if err := json.Unmarshal([]byte(slotChat), &q.body); err != nil {
		t.Fatal(err)
	}
	check := func(card *pricing.RateCard, wantSource string, wantCost int64) int64 {
		t.Helper()
		c.rateCard = card
		r := g.resolveAttemptRates(c, "example")
		bound, err := modelAttemptBound(q, c, r, channelDestination{})
		_, amount, currency, source, pending := priceAttempt(c, r, pricing.Usage{"input_tokens": 12, "output_tokens": 6})
		if err != nil || bound <= 0 || amount == nil || *amount != wantCost || currency != "USD" || source != wantSource || pending {
			t.Fatalf("unexpected budget or settlement: %d %v %v %s %s %t", bound, err, amount, currency, source, pending)
		}
		return bound
	}
	before := check(nil, "catalog", 18)
	var annotation pricing.RateCard
	if err := json.Unmarshal([]byte(`{"context_threshold_tokens":100}`), &annotation); err != nil {
		t.Fatal(err)
	}
	if _, err := encodeRateCard(&annotation); err == nil || check(&annotation, "catalog", 18) != before {
		t.Fatal("threshold-only write could override catalog pricing")
	}
	price := int64(2_000_000)
	card := pricing.RateCard{InputMicrodollarsPer1M: &price, OutputMicrodollarsPer1M: &price}
	before = check(&card, "rate_card", 36)
	if err := json.Unmarshal([]byte(`{"context_threshold_tokens":1}`), &card); err != nil {
		t.Fatal(err)
	}
	if check(&card, "rate_card", 36) != before {
		t.Fatal("threshold changed reservation")
	}
	rates := g.resolveAttemptRates(c, "example")
	*card.ContextThresholdTokens = 100
	if rates.managed.ContextThresholdTokens != 1 || pricing.CatalogReferenceRates(cat, "example", "alpha").ContextThresholdTokens != 0 {
		t.Fatal("lost snapshot or used context capacity as a rate threshold")
	}
}

func TestSessionPriceEvidenceFollowsEachActualAttempt(t *testing.T) {
	e := limitsFixture(t)
	change := func(id string, threshold, price int) error {
		for _, ch := range e.g.channels.snapshot() {
			if ch.ID != id {
				continue
			}
			body := fmt.Sprintf(`{"context_threshold_tokens":%d,"input_microdollars_per_1m":%d,"output_microdollars_per_1m":%d}`, threshold, price, price)
			ch.RateCard = new(pricing.RateCard)
			if err := json.Unmarshal([]byte(body), ch.RateCard); err != nil {
				return err
			}
			_, err := e.g.saveChannel(ch, false)
			return err
		}
		return fmt.Errorf("missing route %s", id)
	}
	slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) })
	var calls atomic.Int32
	slotRoute(t, e, "beta", 2_000_000, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			poolReply(chatAPI)(w, r)
			return
		}
		// Replace the live card while the first response is still outstanding.
		if err := change("beta", 400, 3_000_000); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens":7}}`)
	})
	for i, id := range []string{"alpha", "beta"} {
		if err := change(id, (i+1)*100, (i+1)*1_000_000); err != nil {
			t.Fatal(err)
		}
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", strings.Replace(slotChain, `,"gamma"`, "", 1), 200)
	first := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"beta","fallback_models":[],"revision":1}`, 200)
	second := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	type evidence struct {
		Model     string `json:"upstream_model"`
		Threshold int64  `json:"context_threshold_tokens"`
		Zero      *bool  `json:"cache_read_zero"`
	}
	old := limitsLedgerEvent(t, e, first)
	latest := limitsLedgerEvent(t, e, second)
	var a, b []evidence
	if json.Unmarshal([]byte(old.AttemptsJSON), &a) != nil || len(a) != 2 || a[0].Model != "alpha" || a[0].Threshold != 100 || a[0].Zero != nil ||
		a[1].Model != "beta" || a[1].Threshold != 200 || a[1].Zero == nil || !*a[1].Zero ||
		old.CostPending || old.Microdollars == nil || *old.Microdollars != 36 || old.CacheReadTokens != nil {
		t.Errorf("first dispatch evidence or charge: %s", old.AttemptsJSON)
	}
	if json.Unmarshal([]byte(latest.AttemptsJSON), &b) != nil || len(b) != 1 || b[0].Model != "beta" || b[0].Threshold != 400 || b[0].Zero != nil ||
		latest.CostPending || latest.Microdollars == nil || *latest.Microdollars != 54 {
		t.Errorf("new card or missing cache report: %s", latest.AttemptsJSON)
	}
}

func TestSessionPriceEvidenceInvalidStoredThresholdPreservesRates(t *testing.T) {
	const card = `{"currency":"USD","input_microdollars_per_1m":2000000,"output_microdollars_per_1m":2000000,"context_threshold_tokens":%s}`
	for _, bad := range []string{`"100"`, "1.5", "null", "0", "-1", "9007199254740992", "false", "{}", "[]", "1e100"} {
		s := fmt.Sprintf(card, bad)
		rc := parseRateCard(&s)
		if rc == nil || rc.ContextThresholdTokens != nil || rc.InputMicrodollarsPer1M == nil || *rc.InputMicrodollarsPer1M != 2_000_000 || rc.OutputMicrodollarsPer1M == nil || *rc.OutputMicrodollarsPer1M != 2_000_000 {
			t.Fatalf("invalid threshold %s changed the stored rate card: %+v", bad, rc)
		}
	}
	badPrice := strings.Replace(fmt.Sprintf(card, "100"), "2000000", `"bad"`, 1)
	if rc := parseRateCard(&badPrice); rc != nil {
		t.Fatalf("accepted invalid price: %+v", rc)
	}
}
