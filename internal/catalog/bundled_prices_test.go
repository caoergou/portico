package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func utc(text string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", text)
	if err != nil {
		panic(err)
	}
	return t
}

// The hours that DeepSeek and, for its DeepSeek models, Alibaba Cloud publish:
// 01:00-04:00 and 06:00-10:00 UTC from Monday to Friday are peak hours, and
// public holidays in China are not.
var peakMoments = map[string]bool{
	"2026-12-24 00:59": false, "2026-12-24 01:00": true, "2026-12-24 03:59": true,
	"2026-12-24 04:00": false, "2026-12-24 05:59": false, // noon in China
	"2026-12-24 06:00": true, "2026-12-24 09:59": true, "2026-12-24 10:00": false,
	"2026-12-24 17:00": false, "2026-12-25 02:00": true, // Friday
	"2026-12-26 02:00": false, "2026-12-27 07:00": false, // weekend
	"2027-10-01 02:00": false, "2027-10-07 07:00": false, "2027-10-08 02:00": true, // National Day holiday
	"2027-01-01 02:00": false, "2027-02-05 02:00": false, "2027-02-15 02:00": true,
	"2028-10-02 02:00": true, // a Monday of a year without a list is charged as a weekday
}

func checkPeakHours(t *testing.T, id string, s *OffPeakSchedule) {
	t.Helper()
	if s == nil || s.InputBps != 5_000 || s.OutputBps != 5_000 {
		t.Fatalf("%s: schedule %+v", id, s)
	}
	for text, peak := range peakMoments {
		if s.ActiveAt(utc(text)) == peak {
			t.Errorf("%s at %s UTC: peak must be %t", id, text, peak)
		}
	}
}

// https://api-docs.deepseek.com/quick_start/pricing (read 2026-12-24)
// This checks the shipping catalog. Update the expected prices and hours
// only when the provider changes its published terms.
func TestDeepSeekHasThePublishedPeakPriceAndHours(t *testing.T) {
	c := NewEmbedded()
	for id, want := range map[string][3]int64{
		"deepseek-v4-pro":   {1_320_000, 3_960_000, 44_000},
		"deepseek-flash":    {300_000, 1_200_000, 6_000},
		"deepseek-v4-flash": {300_000, 1_200_000, 6_000},
	} {
		card, ok := c.LookupCard("deepseek", id)
		if !ok || card.CacheReadMicrodollarsPer1M == nil {
			t.Fatalf("%s: %+v", id, card)
		}
		if got := [3]int64{*card.InputMicrodollarsPer1M, *card.OutputMicrodollarsPer1M, *card.CacheReadMicrodollarsPer1M}; got != want {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
		checkPeakHours(t, id, card.OffPeak)
		if !strings.Contains(card.OffPeak.Label, "01:00–04:00 and 06:00–10:00 UTC") || !strings.Contains(card.OffPeak.LabelZH, "09:00–12:00、14:00–18:00（北京时间）") {
			t.Errorf("%s: labels %q %q", id, card.OffPeak.Label, card.OffPeak.LabelZH)
		}
	}
}

// https://help.aliyun.com/zh/model-studio/model-pricing (read 2026-12-24): these
// models have peak hours in both regions, and the V4 Pro without a date has none.
func TestDeepSeekOnAlibabaHasThePublishedPeakHours(t *testing.T) {
	c := NewEmbedded()
	for _, provider := range []string{"alibaba-cn", "alibaba"} {
		found := map[string]int{}
		for _, card := range c.ListCards(provider) {
			if !strings.HasPrefix(card.ID, "deepseek-v4") {
				continue
			}
			name, dated := UndatedModel(card.ID)
			if !dated {
				name = card.ID
			}
			if card.OffPeak == nil {
				found[name+" without hours"]++
				continue
			}
			found[name]++
			checkPeakHours(t, provider+"/"+card.ID, card.OffPeak)
		}
		if found["deepseek-v4.1-flash"] != 3 || found["deepseek-v4-pro"] != 1 || found["deepseek-v4-flash"] != 1 {
			t.Errorf("%s: %v", provider, found)
		}
		if card, _ := c.LookupCard(provider, "deepseek-v4-pro"); card.OffPeak != nil || card.PriceSource != PriceSourceCatalog {
			t.Errorf("%s/deepseek-v4-pro has one price for all hours: %+v", provider, card)
		}
	}
}

// A price in another currency is either the peak price, like the one in USD, or
// says that the discount does not apply to it.
func TestCurrencyPricesFitTheDiscount(t *testing.T) {
	c := NewEmbedded()
	var written OverlayRules // builtinOverlays has the names in lower case
	if err := json.Unmarshal(embeddedOverlaysJSON, &written); err != nil {
		t.Fatal(err)
	}
	for key, override := range written.CurrencyPriceOverrides {
		provider, id, _ := strings.Cut(key, "/")
		card, ok := c.LookupCard(provider, id)
		if !ok || card.InputMicrodollarsPer1M == nil {
			t.Fatalf("%s is not in the catalog", key)
		}
		if card.OffPeak == nil || override.Flat {
			continue
		}
		if ratio := float64(*override.InputMicrosPer1M) / float64(*card.InputMicrodollarsPer1M); ratio < 6.3 || ratio > 7.7 {
			t.Errorf("%s: %s %d is not the peak price %d in USD", key, override.Currency, *override.InputMicrosPer1M, *card.InputMicrodollarsPer1M)
		}
	}
}

// Bills are computed from these prices. Each one belongs to a model of the catalog
// under exactly this name, is read as it is written, and names its source.
func TestCurrencyPricesAreCompleteAndNameTheirSource(t *testing.T) {
	var file map[string]json.RawMessage
	if err := json.Unmarshal(embeddedOverlaysJSON, &file); err != nil {
		t.Fatal(err)
	}
	var overrides map[string]struct {
		SourceURL string `json:"source_url"`
		ReadOn    string `json:"read_on"`
		CardCurrencyPrice
	}
	strict := json.NewDecoder(bytes.NewReader(file["currency_price_overrides"]))
	strict.DisallowUnknownFields() // a misspelled price would be left out in silence
	if err := strict.Decode(&overrides); err != nil {
		t.Fatal(err)
	}
	// Added before the table kept its sources. Do not add to this list.
	unsourced := []string{"alibaba-cn/deepseek-v4.1-flash", "alibaba-cn/deepseek-v4.1-flash-1214", "alibaba-cn/deepseek-v4-pro"}
	c := NewEmbedded()
	for key, p := range overrides {
		provider, id, _ := strings.Cut(key, "/")
		card, ok := c.LookupCard(provider, id)
		if !ok || card.ID != id {
			t.Errorf("%s is not in the catalog", key)
			continue
		}
		if got := card.Prices[p.Currency]; p.Currency != "CNY" || !reflect.DeepEqual(got, p.CardCurrencyPrice) {
			t.Errorf("%s: the catalog has %+v, want %+v", key, got, p.CardCurrencyPrice)
		}
		source, err := url.Parse(p.SourceURL)
		named := err == nil && source.Scheme == "https" && source.Hostname() != ""
		if _, err := time.Parse(time.DateOnly, p.ReadOn); (err != nil || !named) && !slices.Contains(unsourced, key) {
			t.Errorf("%s: source %q, read on %q", key, p.SourceURL, p.ReadOn)
		}
		// An amount is zero only where the one in USD is zero too. A zero
		// elsewhere is a price that was not read.
		usd := card.Prices["USD"]
		check := func(name string, amount, inUSD *int64, required bool) {
			switch {
			case amount == nil:
				if required {
					t.Errorf("%s: %s is missing", key, name)
				}
			case *amount < 0, *amount == 0 && (inUSD == nil || *inUSD != 0):
				t.Errorf("%s: %s is %d, and the price in USD is not zero", key, name, *amount)
			}
		}
		check("input", p.InputMicrosPer1M, usd.InputMicrosPer1M, true)
		check("output", p.OutputMicrosPer1M, usd.OutputMicrosPer1M, true)
		check("cache read", p.CacheReadMicrosPer1M, usd.CacheReadMicrosPer1M, false)
		check("cache write", p.CacheWriteMicrosPer1M, usd.CacheWriteMicrosPer1M, false)
		check("cache write 5m", p.CacheWrite5mMicrosPer1M, usd.CacheWrite5mMicrosPer1M, false)
		check("cache write 1h", p.CacheWrite1hMicrosPer1M, usd.CacheWrite1hMicrosPer1M, false)
		check("explicit cache read", p.ExplicitCacheReadMicrosPer1M, usd.ExplicitCacheReadMicrosPer1M, false)
		above := int64(0)
		for _, tier := range p.Tiers {
			if tier.AboveTokens <= above {
				t.Errorf("%s: the tier above %d does not follow %d", key, tier.AboveTokens, above)
			}
			above = tier.AboveTokens
			var same CardPriceTier
			if i := slices.IndexFunc(usd.Tiers, func(u CardPriceTier) bool { return u.AboveTokens == above }); i >= 0 {
				same = usd.Tiers[i]
			}
			check("input of a tier", tier.InputMicrodollarsPer1M, same.InputMicrodollarsPer1M, true)
			check("output of a tier", tier.OutputMicrodollarsPer1M, same.OutputMicrodollarsPer1M, true)
			check("cache read of a tier", tier.CacheReadMicrodollarsPer1M, same.CacheReadMicrodollarsPer1M, p.CacheReadMicrosPer1M != nil)
			check("cache write of a tier", tier.CacheWriteMicrodollarsPer1M, same.CacheWriteMicrodollarsPer1M, p.CacheWriteMicrosPer1M != nil)
		}
	}
}

func TestScheduleWithoutHoursOrDiscountNeverApplies(t *testing.T) {
	peak := []PeakHours{{Days: []string{"mon"}, StartMinuteUTC: 60, EndMinuteUTC: 120}}
	for name, s := range map[string]*OffPeakSchedule{
		"none": nil, "no hours": {InputBps: 5_000, OutputBps: 5_000}, "no factor": {Peak: peak}, "surcharge": {Peak: peak, InputBps: 20_000, OutputBps: 5_000},
	} {
		if s.ActiveAt(utc("2026-12-26 12:00")) {
			t.Errorf("%s gives a discount", name)
		}
	}
}

// https://help.aliyun.com/zh/model-studio/qwen3-8-max
// Keep these numbers tied to the published price. Recheck them against
// the source when the provider or the catalog's USD conversion changes.
func TestBundledDatedModelHasThePublishedPrice(t *testing.T) {
	c := NewEmbedded()
	for provider, want := range map[string][5]int64{
		"alibaba-cn": {1_650_000, 4_951_000, 206_250, 2_062_500, 137_500},
		"alibaba":    {2_000_000, 6_000_000, 250_000, 2_500_000, 170_000},
	} {
		// The page gives the version a second name with the full date.
		alias, _ := c.LookupCard(provider, "qwen3.8-max-2026-09-02")
		card, _ := c.LookupCard(provider, "qwen3.8-max-0902")
		if !reflect.DeepEqual(alias.Prices, card.Prices) || alias.ReleaseDate != card.ReleaseDate {
			t.Errorf("%s: the second name has %+v", provider, alias.Prices)
		}
		p := card.Prices["USD"]
		if !p.Complete() || p.CacheReadMicrosPer1M == nil || p.CacheWriteMicrosPer1M == nil || p.ExplicitCacheReadMicrosPer1M == nil {
			t.Fatalf("%s: %+v", provider, p)
		}
		// Both versions cost 12 CNY. Their USD prices differ by the rate of the conversion.
		if slices.ContainsFunc(card.WhatsNew, func(s string) bool { return strings.Contains(s, "price") }) {
			t.Errorf("%s claims a lower price: %v", provider, card.WhatsNew)
		}
		if got := [5]int64{*p.InputMicrosPer1M, *p.OutputMicrosPer1M, *p.CacheReadMicrosPer1M, *p.CacheWriteMicrosPer1M, *p.ExplicitCacheReadMicrosPer1M}; got != want {
			t.Errorf("%s: %v, want %v", provider, got, want)
		}
	}
	// A price belongs to the provider that states it. Others that sell a model of
	// the same name have their own.
	if card, ok := c.LookupCard("deepseek", "qwen3.8-max-0902"); ok || card.PriceSource != PriceSourceUnknown {
		t.Errorf("another provider answers for the model: %+v", card)
	}
}

// https://help.aliyun.com/zh/model-studio/qwen3-8-max (read 2026-12-24): the
// model and its dated version cost the same in Beijing. Singapore has its own
// price, which is not bundled in CNY.
func TestQwenMaxHasThePublishedPriceInCNY(t *testing.T) {
	c := NewEmbedded()
	for _, version := range []string{"", "-0902", "-2026-09-02"} {
		id := "qwen3.8-max" + version
		card, _ := c.LookupCard("alibaba-cn", id)
		p := card.Prices["CNY"]
		if !p.Complete() || p.CacheReadMicrosPer1M == nil || p.CacheWriteMicrosPer1M == nil || p.ExplicitCacheReadMicrosPer1M == nil {
			t.Fatalf("%s: %+v", id, p)
		}
		got := [5]int64{*p.InputMicrosPer1M, *p.OutputMicrosPer1M, *p.CacheReadMicrosPer1M, *p.CacheWriteMicrosPer1M, *p.ExplicitCacheReadMicrosPer1M}
		if want := [5]int64{12_000_000, 36_000_000, 1_500_000, 15_000_000, 1_000_000}; got != want {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
		if card, ok := c.LookupCard("alibaba", id); !ok || len(card.Prices) != 1 {
			t.Errorf("%s in Singapore: %+v", id, card.Prices)
		}
	}
}

// An announced price applies from its date on, in every view of the catalog.
func TestAnnouncedPriceAppliesFromItsDate(t *testing.T) {
	c := modelCardsCatalog(t)
	for day, want := range map[string]float64{"2026-12-31 23:59": 0.75, "2027-01-01 00:00": 1.5} {
		c.clock = func() time.Time { return utc(day) }
		model, _ := c.Lookup("google", "gemini-3.8-flash")
		card, _ := c.LookupCard("google", "gemini-3.8-flash")
		cards := c.ListCards("google")
		listed := cards[slices.IndexFunc(cards, func(m ModelInfoCard) bool { return m.ID == "gemini-3.8-flash" })]
		found := c.Search("gemini-3.8-flash", "google").Models[0].Model
		if *model.Input != want || float64(*card.InputMicrodollarsPer1M) != want*1e6 || float64(*listed.InputMicrodollarsPer1M) != want*1e6 || *found.Input != want {
			t.Errorf("%s: %v %v %v %v, want %v", day, *model.Input, *card.InputMicrodollarsPer1M, *listed.InputMicrodollarsPer1M, *found.Input, want)
		}
	}
}

// The catalog that an instance reads by itself has one price per context size:
// the lower one for DeepSeek, and none for some models.
func TestSyncKeepsPricesTheSyncedCatalogCannotState(t *testing.T) {
	// Sync always reads the process-wide, once-loaded embedded template.
	// Isolate this fixture so no other test or background sync can observe it.
	if os.Getenv("TOLLARCH_TEST_CATALOG_FIXTURE") != "1" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), "TOLLARCH_TEST_CATALOG_FIXTURE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sync with fixture: %v\n%s", err, out)
		}
		return
	}
	embeddedSnapshotJSON = modelCardsFixture
	if template := loadEmbeddedTemplate(); template.err != nil || template.sourceURL != "https://catalog.example.test/fixture" {
		t.Fatalf("expected the fixture as the embedded catalog, got %q (%v)", template.sourceURL, template.err)
	}
	c := New()
	synced := `{
		"deepseek":{"models":{"deepseek-v4-pro":{"name":"New name","cost":{"input":0.66,"output":1.98,"cache_read":0.022},"limit":{"context":7}}}},
		"google":{"models":{"gemini-3.8-flash":{"cost":{"input":1.5,"output":7.5}}}},
		"alibaba":{"models":{"deepseek-v4.1-flash":{"cost":{"input":0.3,"output":1.2},"prices":{"CNY":{"currency":"CNY","input_microdollars_per_1m":3,"output_microdollars_per_1m":4}}}}},
		"alibaba-cn":{"models":{"qwen-x":{"cost":{"input":1,"output":2}}}},
		"openai":{"models":{"gpt-5.4":{"cost":{"input":9,"output":10}}}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(synced)) }))
	defer server.Close()
	for range 2 { // every sync does it, not only the first
		if err := c.Sync(context.Background(), server.URL); err != nil {
			t.Fatal(err)
		}
	}
	c.clock = func() time.Time { return utc("2026-12-24 12:00") }
	pro, _ := c.LookupCard("deepseek", "deepseek-v4-pro")
	if *pro.InputMicrodollarsPer1M != 1_320_000 || *pro.CacheReadMicrodollarsPer1M != 44_000 || pro.DisplayName != "New name" || pro.ContextWindow != 7 {
		t.Errorf("the bundled price and the synced facts must meet: %+v", pro)
	}
	checkPeakHours(t, "deepseek-v4-pro after a sync", pro.OffPeak)
	if flash, _ := c.LookupCard("google", "gemini-3.8-flash"); *flash.InputMicrodollarsPer1M != 750_000 {
		t.Errorf("price before the announced date: %d", *flash.InputMicrodollarsPer1M)
	}
	c.clock = func() time.Time { return utc("2027-01-01 00:00") }
	if flash, _ := c.LookupCard("google", "gemini-3.8-flash"); *flash.InputMicrodollarsPer1M != 1_500_000 {
		t.Errorf("price on the announced date: %d", *flash.InputMicrodollarsPer1M)
	}
	for _, id := range []string{"qwen3.8-max-0902", "qwen3.8-max-2026-09-02"} {
		if card, ok := c.LookupCard("alibaba-cn", id); !ok || *card.InputMicrodollarsPer1M != 1_650_000 {
			t.Errorf("a model that the synced catalog lacks lost its price: %+v", card)
		}
	}
	if card, _ := c.LookupCard("openai", "gpt-5.4"); *card.InputMicrodollarsPer1M != 9_000_000 {
		t.Errorf("a price that the synced catalog can state must follow it: %+v", card)
	}
	if card, _ := c.LookupCard("alibaba", "deepseek-v4.1-flash"); card.OffPeak != nil || *card.InputMicrodollarsPer1M != 300_000 || *card.Prices["CNY"].InputMicrosPer1M != 3 {
		t.Errorf("a catalog with prices by currency is taken as it is: %+v", card)
	}
	// Each price has the date of the catalog that it comes from.
	bundled, now := loadEmbeddedTemplate().capturedAt, time.Now()
	if at := pro.PricedAt; !at.Equal(bundled) {
		t.Errorf("date of a bundled price: %s", at)
	}
	if card, _ := c.LookupCard("openai", "gpt-5.4"); card.PricedAt.Before(now.Add(-time.Minute)) || card.PricedAt.After(now) {
		t.Errorf("date of a synced price: %s", card.PricedAt)
	}
	if _, ok := c.LookupCard("volcengine", "deepseek-v4-1-flash-261214"); ok {
		t.Error("a provider that the synced catalog leaves out came back")
	}
}

// generate runs the generator on a first output without prices and a second
// output with one model per entry of costs.
func generate(t *testing.T, provider string, costs map[string]string) (map[string]snapshotModel, string) {
	t.Helper()
	dir := t.TempDir()
	first, second := map[string]any{}, map[string]any{}
	for id, cost := range costs {
		kind := "chat"
		if strings.HasPrefix(id, "embedding") {
			kind = "embedding"
		}
		if !strings.HasSuffix(id, "only in the second") {
			first[id] = map[string]any{"name": id, "cost": map[string]any{"input": 77, "output": 77}}
		}
		second[id] = map[string]any{"type": kind, "name": id, "canonical_id": "lab/" + id, "limit": map[string]any{"context": 1000}, "cost": json.RawMessage(cost),
			"capabilities": map[string]any{"tools": map[string]any{"supported": true}, "reasoning": map[string]any{"supported": true, "effort": []string{"low"}}},
			"modalities":   map[string]any{"input": []string{"text", "image/png", "application/pdf"}, "output": []string{"text"}}}
	}
	write := func(name string, models map[string]any) string {
		raw, err := json.Marshal(map[string]any{provider: map[string]any{"name": "Example", "models": models}})
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	out := filepath.Join(dir, "out.json")
	log, err := exec.Command("python3", "../../scripts/gen_catalog_snapshot.py", "--input", write("first.json", first), "--prices-input", write("second.json", second),
		"--output", out, "--captured-at", "2026-12-24").CombinedOutput()
	if err != nil {
		t.Fatalf("generator: %v\n%s", err, log)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot embeddedSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	pricesInput, err := os.ReadFile(filepath.Join(dir, "second.json"))
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.PricesURL == "" || snapshot.PricesSHA256 != fmt.Sprintf("%x", sha256.Sum256(pricesInput)) {
		t.Fatalf("source of the prices: %+v", snapshot.PricesURL)
	}
	return snapshot.Providers[provider].Models, string(log)
}

const weekdayPeak = `"utc_days":{"in":["mon","tue","wed","thu","fri"]},"any":[{"all":[{"utc_hours":{"gte":"01:00"}},{"utc_hours":{"lt":"04:00"}}]}],"not":{"holiday":{"equals":"CN"}}`

func priceJSON(in, out, rules string) string {
	return `{"text":{"input":{"price":` + in + `},"output":{"price":` + out + `}},"multipliers":[` + rules + `]}`
}

func TestGeneratorEvaluatesConditionsForAStandardRequest(t *testing.T) {
	known := map[string]struct {
		cost    string
		in, out float64
	}{
		"image threshold":   {priceJSON("1", "2", `{"when":{"context":{"gt":2.0}},"factor":{"image":2}}`), 1, 2},
		"plain":             {priceJSON("1", "2", ""), 1, 2},
		"service tier":      {priceJSON("1", "2", `{"when":{"service_tier":{"equals":"priority"}},"factor":2}`), 1, 2},
		"batch":             {priceJSON("1", "2", `{"when":{"batch":{"equals":true}},"factor":0.5}`), 1, 2},
		"global endpoint":   {priceJSON("1", "2", `{"when":{"not":{"region":{"equals":"global"}}},"factor":1.1}`), 1, 2},
		"other region":      {priceJSON("1", "2", `{"when":{"region":{"in":["us","eu"]}},"factor":{"text":1.1}}`), 1, 2},
		"until yesterday":   {priceJSON("1", "2", `{"when":{"date":{"lt":"2026-12-24"}},"factor":0.5}`), 1, 2},
		"promotion for now": {priceJSON("1", "2", `{"when":{"date":{"gte":"2026-12-01"},"not":{"batch":{"equals":true}}},"factor":{"text":{"input":0.5}}}`), 0.5, 2},
		"images only":       {priceJSON("1", "2", `{"when":{"megapixels":{"gt":2}},"factor":{"image":3}}`), 1, 2},
		"unknown but false": {priceJSON("1", "2", `{"when":{"moon":{"equals":"full"},"batch":{"equals":true}},"factor":3}`), 1, 2},
		"free":              {priceJSON("0", "0", ""), 0, 0}, // declared by its name
		"embedding":         {priceJSON("1", "0", ""), 1, 0},
	}
	unknown := map[string]string{
		"unrecognized context":  priceJSON("1", "2", `{"when":{"context":{"future_operator":"large"}},"factor":2}`),
		"unknown condition":     priceJSON("1", "2", `{"when":{"moon":{"equals":"full"}},"factor":3}`),
		"unknown operator":      priceJSON("1", "2", `{"when":{"region":{"near":"eu"}},"factor":3}`),
		"unknown in override":   `{"text":{"input":{"price":1,"overrides":[{"when":{"moon":{"equals":"full"}},"price":9}]},"output":{"price":2}}}`,
		"by character":          `{"text":{"input":{"price":1,"unit":"character"},"output":{"price":2}}}`,
		"no output price":       `{"text":{"input":{"price":1}}}`,
		"free input only":       priceJSON("0", "2", ""),
		"free text, paid video": `{"text":{"input":{"price":0},"output":{"price":0}},"video":{"input":{"price":1}}}`,
		"free answers":          priceJSON("1", "0", ""),
		"discarded rate":        priceJSON("1"+strings.Repeat("0", 308), "2", `{"when":{"utc_days":{"equals":"sat"}},"factor":2},{"when":{"utc_days":{"equals":"sun"}},"factor":3}`),
		"discarded threshold":   priceJSON("1", "2", `{"when":{"context":{"gt":2.0}},"factor":2},{"when":{"utc_days":{"equals":"sat"}},"factor":2},{"when":{"utc_days":{"equals":"sun"}},"factor":3}`),
		"three prices a week":   priceJSON("1", "2", `{"when":{"utc_days":{"in":["mon"]}},"factor":2},{"when":{"utc_days":{"in":["tue"]}},"factor":3}`),
		"uneven discount":       `{"text":{"input":{"price":1,"cache":{"read":0.1}},"output":{"price":2}},"multipliers":[{"when":{` + weekdayPeak + `},"factor":{"text":{"input":{"price":2}}}}]}`,
	}
	costs := map[string]string{}
	for id, tc := range known {
		costs[id] = tc.cost
	}
	for id, cost := range unknown {
		costs[id] = cost
	}
	models, log := generate(t, "example", costs)
	for id, tc := range known {
		if c := models[id].Cost; c.Input == nil || c.Output == nil || *c.Input != tc.in || *c.Output != tc.out {
			t.Errorf("%s: %+v", id, c)
		}
	}
	for id := range unknown {
		if c := models[id].Cost; c.Input != nil || c.Output != nil || !models[id].KeepPrice {
			t.Errorf("%s must have no price and keep that after a sync: %+v", id, models[id])
		}
		if !strings.Contains(log, "warning: example/"+id+": no price") {
			t.Errorf("no warning for %q in %s", id, log)
		}
	}
}

// The generator and DeclaredFree read the same list and must answer alike, also
// for a model that only one of the two outputs has.
func TestZeroIsAPriceOnlyWhenItIsDeclared(t *testing.T) {
	zero := priceJSON("0", "0", "")
	for provider, want := range map[string]map[string]bool{
		"openrouter":         {"google/lyria-4": false, "lab/chat:free": true, "lab/freedom-1": false},
		"kilo":               {"google/lyria-4": false, "openrouter/auto": false, "stealth/glyph-cluster": true, "kilo-auto/free": true},
		"google":             {"gemma-4-31b-it": true, "lyria-4": false, "lyria-5, only in the second": false},
		"zai-coding-plan":    {"glm-6": true}, // every model of a subscription
		"example":            {"chat": false, "chat-free": true},
		"openrouter-example": {"stealth/glyph-cluster": false}, // listed for another provider
	} {
		costs := map[string]string{}
		for id := range want {
			costs[id] = zero
		}
		models, log := generate(t, provider, costs)
		raw := map[string]apiProvider{provider: {Models: map[string]apiModel{}}}
		for id, free := range want {
			if got := models[id].Cost.Input != nil; got != free {
				t.Errorf("generator: %s/%s is priced: %t, want %t", provider, id, got, free)
			}
			if warned := strings.Contains(log, "warning: "+provider+"/"+id+": no price, a zero that is not declared as free"); warned == free {
				t.Errorf("generator: %s/%s: warned %t in %s", provider, id, warned, log)
			}
			if got := DeclaredFree(provider, id); got != free {
				t.Errorf("DeclaredFree(%s, %s) = %t, want %t", provider, id, got, free)
			}
			var m apiModel
			m.Cost.Input, m.Cost.Output = new(float64), new(float64)
			raw[provider].Models[id] = m
		}
		dropUndeclaredZeros(raw)
		for id, free := range want {
			_, known := loadEmbeddedTemplate().providers[provider]
			if got := raw[provider].Models[id].Cost.Input != nil; got != (free || !known) {
				t.Errorf("sync: %s/%s is priced: %t", provider, id, got)
			}
		}
	}
}

// Every zero in the bundled catalog has a page that declares it, and the list has
// no entry that the catalog no longer needs.
func TestBundledZeroPricesAreDeclared(t *testing.T) {
	c := NewEmbedded()
	used := map[string]bool{}
	for provider := range c.providers {
		for _, card := range c.ListCards(provider) {
			if card.InputMicrodollarsPer1M == nil || *card.InputMicrodollarsPer1M != 0 || *card.OutputMicrodollarsPer1M != 0 {
				continue
			}
			used[provider], used[provider+"/"+card.ID] = true, true
			if !DeclaredFree(provider, card.ID) {
				t.Errorf("%s/%s costs 0 and nothing declares it", provider, card.ID)
			}
		}
	}
	for provider, listed := range freeProviders() {
		if listed.Why == "" || !strings.HasPrefix(listed.Source, "https://") {
			t.Errorf("%s: no reason or source", provider)
		}
		if !used[provider] {
			t.Errorf("%s has no free model", provider)
		}
		for _, id := range listed.Models {
			if !used[provider+"/"+id] || namedFree.MatchString(id) {
				t.Errorf("%s/%s needs no entry", provider, id)
			}
		}
	}
	for _, id := range []string{"kilo/google/lyria-4", "kilo/openrouter/auto", "gitlab/duo-chat-opus-5-5", "inferx/Agents-A1", "edenai/command-a-vision-07-2025", "regolo-ai/deepseek-ocr-2"} {
		provider, model, _ := strings.Cut(id, "/")
		if card, ok := c.LookupCard(provider, model); !ok || card.InputMicrodollarsPer1M != nil {
			t.Errorf("%s has a fee that the catalog cannot state: %+v", id, card)
		}
	}
}

func TestGeneratorKeepsWhatVariesWithTheRequest(t *testing.T) {
	models, _ := generate(t, "example", map[string]string{
		"half off, by surcharge": priceJSON("1", "2", `{"when":{`+weekdayPeak+`},"factor":2}`),
		"half off, by discount":  priceJSON("2", "4", `{"when":{"not":{`+weekdayPeak+`}},"factor":{"text":0.5}}`),
		"promotion ends":         priceJSON("2", "4", `{"when":{"date":{"lt":"2027-01-01"}},"factor":0.5}`),
		"tiers and cache": `{"text":{"input":{"price":1,"cache":{"read":0.2,"write":{"5m":1.25,"1h":2},"explicit":{"read":0.1}},"overrides":[{"when":{"context":{"gt":200000}},"price":2,"cache":{"read":0.4}}]},
			"output":{"price":3,"overrides":[{"when":{"context":{"gte":200000}},"price":4},{"when":{"context":{"gt":200000},"batch":{"equals":true}},"price":1}]}}}`,
		"embedding, only in the second": priceJSON("1", "0", ""),
	})
	for _, id := range []string{"half off, by surcharge", "half off, by discount"} {
		m := models[id]
		if *m.Cost.Input != 2 || *m.Cost.Output != 4 || m.OffPeak == nil || m.OffPeak.InputBps != 5_000 || !m.KeepPrice {
			t.Fatalf("%s: %+v", id, m)
		}
		for text, peak := range map[string]bool{"2026-12-24 01:00": true, "2026-12-24 04:00": false, "2026-12-26 02:00": false, "2027-10-01 02:00": false} {
			if m.OffPeak.ActiveAt(utc(text)) == peak {
				t.Errorf("%s at %s: peak must be %t", id, text, peak)
			}
		}
	}
	if m := models["promotion ends"]; *m.Cost.Input != 1 || len(m.LaterPrices) != 1 || m.LaterPrices[0].From != "2027-01-01" || *m.LaterPrices[0].Cost.Input != 2 {
		t.Errorf("announced price: %+v", m)
	}
	m := models["tiers and cache"]
	if len(m.Cost.Tiers) != 1 || *m.Cost.CacheWrite != 1.25 || *m.Cost.ExplicitCacheRead != 0.1 {
		t.Fatalf("cost: %+v", m.Cost)
	}
	if tier := m.Cost.Tiers[0]; tier.AboveTokens != 200_000 || *tier.Input != 2 || *tier.Output != 4 || *tier.CacheRead != 0.4 || *tier.CacheWrite != 1.25 {
		t.Errorf("tier: %+v", tier)
	}
	added := models["embedding, only in the second"]
	if !added.KeepPrice || added.Limit.Context != 1000 || added.CanonicalID == "" || !*added.ToolCall || len(added.ReasoningOptions) != 1 || strings.Join(added.Modalities.Input, ",") != "text,image,pdf" {
		t.Errorf("facts of an added model: %+v", added)
	}
}
