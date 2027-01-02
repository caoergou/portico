package catalog

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Sites of a maker that publishes one price list for each.
const (
	SiteChina  = "china"
	SiteGlobal = "global"
)

// maker is a company that publishes prices for models of its own.
type maker struct {
	name, zhName string
	lists        []makerList
	// stems start the names of its own models. A maker that also runs a cloud
	// sells models of others on the same list.
	stems []string
	// aliases are other names that the resellers of the bundled catalog put before "/"
	// for this maker. Each was checked against the models that it stands before.
	aliases []string
}

type makerList struct {
	id, site, name string // name replaces that of the maker
	// yuan marks a list without a site that states its prices in CNY.
	yuan bool
}

// inUSD reports whether the maker states the prices of this list in USD. The USD
// amounts that the catalog has for the other lists are converted from CNY at a
// rate of its own, so they are no price that the maker published.
func (l makerList) inUSD() bool { return l.site != SiteChina && !l.yuan }

// makers is not the ranking table firstPartyStems: a reseller must never be in
// it, because its price would be shown as the official one.
var makers = []maker{
	{name: "OpenAI", lists: []makerList{{id: "openai"}}},
	{name: "Anthropic", lists: []makerList{{id: "anthropic"}}},
	{name: "Google", lists: []makerList{{id: "google"}}},
	{name: "DeepSeek", lists: []makerList{{id: "deepseek"}}},
	{name: "xAI", lists: []makerList{{id: "xai"}}, aliases: []string{"x-ai"}},
	{name: "Mistral AI", lists: []makerList{{id: "mistral"}}, stems: []string{"mistral", "ministral", "magistral", "mixtral", "codestral", "devstral", "pixtral", "voxtral", "open-mistral", "open-mixtral"}, aliases: []string{"mistralai"}},
	{name: "Meta", lists: []makerList{{id: "meta"}}, stems: []string{"muse", "llama"}},
	{name: "Cohere", lists: []makerList{{id: "cohere"}}},
	{name: "Perplexity", lists: []makerList{{id: "perplexity"}}, stems: []string{"sonar"}},
	{name: "Alibaba Cloud", zhName: "阿里云", lists: []makerList{{id: "alibaba", site: SiteGlobal}, {id: "alibaba-cn", site: SiteChina}}, stems: []string{"qwen", "qwq", "qvq"}},
	{name: "Zhipu AI", zhName: "智谱 AI", lists: []makerList{{id: "zai", site: SiteGlobal, name: "Z.AI"}, {id: "zhipuai", site: SiteChina}}, stems: []string{"glm"}, aliases: []string{"z-ai"}},
	{name: "Moonshot AI", zhName: "月之暗面", lists: []makerList{{id: "moonshotai", site: SiteGlobal}, {id: "moonshotai-cn", site: SiteChina}}, stems: []string{"kimi", "moonshot"}},
	{name: "MiniMax", lists: []makerList{{id: "minimax", site: SiteGlobal}, {id: "minimax-cn", site: SiteChina}}, stems: []string{"minimax"}},
	{name: "StepFun", zhName: "阶跃星辰", lists: []makerList{{id: "stepfun-ai", site: SiteGlobal}, {id: "stepfun", site: SiteChina}}, stems: []string{"step"}},
	{name: "Xiaomi", zhName: "小米", lists: []makerList{{id: "xiaomi"}}, stems: []string{"mimo"}},
	{name: "Volcengine", zhName: "火山引擎", lists: []makerList{{id: "volcengine", yuan: true}}, stems: []string{"doubao", "seed"}},
	{name: "Tencent", zhName: "腾讯", lists: []makerList{{id: "tencent-tokenhub", yuan: true}}, stems: []string{"hy", "hunyuan"}, aliases: []string{"tencent"}},
}

// PriceList names one price list of the catalog. Official means that its owner
// made the model in question.
type PriceList struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	DisplayNames map[string]string `json:"display_names,omitempty"`
	Site         string            `json:"site,omitempty"`
	Official     bool              `json:"official,omitempty"`
	maker        string
}

// OfficialPrice is the entry of a model on a list of its maker. Undated is true
// when only the model without the date of the name asked for has a price.
type OfficialPrice struct {
	List    PriceList `json:"list"`
	Model   string    `json:"model"`
	Undated bool      `json:"undated,omitempty"`
}

func (m maker) made(key string) bool {
	return len(m.stems) == 0 || slices.ContainsFunc(m.stems, func(s string) bool { return strings.HasPrefix(key, s) })
}

func (m maker) list(l makerList, official bool) PriceList {
	out := PriceList{ID: l.id, Name: m.name, Site: l.site, Official: official, maker: m.name}
	if l.name != "" {
		out.Name = l.name
	} else if m.zhName != "" {
		out.DisplayNames = map[string]string{"en": m.name, "zh-CN": m.zhName}
	}
	return out
}

// PriceListFor names the list that has the price of a model.
func (c *Catalog) PriceListFor(id, model string) PriceList {
	for _, m := range makers {
		for _, l := range m.lists {
			if l.id == id {
				return m.list(l, m.made(officialKey(model)))
			}
		}
	}
	out := PriceList{ID: id, Name: id}
	if c != nil {
		c.mu.RLock()
		if name := c.names[id]; name != "" {
			out.Name = name
		}
		c.mu.RUnlock()
	}
	return out
}

var (
	freeVariantRe     = regexp.MustCompile(`(?:^|[^a-z])free(?:[^a-z]|$)|免费`)
	officialKeyDashes = strings.NewReplacer(".", "-", "_", "-")
	bedrockVendorPfx  = [...]string{
		"anthropic.", "amazon.", "meta.", "mistral.", "cohere.", "ai21.",
		"deepseek.", "google.", "minimax.", "moonshot.", "moonshotai.",
		"nvidia.", "openai.", "qwen.", "writer.", "xai.", "zai.",
	}
)

// stripCloudPrefixes removes at most one regional inference-profile prefix and
// one Bedrock vendor dot prefix from an already lowercased model name. Bedrock
// DeepSeek IDs omit "deepseek-" after the dot (e.g. "deepseek.v3.2"), so the
// stem is preserved when missing to match canonical and maker names.
func stripCloudPrefixes(s string) string {
	for _, prefix := range browseRegionalPfx {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			s = rest
			break
		}
	}
	for _, vendor := range bedrockVendorPfx {
		if rest, ok := strings.CutPrefix(s, vendor); ok {
			if vendor == "deepseek." && rest != "" && !strings.HasPrefix(rest, "deepseek") {
				return "deepseek-" + rest
			}
			return rest
		}
	}
	return s
}

// normalizePDecimal converts digit-p-digit version markers (such as "qwen3p8")
// into digit-sep-digit. When no pattern is present it returns s without allocating.
func normalizePDecimal(s string, sep byte) string {
	var buf []byte
	for i := 1; i+1 < len(s); i++ {
		if s[i] == 'p' && s[i-1] >= '0' && s[i-1] <= '9' && s[i+1] >= '0' && s[i+1] <= '9' {
			if buf == nil {
				buf = []byte(s)
			}
			buf[i] = sep
		}
	}
	if buf == nil {
		return s
	}
	return string(buf)
}

// officialKey is a model name without what a reseller writes around it. It keeps
// a date, which can have a price of its own. It is empty when the name says that
// this is a variant with another price.
func officialKey(raw string) string {
	s := bedrockVersionSuffixRe.ReplaceAllString(strings.ToLower(strings.TrimSpace(raw)), "")
	if freeVariantRe.MatchString(s) || strings.Contains(strings.TrimPrefix(s, "model:"), ":") {
		return ""
	}
	s = strings.ToLower(CleanRelayModelSlug(s))
	s = s[strings.LastIndexByte(s, '/')+1:]
	s = stripCloudPrefixes(s)
	s = normalizePDecimal(s, '-')
	return officialKeyDashes.Replace(s)
}

// indexOfficial finds the entries that makers have for their own models. Two
// entries of one list under the same name leave it open which is meant.
func indexOfficial(entries []SearchEntry) map[string][]int {
	out, twice := map[string][]int{}, map[string]bool{}
	for _, m := range makers {
		for _, l := range m.lists {
			for i, e := range entries {
				if e.ProviderID != l.id {
					continue
				}
				key := officialKey(e.Model.ID)
				if key == "" || !m.made(key) {
					continue
				}
				if at := out[key]; len(at) > 0 {
					last := entries[at[len(at)-1]].ProviderID
					twice[key] = twice[key] || last == l.id || !slices.ContainsFunc(m.lists, func(o makerList) bool { return o.id == last })
				}
				out[key] = append(out[key], i)
			}
		}
	}
	for key := range twice {
		if twice[key] {
			delete(out, key)
		}
	}
	return out
}

// OfficialPrices returns the prices that the maker of a model publishes for it,
// one for each of its sites. It returns none when the maker is not certain, or
// when an entry has no complete price. The price of another reseller is never
// among them. account is the list of the account that asks, if it has one: an
// account at the maker itself already has the maker's price.
func (c *Catalog) OfficialPrices(name, account string) []OfficialPrice {
	return c.officialOffers(name, account, "USD", "CNY")
}

// OtherPublishedCurrencies lists quotes unavailable under the contract.
// A price in the chosen currency or USD means the failure is not currency.
// Regional variants, guesses at dates and converted prices are not quotes.
func (c *Catalog) OtherPublishedCurrencies(name, chosen string) []string {
	if c == nil {
		return nil
	}
	var currencies []string
	for _, p := range c.officialPrices(officialKey(name), false) {
		if !sameOfficialName(name, p) {
			continue
		}
		card, _ := c.LookupCard(p.List.ID, p.Model)
		for currency := range card.Prices {
			q, converted := PublishedQuote(card, currency)
			if q.Currency == currency && q.Complete() && !converted && !slices.Contains(currencies, currency) {
				if currency == chosen || currency == "USD" {
					return nil
				}
				currencies = append(currencies, currency)
			}
		}
	}
	slices.Sort(currencies)
	return currencies
}

func (c *Catalog) officialOffers(name, account string, currencies ...string) []OfficialPrice {
	if c == nil {
		return nil
	}
	key := officialKey(name)
	out := c.officialPrices(key, false, currencies...)
	if undated, ok := UndatedModel(key); ok && len(out) == 0 {
		out = c.officialPrices(undated, true, currencies...)
	}
	if len(out) > 0 && account != "" && c.PriceListFor(account, name).maker == out[0].List.maker {
		return nil
	}
	return out
}

// OfficialMatch returns the one entry that the maker of a model publishes under that
// name, for an account that charges in currency. Only case, a dot and a dash for each
// other, and that maker in front of a "/" may differ. The maker decides which entries
// count, and the currency then chooses among its sites. Whatever else a reseller
// writes around a name can mean another price, so it needs a decision: another prefix,
// a region, a version of a cloud, a date that the maker has no price for. So does an
// entry whose maker publishes neither a price in that currency nor one in USD.
func (c *Catalog) OfficialMatch(name, currency string) (match OfficialPrice, ok bool) {
	if c == nil {
		return OfficialPrice{}, false
	}
	exact, twice := false, false
	for _, p := range c.officialPrices(officialKey(name), false) {
		card, _ := c.LookupCard(p.List.ID, p.Model)
		q, converted := PublishedQuote(card, currency)
		if !sameOfficialName(name, p) || converted || !q.Complete() {
			continue
		}
		// The site that publishes in the currency of the account is before the other one.
		switch own := q.Currency == currency; {
		case !ok || own && !exact:
			match, ok, exact, twice = p, true, own, false
		case own == exact:
			twice = true
		}
	}
	if twice {
		return OfficialPrice{}, false
	}
	return match, ok
}

// PublishedQuote returns the price of an entry from which an account that charges in
// currency starts: the one that the maker publishes in that currency, or else the one
// in USD. The catalog has a price in another currency only when somebody published it,
// and never works one out. A list in USD can hold converted amounts, and converted
// says so. A flat price is the one outside peak hours. It is taken in no currency, so
// an entry with nothing else has no price here.
func PublishedQuote(card ModelInfoCard, currency string) (q CardCurrencyPrice, converted bool) {
	for _, cur := range []string{currency, "USD"} {
		if q := card.Prices[cur]; q.Complete() && !q.Flat {
			return q, cur == "USD" && slices.ContainsFunc(makers, func(m maker) bool {
				return slices.ContainsFunc(m.lists, func(l makerList) bool { return l.id == card.ProviderID && !l.inUSD() })
			})
		}
	}
	return CardCurrencyPrice{}, false
}

// sameOfficialName reports whether name is that of the entry, alone or after its maker.
func sameOfficialName(name string, p OfficialPrice) bool {
	name = strings.TrimSpace(name)
	if prefix, rest, ok := strings.Cut(name, "/"); ok && isMaker(prefix, p.List.maker) {
		name = rest
	}
	fold := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), ".", "-") }
	return fold(name) == fold(p.Model)
}

// isMaker reports whether s is the ID of a list of the maker, or an alias of it. No
// other spelling counts: one that nobody checked can be the name of a reseller.
func isMaker(s, name string) bool {
	return slices.ContainsFunc(makers, func(m maker) bool {
		return m.name == name && (slices.ContainsFunc(m.lists, func(l makerList) bool { return strings.EqualFold(l.id, s) }) ||
			slices.ContainsFunc(m.aliases, func(a string) bool { return strings.EqualFold(a, s) }))
	})
}

// officialPrices returns the entries with a complete price in one of the currencies, or
// in any currency when none is named.
func (c *Catalog) officialPrices(key string, undated bool, currencies ...string) (out []OfficialPrice) {
	c.mu.RLock()
	index := c.index
	c.mu.RUnlock()
	for _, at := range index.official[key] {
		e := index.entries[at]
		card, ok := c.LookupCard(e.ProviderID, e.Model.ID)
		among := currencies
		if len(among) == 0 {
			among = slices.Collect(maps.Keys(card.Prices))
		}
		if !ok || !slices.ContainsFunc(among, func(cur string) bool { return card.Prices[cur].Complete() }) {
			continue
		}
		out = append(out, OfficialPrice{List: c.PriceListFor(e.ProviderID, e.Model.ID), Model: e.Model.ID, Undated: undated})
	}
	return out
}
