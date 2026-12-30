package pricing

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
)

// An account that prefers CNY gets the CNY price of a model in place of the one in
// USD. Every use that the USD price can settle must then have a cost too: a price
// that lacks one amount would turn a known cost into an unknown one.
func TestCurrencyPriceSettlesWhatTheUSDPriceSettles(t *testing.T) {
	raw, err := os.ReadFile("../catalog/catalog_overlays.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Prices map[string]catalog.CardCurrencyPrice `json:"currency_price_overrides"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	caches := []struct {
		name            string
		marked, oneHour bool
	}{{"no cache breakpoint", false, false}, {"cache breakpoint", true, false}, {"one-hour cache breakpoint", true, true}}
	cat := catalog.NewEmbedded()
	entries, settled := 0, 0
	for key, price := range file.Prices {
		list, model, _ := strings.Cut(key, "/")
		rates := func(currency string) ResolvedRates {
			return Resolve(Request{Catalog: cat, CatalogID: list, Model: model, Policy: AccountBillingPolicy{PreferredCurrency: currency}})
		}
		usd, own := rates(""), rates(price.Currency)
		if usd.Currency != "USD" || own.Currency != price.Currency || own.Source != SourceCatalog {
			t.Errorf("%s: the prices are not used: %+v, %+v", key, usd, own)
			continue
		}
		entries++
		thresholds := []int64{0}
		for _, tier := range slices.Concat(usd.Tiers, own.Tiers) {
			if !slices.Contains(thresholds, tier.AboveTokens) {
				thresholds = append(thresholds, tier.AboveTokens)
			}
		}
		slices.Sort(thresholds)
		for _, above := range thresholds {
			for _, dim := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"} {
				usage := Usage{"input_tokens": 0, "output_tokens": 0}
				usage[dim] = float64(above + 1)
				if dim == "output_tokens" { // the prompt chooses the tier
					usage["input_tokens"] = float64(above + 1)
				}
				for _, cache := range caches {
					cost := func(r ResolvedRates) bool {
						micro, _, pending := ComputeMicrodollars(r.WithExplicitCache(cache.marked, cache.oneHour), usage)
						return micro != nil && !pending
					}
					if !cost(usd) {
						continue
					}
					settled++
					if !cost(own) {
						t.Errorf("%s: above %d tokens, %s, %s: a cost in USD and none in %s", key, above, dim, cache.name, price.Currency)
					}
				}
			}
		}
	}
	if entries == 0 || settled < entries*6 {
		t.Fatalf("only %d uses of %d entries were compared", settled, entries)
	}
}
