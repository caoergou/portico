package catalog

import (
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const searchLimit = 40

type SearchEntry struct {
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	Model        Model  `json:"model"`
}

type SearchResult struct {
	Models        []SearchEntry `json:"models"`
	Truncated     bool          `json:"truncated"`
	Available     bool          `json:"available"`
	LoadedAt      *time.Time    `json:"loaded_at,omitempty"`
	RefreshFailed bool          `json:"refresh_failed,omitempty"`
}

var (
	browseNonChatRe       = regexp.MustCompile(`(?i)(?:^|[-_/.\s])(?:embed|embedding|embeddings|rerank|reranker|text2vec|bge|gte|tts|asr|whisper|paraformer|cosyvoice|sensevoice|wanx\d*|wan2\.\d+|z-image|flux|dall-e|imagen|cogview\d*|cogvideo\d*|stable-diffusion|sdxl|kolors|seedream|seedance|vl-ocr|paddleocr|omni-moderation|text-moderation)(?:$|[-_/.\s\d])`)
	browseSnapshotTrailRe = regexp.MustCompile(`-(?:20\d{2}-\d{2}-\d{2}|20\d{6}|(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01]))(?:-v\d+(?::\d+)?)?$`)
	browseParamTokenRe    = regexp.MustCompile(`(?i)\b(?:\d+(?:\.\d+)?b|a\d+b|\d+k)\b`)
	browseGenVersionRe    = regexp.MustCompile(`(?i)(?:^|[-_/.a-z])(\d{1,2})(?:[.-](\d{1,2}))?`)
	browseRegionalPfx     = [...]string{"us.", "eu.", "apac.", "global.", "au.", "ca.", "in.", "jp."}
	firstPartyStems       = map[string][]string{
		"alibaba": {"qwen", "qwq"}, "alibaba-cn": {"qwen", "qwq"}, "qwen": {"qwen", "qwq"},
		"openai": {"gpt", "o1", "o3", "o4", "codex"}, "azure": {"gpt", "o1", "o3", "o4", "codex"},
		"anthropic": {"claude"}, "deepseek": {"deepseek"}, "google": {"gemini"}, "google-vertex": {"gemini"},
		"zhipuai": {"glm"}, "volcengine": {"doubao", "seed"}, "moonshotai": {"kimi", "moonshot"}, "moonshotai-cn": {"kimi", "moonshot"},
		"minimax": {"minimax"}, "minimax-cn": {"minimax"}, "tencent-tokenhub": {"hy", "hunyuan"},
		"mistral": {"mistral", "codestral", "ministral", "magistral"}, "xai": {"grok"},
	}
)

// entryIndex is built once for each set of models, published with its catalog
// snapshot and then only read.
type entryIndex struct {
	entries []SearchEntry
	// byCanonical has the positions in entries, in order, of the models that a
	// canonical name means, by their ID or by their canonical ID.
	byCanonical map[string][]int
	official    map[string][]int // see indexOfficial
}

func indexEntries(entries []SearchEntry) entryIndex {
	index := entryIndex{entries: entries, byCanonical: make(map[string][]int, len(entries)), official: indexOfficial(entries)}
	for i, entry := range entries {
		id, canonical := CanonicalModelKey(entry.Model.ID), CanonicalModelKey(entry.Model.CanonicalID)
		index.byCanonical[id] = append(index.byCanonical[id], i)
		if canonical != "" && canonical != id {
			index.byCanonical[canonical] = append(index.byCanonical[canonical], i)
		}
	}
	return index
}

// The slice is published with its catalog snapshot and then only read. Updating
// it during sync keeps per-keystroke searches out of the catalog write lock.
func sortedEntries(providers map[string]map[string]Model, names map[string]string) []SearchEntry {
	var entries []SearchEntry
	for id, models := range providers {
		name := names[id]
		if name == "" {
			name = id
		}
		for _, model := range models {
			entries = append(entries, SearchEntry{ProviderID: id, ProviderName: name, Model: model})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].ProviderID != entries[j].ProviderID {
			return entries[i].ProviderID < entries[j].ProviderID
		}
		return entries[i].Model.ID < entries[j].Model.ID
	})
	return entries
}

func (e SearchEntry) matchRank(query string) int {
	m := e.Model
	if query == "" || strings.EqualFold(m.ID, query) || strings.EqualFold(m.Name, query) || strings.EqualFold(m.CanonicalID, query) {
		return 0
	}
	if strings.EqualFold(e.ProviderID, query) || strings.EqualFold(e.ProviderName, query) || strings.EqualFold(m.Family, query) {
		return 1
	}
	for _, field := range [...]string{m.ID, m.Name, m.Family, e.ProviderID, e.ProviderName} {
		if strings.Contains(strings.ToLower(field), query) {
			return 2
		}
	}
	return -1
}

func isBrowseChatModel(m Model) bool {
	if m.Modalities != nil && len(m.Modalities.Output) > 0 && !slices.ContainsFunc(m.Modalities.Output, func(v string) bool {
		return strings.EqualFold(strings.TrimSpace(v), "text")
	}) {
		return false
	}
	return !browseNonChatRe.MatchString(m.ID + " " + m.Name)
}

func isBrowseRedundantVariant(id string, idSet map[string]struct{}) bool {
	lower := strings.ToLower(strings.TrimSpace(id))
	for _, pfx := range browseRegionalPfx {
		if rest, ok := strings.CutPrefix(lower, pfx); ok {
			if _, hasBase := idSet[rest]; hasBase {
				return true
			}
		}
	}
	if loc := browseSnapshotTrailRe.FindStringIndex(lower); loc != nil {
		_, hasBase := idSet[lower[:loc[0]]]
		return hasBase
	}
	return false
}

func browseQualityScore(hasFirstPartyRule bool, m Model) int {
	score, ubiq := 0, min(m.Ubiquity, 120)
	if !hasFirstPartyRule {
		score += ubiq * 40
	} else {
		score += min(ubiq, 30) * 4
	}
	rawDate := m.ReleaseDate
	if rawDate == "" {
		rawDate = m.LastUpdated
	}
	if len(rawDate) >= 7 && rawDate[4] == '-' {
		y, e1 := strconv.Atoi(rawDate[:4])
		mo, e2 := strconv.Atoi(rawDate[5:7])
		if e1 == nil && e2 == nil && y >= 2020 && y <= 2100 && mo >= 1 && mo <= 12 {
			score += ((y-2020)*12 + mo) * 15
		}
	}
	s := strings.ToLower(m.ID)
	if _, rest, ok := strings.Cut(s, "/"); ok {
		s = rest
	}
	s = browseParamTokenRe.ReplaceAllString(browseSnapshotTrailRe.ReplaceAllString(s, ""), "")
	if match := browseGenVersionRe.FindStringSubmatch(s); len(match) >= 2 {
		if major, _ := strconv.Atoi(match[1]); major <= 15 {
			minor, _ := strconv.Atoi(match[2])
			if minor >= 20 {
				minor = 0
			}
			score += (major*40 + minor*4) * 8
		}
	}
	if m.ToolCall != nil && *m.ToolCall {
		score += 60
	}
	if m.Reasoning != nil && *m.Reasoning {
		score += 25
	}
	if m.Context >= 128000 {
		score += 25
	}
	if !browseParamTokenRe.MatchString(m.ID) {
		score += 20
	}
	return score
}

func browseRankBefore(provider string, a, b Model, idSet map[string]struct{}) bool {
	tier := map[string]int{"deprecated": 2, "alpha": 1}
	if ta, tb := tier[a.Status], tier[b.Status]; ta != tb {
		return ta < tb
	}
	if ca, cb := isBrowseChatModel(a), isBrowseChatModel(b); ca != cb {
		return ca
	}
	if sa, sb := isBrowseRedundantVariant(a.ID, idSet), isBrowseRedundantVariant(b.ID, idSet); sa != sb {
		return !sa
	}
	stems, hasRule := firstPartyStems[strings.ToLower(strings.TrimSpace(provider))]
	if hasRule {
		matchFP := func(m Model) bool {
			slug, fam := strings.ToLower(m.ID), strings.ToLower(m.Family)
			if _, rest, cut := strings.Cut(slug, "/"); cut && rest != "" {
				slug = rest
			}
			return slices.ContainsFunc(stems, func(st string) bool { return strings.HasPrefix(slug, st) || strings.HasPrefix(fam, st) })
		}
		if fa, fb := matchFP(a), matchFP(b); fa != fb {
			return fa
		}
	}
	if qa, qb := browseQualityScore(hasRule, a), browseQualityScore(hasRule, b); qa != qb {
		return qa > qb
	}
	return a.ID < b.ID
}

// Browse returns one provider's whole directory, best general models first.
func (c *Catalog) Browse(provider string) SearchResult {
	return c.search("", provider, math.MaxInt, false)
}

// Search reads only the latest local snapshot, including explicit offline seeds.
// The provider filter is an exact directory ID. Canonical IDs match exactly
// and are not interpreted as upstream deployment names.
func (c *Catalog) Search(query, provider string) SearchResult {
	return c.search(query, provider, searchLimit, false)
}

var searchSeparators = strings.NewReplacer(".", "-", " ", "-")

func (e SearchEntry) matchesWords(query string) bool {
	for _, field := range []string{e.Model.ID, e.Model.Name, e.Model.Family, e.ProviderID, e.ProviderName, e.Model.ReleaseDate} {
		if strings.Contains(searchSeparators.Replace(strings.ToLower(field)), query) {
			return true
		}
	}
	return false
}

func retiredEntry(m Model) bool {
	return m.Retired || m.Status == "retired" || m.Status == "deprecated"
}

// SearchNewest looks across providers, before the limit is applied. An exact
// ID stays visible even if many newer models contain the same text.
func (c *Catalog) SearchNewest(query string) SearchResult {
	return c.search(query, "", searchLimit, true)
}

// at gives the found models the price of one moment.
func (r SearchResult) at(now time.Time) SearchResult {
	for i := range r.Models {
		r.Models[i].Model = cloneModel(r.Models[i].Model.at(now))
	}
	return r
}

func (c *Catalog) search(query, provider string, limit int, newest bool) SearchResult {
	result := SearchResult{Models: []SearchEntry{}}
	if c == nil {
		return result
	}
	c.mu.RLock()
	entries, official := c.index.entries, c.index.official
	result.Available = !c.loadedAt.IsZero() || len(entries) > 0
	if !c.loadedAt.IsZero() {
		last := c.loadedAt
		result.LoadedAt = &last
	}
	result.RefreshFailed = c.err != nil
	c.mu.RUnlock()

	raw := strings.TrimSpace(query)
	query = strings.ToLower(raw)
	if query == "" && provider != "" {
		var matches []SearchEntry
		idSet := make(map[string]struct{})
		for _, entry := range entries {
			if entry.ProviderID == provider {
				matches = append(matches, entry)
				idSet[strings.ToLower(entry.Model.ID)] = struct{}{}
			}
		}
		sort.SliceStable(matches, func(i, j int) bool {
			return browseRankBefore(provider, matches[i].Model, matches[j].Model, idSet)
		})
		result.Models = append(result.Models, matches[:min(len(matches), limit)]...)
		result.Truncated = len(matches) > limit
		return result.at(c.now())
	}

	if newest {
		type match struct {
			at             int
			key            string
			maker, retired bool
		}
		var matches []match
		words := searchSeparators.Replace(query)
		for i, entry := range entries {
			if entry.matchRank(query) >= 0 || entry.matchesWords(words) {
				key := officialKey(entry.Model.ID)
				owners := official[key]
				if len(owners) == 0 {
					// Without a maker's entry there is no evidence that IDs
					// differing in case or punctuation mean the same model.
					key = entry.Model.ID
				}
				// A model that every listing of its maker retires is retired, also
				// when a seller says nothing about it.
				retired := retiredEntry(entry.Model) || len(owners) > 0 &&
					!slices.ContainsFunc(owners, func(at int) bool { return !retiredEntry(entries[at].Model) })
				matches = append(matches, match{i, key, slices.Contains(owners, i), retired})
			}
		}
		sort.SliceStable(matches, func(i, j int) bool {
			a, b := entries[matches[i].at].Model, entries[matches[j].at].Model
			if matches[i].retired != matches[j].retired {
				return matches[j].retired
			}
			if exact := strings.EqualFold(a.ID, raw); exact != strings.EqualFold(b.ID, raw) {
				return exact
			}
			if matches[i].maker != matches[j].maker {
				return matches[i].maker
			}
			if (a.ID == raw) != (b.ID == raw) {
				return a.ID == raw
			}
			return a.ReleaseDate > b.ReleaseDate
		})
		// Group only matching entries so a seller-specific ID is still searchable.
		seen := make(map[string]bool)
		for _, m := range matches {
			if seen[m.key] {
				continue
			}
			seen[m.key] = true
			entry := entries[m.at]
			entry.Model.Retired = m.retired
			if len(result.Models) < limit {
				result.Models = append(result.Models, entry)
				continue
			}
			result.Truncated = true
			// Retired models are last, but the exact ID is never cut off.
			if strings.EqualFold(entry.Model.ID, raw) {
				result.Models[limit-1] = entry
				break
			}
		}
		return result.at(c.now())
	}

	var ranked [3][]SearchEntry
	total := 0
	for _, entry := range entries {
		if provider != "" && entry.ProviderID != provider {
			continue
		}
		rank := entry.matchRank(query)
		if rank < 0 {
			continue
		}
		total++
		if len(ranked[rank]) < limit {
			ranked[rank] = append(ranked[rank], entry)
		}
		if len(ranked[0]) == limit && total > limit {
			break // Further entries cannot precede the first exact matches.
		}
	}
	for _, group := range ranked {
		result.Models = append(result.Models, group[:min(len(group), limit-len(result.Models))]...)
	}
	result.Truncated = total > limit
	return result.at(c.now())
}
