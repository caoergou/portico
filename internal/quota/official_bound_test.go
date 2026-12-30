package quota

import (
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

// What is held for a request at an official price covers every cost that it can
// have: a long prompt, a prompt from the cache, one written to it, any hour.
func TestTheHoldCoversEveryCostOfAnOfficialPrice(t *testing.T) {
	cat := catalog.NewEmbedded()
	links, tiered := 0, 0
	for _, list := range []string{"openai", "anthropic", "google", "deepseek", "alibaba", "alibaba-cn", "zai", "zhipuai", "moonshotai", "minimax", "xai", "volcengine"} {
		for _, id := range cat.Models(list) {
			for _, currency := range []string{"", "CNY"} {
				factor := int64(8_000)
				rates := pricing.Resolve(pricing.Request{Catalog: cat, Official: &pricing.OfficialLink{List: list, Model: id},
					Policy: pricing.AccountBillingPolicy{PreferredCurrency: currency, CostFactorBPS: &factor}})
				if rates.Source == pricing.SourceUnknown {
					continue
				}
				links++
				if len(rates.Tiers) > 0 {
					tiered++
				}
				for _, input := range []int64{1_000, 200_000, 272_001, 1_000_000} {
					held, err := ManagedAmount(rates, input, 8_000, 1)
					if err != nil {
						t.Fatalf("%s/%s: %v", list, id, err)
					}
					for _, cached := range []string{"", "cache_read_tokens", "cache_write_tokens"} {
						usage := pricing.Usage{"input_tokens": float64(input), "output_tokens": 8_000}
						if cached != "" {
							usage["input_tokens"], usage[cached] = 0, float64(input)
						}
						for hour := range 24 {
							at := time.Date(2026, 12, 24, hour, 30, 0, 0, time.UTC)
							if cost, _, pending := pricing.ComputeMicrodollars(rates.At(at), usage); !pending && *cost > held {
								t.Fatalf("%s/%s %s: %d tokens %q at %d h cost %d, held %d", list, id, currency, input, cached, hour, *cost, held)
							}
						}
					}
				}
			}
		}
	}
	if links < 300 || tiered < 30 {
		t.Fatalf("only %d prices, %d with a long-context price", links, tiered)
	}
}
