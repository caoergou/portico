package provider

import (
	"encoding/json"
	"math/big"
	"regexp"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
)

// Prices that a supplier states in its own model list. A price decides whether
// a request is refused and what a member is charged, so each reader accepts only
// what the supplier documents. Anything else, such as another unit, item or
// range, gives no price at all.

// listPrice is what one model of a list says about its price.
type listPrice struct {
	quote *catalog.CardCurrencyPrice // nil when there is none, or it was not understood
	// stated reports that the list has a price for the model. A price that is
	// stated and not understood replaces an older one with "unknown".
	stated bool
}

var plainDecimal = regexp.MustCompile(`^\d{1,12}(?:\.\d{1,18})?$`)

// listAmount converts a decimal amount for perTokens tokens to millionths of
// the currency for 1M tokens, rounded half up.
func listAmount(text string, perTokens int64) (int64, bool) {
	if !plainDecimal.MatchString(text) {
		return 0, false
	}
	amount, ok := new(big.Rat).SetString(text)
	if !ok {
		return 0, false
	}
	amount.Mul(amount, big.NewRat(1_000_000*1_000_000, perTokens))
	twice := new(big.Int).Lsh(amount.Num(), 1)
	twice.Add(twice, amount.Denom())
	micros := twice.Quo(twice, new(big.Int).Lsh(amount.Denom(), 1))
	if !micros.IsInt64() || micros.Int64() > maxSuggestedMicrosPer1M {
		return 0, false
	}
	return micros.Int64(), true
}

// openrouterListPrice reads the pricing object of a model: USD per token, as
// text. "-1" is a router without a price of its own.
// https://openrouter.ai/docs/guides/overview/models (read 2026-12-24)
func openrouterListPrice(item compatibleModelItem) listPrice {
	raw := item.Pricing
	if text := strings.TrimSpace(string(raw)); text == "" || text == "null" || text == "{}" {
		return listPrice{}
	}
	unknown := listPrice{stated: true}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return unknown
	}
	var overrides []map[string]json.RawMessage
	if entry, ok := fields["overrides"]; ok && json.Unmarshal(entry, &overrides) != nil {
		return unknown
	}
	delete(fields, "overrides")
	base, ok := openrouterPrices(fields)
	if !ok || base["prompt"] == nil || base["completion"] == nil || !openrouterZeroIsPrice(item, *base["prompt"], *base["completion"]) {
		return unknown
	}
	quote := &catalog.CardCurrencyPrice{
		Currency: "USD", InputMicrosPer1M: base["prompt"], OutputMicrosPer1M: base["completion"],
		CacheReadMicrosPer1M: base["input_cache_read"], CacheWriteMicrosPer1M: base["input_cache_write"],
		CacheWrite1hMicrosPer1M: base["input_cache_write_1h"],
	}
	for _, entry := range overrides {
		// Only a context threshold can be billed. Prices by time of day, and
		// conditions added later, make the price of the whole model unknown.
		var above int64
		if json.Unmarshal(entry["min_prompt_tokens"], &above) != nil || above <= 0 {
			return unknown
		}
		own := map[string]json.RawMessage{}
		for key, value := range fields {
			own[key] = value // a missing key inherits the base price
		}
		for key, value := range entry {
			if key != "min_prompt_tokens" {
				own[key] = value
			}
		}
		tier, ok := openrouterPrices(own)
		if !ok || !sameRatio(base["input_cache_write_1h"], base["prompt"], tier["input_cache_write_1h"], tier["prompt"]) {
			return unknown
		}
		quote.Tiers = append(quote.Tiers, catalog.CardPriceTier{
			AboveTokens: above, InputMicrodollarsPer1M: tier["prompt"], OutputMicrodollarsPer1M: tier["completion"],
			CacheReadMicrodollarsPer1M: tier["input_cache_read"], CacheWriteMicrodollarsPer1M: tier["input_cache_write"],
		})
	}
	seen := map[int64]bool{}
	for _, t := range quote.Tiers {
		if seen[t.AboveTokens] {
			return unknown
		}
		seen[t.AboveTokens] = true
	}
	return listPrice{quote: quote, stated: true}
}

// openrouterZeroIsPrice reports whether the zeros among the two prices are
// prices. The list also has "0" for a model with a fee by image, second or
// character. Embeddings, rankings and decisions have no billed output.
func openrouterZeroIsPrice(item compatibleModelItem, prompt, completion int64) bool {
	if completion == 0 && prompt > 0 && item.Architecture != nil && len(item.Architecture.OutputModalities) == 1 {
		switch item.Architecture.OutputModalities[0] {
		case "embeddings", "rerank", "decisions":
			return true
		}
	}
	return prompt > 0 && completion > 0 || catalog.DeclaredFree("openrouter", item.ID)
}

// openrouterPrices reads the documented keys. Usage does not tell images, audio
// or reasoning apart from other tokens, so a separate price for them is
// accepted only when it is the same. A web search is a separate service.
func openrouterPrices(fields map[string]json.RawMessage) (map[string]*int64, bool) {
	out := make(map[string]*int64, len(fields))
	for key, raw := range fields {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			return nil, false
		}
		micros, ok := listAmount(text, 1)
		if !ok {
			return nil, false
		}
		out[key] = &micros
	}
	twin := map[string]string{
		"image": "prompt", "image_token": "prompt", "audio": "prompt", "input_audio_cache": "input_cache_read",
		"internal_reasoning": "completion", "image_output": "completion", "audio_output": "completion",
	}
	for key, micros := range out {
		switch key {
		case "prompt", "completion", "input_cache_read", "input_cache_write", "input_cache_write_1h", "web_search":
			continue
		}
		same := out[twin[key]]
		if *micros != 0 && (same == nil || *same != *micros) {
			return nil, false
		}
	}
	return out, true
}

// sameRatio reports whether a/b equals c/d, or neither a nor c is stated.
func sameRatio(a, b, c, d *int64) bool {
	if a == nil || c == nil || b == nil || d == nil {
		return a == nil && c == nil
	}
	left := new(big.Int).Mul(big.NewInt(*a), big.NewInt(*d))
	return left.Cmp(new(big.Int).Mul(big.NewInt(*c), big.NewInt(*b))) == 0
}
