package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestOpenRouterListPriceAcceptsOnlyWhatIsDocumented(t *testing.T) {
	const base = `"prompt":"0.0000025","completion":"0.00001"`
	for name, tc := range map[string]struct {
		pricing       string
		known, stated bool
	}{
		"prompt and completion":    {`{` + base + `}`, true, true},
		"zero extras":              {`{` + base + `,"request":"0","image":"0","web_search":"0.01"}`, true, true},
		"same price for reasoning": {`{` + base + `,"internal_reasoning":"0.00001"}`, true, true},
		"context threshold":        {`{` + base + `,"overrides":[{"min_prompt_tokens":200000,"prompt":"0.000005"}]}`, true, true},
		"nothing":                  {``, false, false},
		"null":                     {`null`, false, false},
		"empty":                    {`{}`, false, false},
		"router":                   {`{"prompt":"-1","completion":"-1"}`, false, true},
		"completion missing":       {`{"prompt":"0.1"}`, false, true},
		"price per request":        {`{` + base + `,"request":"0.01"}`, false, true},
		"other price for audio":    {`{` + base + `,"audio":"0.0001"}`, false, true},
		"unknown item":             {`{` + base + `,"video_second":"0.1"}`, false, true},
		"number in place of text":  {`{"prompt":0.0000025,"completion":0.00001}`, false, true},
		"exponent":                 {`{"prompt":"2.5e-6","completion":"0.00001"}`, false, true},
		"other shape":              {`"free"`, false, true},
		"price by time of day":     {`{` + base + `,"overrides":[{"start_time":"00:00","prompt":"0.000001"}]}`, false, true},
		"threshold and time":       {`{` + base + `,"overrides":[{"min_prompt_tokens":200000,"start_time":"00:00","prompt":"0.000005"}]}`, false, true},
		"threshold twice":          {`{` + base + `,"overrides":[{"min_prompt_tokens":2,"prompt":"0.1"},{"min_prompt_tokens":2,"prompt":"0.2"}]}`, false, true},
		"overrides of other shape": {`{` + base + `,"overrides":{"a":1}}`, false, true},
		"1h price of other ratio":  {`{` + base + `,"input_cache_write_1h":"0.000005","overrides":[{"min_prompt_tokens":2,"prompt":"0.00001"}]}`, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			got := openrouterListPrice(compatibleModelItem{ID: "lab/chat", Pricing: json.RawMessage(tc.pricing)})
			if (got.quote != nil) != tc.known || got.stated != tc.stated {
				t.Fatalf("known=%t stated=%t, want %t %t", got.quote != nil, got.stated, tc.known, tc.stated)
			}
			if tc.known && (got.quote.Currency != "USD" || *got.quote.InputMicrosPer1M != 2_500_000 || *got.quote.OutputMicrosPer1M != 10_000_000) {
				t.Fatalf("quote: %+v", got.quote)
			}
		})
	}
	q := openrouterListPrice(compatibleModelItem{ID: "lab/chat", Pricing: json.RawMessage(`{` + base + `,"input_cache_read":"0.00000025","input_cache_write":"0.000003125","input_cache_write_1h":"0.000005","overrides":[{"min_prompt_tokens":200000,"prompt":"0.000005","input_cache_write_1h":"0.00001"}]}`)}).quote
	if q == nil || *q.CacheReadMicrosPer1M != 250_000 || *q.CacheWriteMicrosPer1M != 3_125_000 || *q.CacheWrite1hMicrosPer1M != 5_000_000 {
		t.Fatalf("cache prices: %+v", q)
	}
	if tier := q.Tiers[0]; tier.AboveTokens != 200_000 || *tier.InputMicrodollarsPer1M != 5_000_000 || *tier.OutputMicrodollarsPer1M != 10_000_000 || *tier.CacheReadMicrodollarsPer1M != 250_000 {
		t.Fatalf("a missing key must inherit the base price: %+v", tier)
	}
}

// OpenRouter's list has "0" for models with a price per song, per second of
// video or per image, and names a model that costs nothing ":free".
func TestOpenRouterZeroIsAPriceOnlyWhenItIsDeclared(t *testing.T) {
	for _, tc := range []struct {
		id, output, prompt, completion string
		known                          bool
	}{
		{"google/lyria-4", "text", "0", "0", false},
		{"bytedance/seedance-2.6", "video", "0", "0", false},
		{"lab/image", "image", "0", "0", false},
		{"lab/freedom-1", "text", "0", "0", false},
		{"lab/chat:free", "text", "0", "0", true},
		{"openrouter/free", "text", "0", "0", true},
		{"lab/tools", "text", "0.00000004", "0", false},
		{"lab/voice", "speech", "0.000015", "0", false},             // by character
		{"lab/listen", "transcription", "0.0000583333", "0", false}, // by second
		{"lab/voice-2", "speech", "0", "0.0025", false},
		{"lab/embed", "embeddings", "0.0000001", "0", true},
		{"lab/rerank", "rerank", "0.00000005", "0", true},
		{"lab/decide", "decisions", "0.00000002", "0", true},
	} {
		var item compatibleModelItem
		if err := json.Unmarshal([]byte(`{"id":"`+tc.id+`","architecture":{"output_modalities":["`+tc.output+`"]},"pricing":{"prompt":"`+tc.prompt+`","completion":"`+tc.completion+`"}}`), &item); err != nil {
			t.Fatal(err)
		}
		if got := openrouterListPrice(item); (got.quote != nil) != tc.known || !got.stated {
			t.Errorf("%s with %s/%s for %s: known=%t stated=%t, want known=%t", tc.id, tc.prompt, tc.completion, tc.output, got.quote != nil, got.stated, tc.known)
		}
	}
}

func TestListAmountIsExact(t *testing.T) {
	for text, want := range map[string]int64{"0.0000025": 2_500_000, "0.0000000000005": 1, "0.0000000000004": 0, "0": 0} {
		if got, ok := listAmount(text, 1); !ok || got != want {
			t.Errorf("%s = %d %t, want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"", " 1", "+1", "1,5", "0x1", "1/2", "NaN", "999999999999"} {
		if got, ok := listAmount(text, 1); ok {
			t.Errorf("%q was read as %d", text, got)
		}
	}
}

// A price that is not understood takes the price away and nothing else: the
// models of the list stay.
func TestListsCarryThePricesTheirProviderStates(t *testing.T) {
	read := func(id, base, body string) map[string]ModelCard {
		t.Helper()
		list, err := ListModelsWithCredential(context.Background(), id, "direct", "fixture-key", base,
			func(*manifest.Manifest, *http.Request) (*http.Response, error) {
				return catalogResponse(200, body), nil
			})
		if err != nil {
			t.Fatal(err)
		}
		return list.Cards
	}
	// Alibaba's reply names no currency, so its prices are not read.
	page := `{"output":{"total":1,"models":[{"model":"known","prices":[{"range_name":"Default","prices":[{"type":"input_token","price":"12"}]}]}]}}`
	if card, ok := read("qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", page)["known"]; !ok || card.Price != nil || card.PriceStated {
		t.Errorf("Alibaba card: %+v", card)
	}

	cards := read("openrouter", "", `{"data":[{"id":"a/known","pricing":{"prompt":"0.000001","completion":"0.000002"}},{"id":"a/odd","pricing":["x"]},{"id":"a/silent"},{"id":"a/song","pricing":{"prompt":"0","completion":"0"}}]}`)
	if p := cards["a/known"].Price; p == nil || *p.InputMicrosPer1M != 1_000_000 || p.Currency != "USD" {
		t.Errorf("OpenRouter price: %+v", p)
	}
	// What the console suggests is the same price, and nothing where that is unknown.
	if c := cards["a/known"]; c.SuggestedInputMicrosPer1M == nil || *c.SuggestedInputMicrosPer1M != 1_000_000 || *c.SuggestedOutputMicrosPer1M != 2_000_000 {
		t.Errorf("suggested price: %+v", c)
	}
	if c := cards["a/song"]; !c.PriceStated || c.Price != nil || c.SuggestedInputMicrosPer1M != nil || c.SuggestedRateSource != "" {
		t.Errorf("a fee by song became a price or a suggestion: %+v", c)
	}
	if cards["a/odd"].Price != nil || !cards["a/odd"].PriceStated || cards["a/silent"].PriceStated {
		t.Errorf("OpenRouter cards: %+v", cards)
	}
	// Another compatible list has no documented price, even in the same form.
	other := read("custom-relay", "https://relay.example.test/v1", `{"data":[{"id":"m","pricing":{"prompt":"0.000001","completion":"0.000002"}}]}`)
	if other["m"].Price != (*catalog.CardCurrencyPrice)(nil) || other["m"].PriceStated {
		t.Errorf("a relay's undocumented price was used: %+v", other["m"])
	}
}
