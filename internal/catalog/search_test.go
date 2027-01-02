package catalog

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestSearchNewestMaker(t *testing.T) {
	c := NewEmbedded()
	for query, makers := range map[string][]string{
		"deepseek-v4": {"deepseek"},
		"claude-opus": {"anthropic"},
		"gpt-6":       {"openai"},
		"qwen4":       {"alibaba", "alibaba-cn"},
	} {
		got := c.SearchNewest(query).Models
		if len(got) == 0 {
			t.Errorf("%s: no results", query)
		} else if !slices.Contains(makers, got[0].ProviderID) {
			t.Errorf("%s: first entry from %s, want %v", query, got[0].ProviderID, makers)
		}
	}
}

func TestSearchNewestDistinctModels(t *testing.T) {
	c := New()
	c.SetModels("deepseek", Model{ID: "deepseek-one", ReleaseDate: "2024"}, Model{ID: "deepseek-two", ReleaseDate: "2025"})
	var copies []Model
	for i := range 45 {
		copies = append(copies, Model{ID: fmt.Sprintf("seller%d/deepseek-one", i), ReleaseDate: "2027"})
	}
	c.SetModels("alibaba", append(copies, Model{ID: "deepseek-one", ReleaseDate: "2027"},
		Model{ID: "deepseek-one-20260101", ReleaseDate: "2026"}, Model{ID: "deepseek-one:free", ReleaseDate: "2028"})...)
	got := c.SearchNewest("deepseek")
	if got.Truncated || len(got.Models) != 4 {
		t.Fatalf("got %d entries (truncated=%v), want four distinct models", len(got.Models), got.Truncated)
	}
	for i, want := range []string{"deepseek-two", "deepseek-one", "deepseek-one:free", "deepseek-one-20260101"} {
		if row := got.Models[i]; row.Model.ID != want || (i < 2 && row.ProviderID != "deepseek") {
			t.Errorf("row %d: %s/%s, want %s", i, row.ProviderID, row.Model.ID, want)
		}
	}
	for q, provider := range map[string]string{"deepseek-one": "deepseek", "seller2/deepseek-one": "alibaba", "seller2/": "alibaba"} {
		if rows := c.SearchNewest(q).Models; len(rows) == 0 || rows[0].ProviderID != provider || (q != "seller2/" && rows[0].Model.ID != q) {
			t.Errorf("missing preferred match for %s", q)
		}
	}
}

// A seller that does not mark a model as retired must not hide that its maker did.
func TestSearchNewestRetiredByMaker(t *testing.T) {
	c := New()
	c.SetModels("openai", Model{ID: "gpt-4o", Status: "deprecated", ReleaseDate: "2024"}, Model{ID: "gpt-4o-next", ReleaseDate: "2025"})
	c.SetModels("seller", Model{ID: "gpt-4o", ReleaseDate: "2027"})
	rows := c.SearchNewest("gpt-4o").Models
	if len(rows) != 2 || rows[0].Model.ID != "gpt-4o-next" || rows[1].ProviderID != "openai" || !retiredEntry(rows[1].Model) {
		t.Fatalf("want the maker's retired entry last: %+v", rows)
	}
}

// The console reads the flag of the entry, not its place in the list.
func TestSearchNewestMarksSellerOfRetiredModel(t *testing.T) {
	c := New()
	c.SetModels("openai", Model{ID: "gpt-4o", Status: "deprecated"})
	c.SetModels("seller", Model{ID: "openai/gpt-4o"})
	for _, q := range []string{"openai/gpt-4o", "seller"} {
		if rows := c.SearchNewest(q).Models; len(rows) != 1 || rows[0].ProviderID != "seller" || !rows[0].Model.Retired {
			t.Errorf("%s: want the seller's entry marked as retired: %+v", q, rows)
		}
	}
	if entry := c.index.entries[slices.IndexFunc(c.index.entries, func(e SearchEntry) bool { return e.ProviderID == "seller" })]; entry.Model.Retired {
		t.Error("a search changed the catalog")
	}
}

// Letter case must not put a seller before the maker.
func TestSearchNewestMakerBeforeCase(t *testing.T) {
	c := New()
	c.SetModels("minimax", Model{ID: "MiniMax-M4"}, Model{ID: "MiniMax-M1", Status: "deprecated"})
	c.SetModels("seller", Model{ID: "minimax-m4", ReleaseDate: "2027"}, Model{ID: "minimax-m1", ReleaseDate: "2027"})
	for q, retired := range map[string]bool{"minimax-m4": false, "minimax-m1": true} {
		if rows := c.SearchNewest(q).Models; len(rows) != 1 || rows[0].ProviderID != "minimax" || rows[0].Model.Retired != retired {
			t.Errorf("%s: want the maker's entry (retired=%v): %+v", q, retired, rows)
		}
	}
}

func TestSearchNewestKeepsRetiredExactID(t *testing.T) {
	c := New()
	models := []Model{{ID: "k3", Retired: true}, {ID: "k3-old", Retired: true}}
	for i := range 45 {
		models = append(models, Model{ID: fmt.Sprintf("k3-%d", i), ReleaseDate: "2026"})
	}
	c.SetModels("lab", models...)
	got := c.SearchNewest("K3")
	if !got.Truncated || len(got.Models) != searchLimit || got.Models[searchLimit-1].Model.ID != "k3" || got.Models[searchLimit-2].Model.Retired {
		t.Fatalf("the exact ID was cut off: %+v", got.Models[len(got.Models)-1].Model)
	}
}

func TestSearchNewestExactIDIgnoresCase(t *testing.T) {
	c := New()
	c.SetModels("openai", Model{ID: "gpt-5.6", ReleaseDate: "2026-01"}, Model{ID: "gpt-5.6-cyber", ReleaseDate: "2026-09"})
	if rows := c.SearchNewest("GPT-5.6").Models; len(rows) != 2 || rows[0].Model.ID != "gpt-5.6" {
		t.Fatal(rows)
	}
}

func TestSearchNewestWordsAndRetirement(t *testing.T) {
	c := New()
	c.SetModels("openai", Model{ID: "gpt-6-a", Retired: true, ReleaseDate: "2026"}, Model{ID: "gpt-6-b", Status: "deprecated"})
	c.SetModels("other", Model{ID: "gpt.6-c", ReleaseDate: "2024"})
	for _, q := range []string{"gpt 6", "gpt-6", "gpt.6"} {
		rows := c.SearchNewest(q).Models
		if len(rows) != 3 || rows[0].Model.ID != "gpt.6-c" || rows[1].Model.ID != "gpt-6-a" {
			t.Errorf("%q: expected active listing before both retired listings, got %d matches", q, len(rows))
		}
	}
}

func TestSearchNewestChineseMakerNames(t *testing.T) {
	c := NewEmbedded()
	for query, want := range map[string]struct {
		providers []string
		stem      string
	}{
		"阿里云":        {[]string{"alibaba", "alibaba-cn"}, "qwen"},
		"阿里":         {[]string{"alibaba", "alibaba-cn"}, "qwen"},
		"阿里云百炼":      {[]string{"alibaba", "alibaba-cn"}, "qwen"},
		"百炼":         {[]string{"alibaba", "alibaba-cn"}, "qwen"},
		"智谱":         {[]string{"zhipuai", "zai"}, "glm"},
		"智谱 AI":      {[]string{"zhipuai", "zai"}, "glm"},
		"智谱AI":       {[]string{"zhipuai", "zai"}, "glm"},
		"智谱-AI":      {[]string{"zhipuai", "zai"}, "glm"},
		"智谱.AI":      {[]string{"zhipuai", "zai"}, "glm"},
		"智谱_AI":      {[]string{"zhipuai", "zai"}, "glm"},
		"智谱\u3000AI": {[]string{"zhipuai", "zai"}, "glm"},
		"智谱\u00a0AI": {[]string{"zhipuai", "zai"}, "glm"},
		"智谱清言":       {[]string{"zhipuai", "zai"}, "glm"},
		"月之暗面":       {[]string{"moonshotai", "moonshotai-cn"}, "kimi"},
		"深度求索":       {[]string{"deepseek"}, "deepseek"},
		"火山引擎":       {[]string{"volcengine"}, ""},
		"火山方舟":       {[]string{"volcengine"}, ""},
		"字节跳动":       {[]string{"volcengine"}, ""},
		"腾讯":         {[]string{"tencent-tokenhub"}, "hy"},
		"腾讯云":        {[]string{"tencent-tokenhub"}, "hy"},
		"阶跃星辰":       {[]string{"stepfun", "stepfun-ai"}, "step"},
		"阶跃":         {[]string{"stepfun", "stepfun-ai"}, "step"},
		"小米":         {[]string{"xiaomi"}, "mimo"},
		"稀宇":         {[]string{"minimax", "minimax-cn"}, "minimax"},
		"稀宇科技":       {[]string{"minimax", "minimax-cn"}, "minimax"},
		"谷歌":         {[]string{"google", "google-vertex"}, "gemini"},
		"谷歌云":        {[]string{"google-vertex"}, ""},
	} {
		got := c.SearchNewest(query)
		if len(got.Models) == 0 {
			t.Errorf("%q: no results", query)
			continue
		}
		first := got.Models[0]
		if !slices.Contains(want.providers, first.ProviderID) {
			t.Errorf("%q: first entry from %s/%s, want provider in %v", query, first.ProviderID, first.Model.ID, want.providers)
		}
		if want.stem != "" && !matchesSearchStem(chineseSearchModelKey(first.Model.ID), want.stem) {
			t.Errorf("%q: first entry %s/%s does not match maker stem %q", query, first.ProviderID, first.Model.ID, want.stem)
		}
	}
	for _, unknown := range []string{"不存在的厂商", "。", "—"} {
		if got := c.SearchNewest(unknown).Models; len(got) != 0 {
			t.Errorf("%q: got %d entries, want 0", unknown, len(got))
		}
	}
	// Whitespace-only query behaves like empty query; ASCII query is unaffected.
	if got := c.SearchNewest("   ").Models; len(got) == 0 {
		t.Error("whitespace-only query returned no results")
	}
	if got := c.SearchNewest("deepseek-v4").Models; len(got) == 0 || got[0].ProviderID != "deepseek" {
		t.Errorf("ASCII query regression: got %+v", got)
	}
}

func TestSearchChineseMakerRealSnapshotRecallAndBoundaries(t *testing.T) {
	c := NewEmbedded()

	// Tencent's short stem "hy" must not match unrelated perplexity/hydra-1-flash.
	if got := c.Search("腾讯", "nano-gpt"); slices.ContainsFunc(got.Models, func(e SearchEntry) bool {
		return e.Model.ID == "perplexity/hydra-1-flash"
	}) {
		t.Fatalf("Search(腾讯, nano-gpt) falsely matched perplexity/hydra-1-flash")
	}
	if got := c.SearchNewest("腾讯"); slices.ContainsFunc(got.Models, func(e SearchEntry) bool {
		return e.Model.ID == "perplexity/hydra-1-flash"
	}) {
		t.Fatalf("SearchNewest(腾讯) falsely matched perplexity/hydra-1-flash")
	}

	// Real OpenRouter DeepSeek recall must match more than the 4 models on deepseek's own list.
	dsOR := c.Search("深度求索", "openrouter")
	if len(dsOR.Models) < 15 || !slices.ContainsFunc(dsOR.Models, func(e SearchEntry) bool {
		return e.Model.ID == "deepseek/deepseek-r1-0528" || e.Model.ID == "deepseek/deepseek-chat"
	}) {
		t.Fatalf("Search(深度求索, openrouter): got %d models, missing reseller-only DeepSeek models", len(dsOR.Models))
	}
	dsNewest := c.SearchNewest("深度求索")
	if len(dsNewest.Models) < 15 {
		t.Fatalf("SearchNewest(深度求索): got %d models, want reseller-only DeepSeek models included", len(dsNewest.Models))
	}

	// Colon-suffixed :free and :tee variants must still match on OpenRouter.
	zhipuOR := c.Search("智谱", "openrouter")
	if !slices.ContainsFunc(zhipuOR.Models, func(e SearchEntry) bool { return e.Model.ID == "z-ai/glm-5.3:free" }) ||
		!slices.ContainsFunc(zhipuOR.Models, func(e SearchEntry) bool { return e.Model.ID == "z-ai/glm-5.1:tee" }) {
		t.Fatalf("Search(智谱, openrouter): missing :free or :tee GLM variants in %d results", len(zhipuOR.Models))
	}

	// Real OpenRouter Google recall must include gemma / preview models absent from google's list.
	googleOR := c.Search("谷歌", "openrouter")
	if !googleOR.Truncated && len(googleOR.Models) < 35 {
		t.Fatalf("Search(谷歌, openrouter): got %d models (truncated=%v), expected broad Google recall", len(googleOR.Models), googleOR.Truncated)
	}
	if !slices.ContainsFunc(googleOR.Models, func(e SearchEntry) bool { return e.Model.ID == "google/gemini-2.5-pro-preview" }) {
		t.Fatalf("Search(谷歌, openrouter): missing google/gemini-2.5-pro-preview")
	}

	// google-vertex matches "谷歌云" directly and "谷歌" at substring rank (parity with English "google").
	if gv := c.Search("谷歌云", "google-vertex"); len(gv.Models) == 0 || !gv.Truncated {
		t.Fatalf("Search(谷歌云, google-vertex): got %d (truncated=%v), want truncated google-vertex catalog", len(gv.Models), gv.Truncated)
	}
	// Truncation must be set when deduped matches exceed searchLimit.
	if res := c.SearchNewest("阿里云"); !res.Truncated || len(res.Models) != searchLimit {
		t.Fatalf("SearchNewest(阿里云): got %d (truncated=%v), want %d truncated", len(res.Models), res.Truncated, searchLimit)
	}
	// Search("深度求索", "alibaba-cn") must not return Qwen models hosted on alibaba-cn.
	dsAlibaba := c.Search("深度求索", "alibaba-cn")
	if len(dsAlibaba.Models) == 0 {
		t.Fatal("Search(深度求索, alibaba-cn): got 0 models")
	}
	for _, entry := range dsAlibaba.Models {
		if !matchesSearchStem(chineseSearchModelKey(entry.Model.ID), "deepseek") {
			t.Errorf("Search(深度求索, alibaba-cn): unexpected non-DeepSeek model %s", entry.Model.ID)
		}
	}
}

func TestSearchChineseMakerInsideResellerAndCloud(t *testing.T) {
	c := New()
	c.SetModels("deepseek", Model{ID: "deepseek-v3", ReleaseDate: "2025-12"})
	c.SetModels("zhipuai", Model{ID: "glm-5", ReleaseDate: "2026-02"})
	c.SetModels("alibaba-cn",
		Model{ID: "qwen-max", ReleaseDate: "2026-01"},
		Model{ID: "deepseek-v3", ReleaseDate: "2026-03"},
	)
	c.SetModels("openrouter",
		Model{ID: "deepseek/deepseek-v3", ReleaseDate: "2026-03"},
		Model{ID: "z-ai/glm-5", ReleaseDate: "2026-02"},
		Model{ID: "z-ai/glm-5:free", ReleaseDate: "2026-02"},
		Model{ID: "openai/gpt-5", ReleaseDate: "2026-04"},
	)
	c.SetModels("google-vertex",
		Model{ID: "claude-opus-4", ReleaseDate: "2026-05"},
		Model{ID: "gemini-2.5-pro", ReleaseDate: "2026-04"},
	)
	c.SetModels("openai", Model{ID: "gpt-5", ReleaseDate: "2026-04"})
	c.SetModels("nano-gpt", Model{ID: "perplexity/hydra-1-flash", ReleaseDate: "2026-12"})

	snapshotBefore := slices.Clone(c.index.entries)

	// Provider-scoped search inside a reseller returns only that maker's model.
	if got := c.Search("深度求索", "openrouter").Models; len(got) != 1 || got[0].ProviderID != "openrouter" || got[0].Model.ID != "deepseek/deepseek-v3" {
		t.Errorf("Search(深度求索, openrouter): got %+v, want only openrouter/deepseek/deepseek-v3", got)
	}
	if got := c.Search("智谱", "openrouter").Models; len(got) != 2 {
		t.Errorf("Search(智谱, openrouter): got %+v, want z-ai/glm-5 and z-ai/glm-5:free", got)
	}
	// Searching DeepSeek inside Alibaba Cloud must not return Qwen.
	if got := c.Search("深度求索", "alibaba-cn").Models; len(got) != 1 || got[0].ProviderID != "alibaba-cn" || got[0].Model.ID != "deepseek-v3" {
		t.Errorf("Search(深度求索, alibaba-cn): got %+v, want only alibaba-cn/deepseek-v3", got)
	}
	// Searching Alibaba inside Alibaba Cloud returns both hosted models, matching English provider behavior.
	if got := c.Search("阿里云", "alibaba-cn").Models; len(got) != 2 {
		t.Errorf("Search(阿里云, alibaba-cn): got %d entries, want 2: %+v", len(got), got)
	}
	// SearchNewest("阿里云") ranks maker's own model before third-party hosted model.
	if got := c.SearchNewest("阿里云").Models; len(got) != 2 || got[0].Model.ID != "qwen-max" || got[1].Model.ID != "deepseek-v3" {
		t.Errorf("SearchNewest(阿里云): got %+v, want qwen-max before deepseek-v3", got)
	}
	// Unscoped Search("深度求索", "") ranks deepseek's own entry before reseller entries and excludes unrelated models.
	gotDeepSeek := c.Search("深度求索", "").Models
	if len(gotDeepSeek) != 3 || gotDeepSeek[0].ProviderID != "deepseek" || gotDeepSeek[0].Model.ID != "deepseek-v3" {
		t.Errorf("Search(深度求索, \"\"): got %+v, want 3 entries with deepseek/deepseek-v3 first", gotDeepSeek)
	}
	for _, entry := range gotDeepSeek {
		if entry.Model.ID == "openai/gpt-5" || entry.Model.ID == "qwen-max" || entry.Model.ID == "gpt-5" {
			t.Errorf("Search(深度求索, \"\"): unexpected unrelated entry %s/%s", entry.ProviderID, entry.Model.ID)
		}
	}
	// google-vertex inherits "谷歌" at rank 2 (substring parity with English "google"),
	// and matches "谷歌云" at rank 1.
	planGoogle := buildChineseQueryPlan("谷歌")
	if planGoogle == nil || planGoogle.providers["google"] != 1 || planGoogle.providers["google-vertex"] != 2 {
		t.Errorf("buildChineseQueryPlan(谷歌): got %+v, want google=1 and google-vertex=2", planGoogle)
	}
	planGoogleCloud := buildChineseQueryPlan("谷歌云")
	if planGoogleCloud == nil || planGoogleCloud.providers["google-vertex"] != 1 {
		t.Errorf("buildChineseQueryPlan(谷歌云): got %+v, want google-vertex=1", planGoogleCloud)
	}
	// Tencent stem "hy" stops at token boundary and ignores "hydra".
	if got := c.Search("腾讯", "").Models; len(got) != 0 {
		t.Errorf("Search(腾讯, \"\"): got %+v, want 0 (must not match hydra)", got)
	}
	// Spacing variants match identically.
	for _, q := range []string{"智谱AI", "智谱 AI", "智谱-AI", "智谱\u3000AI"} {
		if got := c.SearchNewest(q).Models; len(got) != 2 || got[0].ProviderID != "zhipuai" || got[0].Model.ID != "glm-5" {
			t.Errorf("SearchNewest(%q): got %+v, want zhipuai/glm-5 first and 2 results", q, got)
		}
	}
	// Empty query with provider still browses the provider unchanged.
	if got := c.Search("", "openai").Models; len(got) != 1 || got[0].Model.ID != "gpt-5" {
		t.Errorf("Search(\"\", openai): got %+v, want openai/gpt-5", got)
	}
	// Search must not mutate catalog index entries.
	if len(c.index.entries) != len(snapshotBefore) {
		t.Fatalf("search changed entry count from %d to %d", len(snapshotBefore), len(c.index.entries))
	}
	for i := range snapshotBefore {
		if c.index.entries[i].ProviderID != snapshotBefore[i].ProviderID ||
			c.index.entries[i].ProviderName != snapshotBefore[i].ProviderName ||
			c.index.entries[i].Model.ID != snapshotBefore[i].Model.ID ||
			c.index.entries[i].Model.Retired != snapshotBefore[i].Model.Retired {
			t.Errorf("search mutated index entry %d", i)
		}
	}
}

func TestCatalogJoiningBedrockPDecimalAndVertexCase(t *testing.T) {
	t.Run("bundled catalog SearchNewest joins Bedrock and Fireworks entries", func(t *testing.T) {
		c := NewEmbedded()
		m25 := c.SearchNewest("minimax-m2.5").Models
		if !slices.ContainsFunc(m25, func(e SearchEntry) bool {
			return (e.ProviderID == "minimax" || e.ProviderID == "minimax-cn") && strings.EqualFold(e.Model.ID, "MiniMax-M2.5") && e.Model.Retired
		}) {
			t.Fatalf("SearchNewest(minimax-m2.5): missing joined minimax/MiniMax-M2.5 entry: %+v", m25)
		}
		for _, e := range m25 {
			if e.ProviderID == "amazon-bedrock" && e.Model.ID == "minimax.minimax-m2.5" {
				t.Errorf("SearchNewest(minimax-m2.5) left amazon-bedrock/minimax.minimax-m2.5 unjoined")
			}
		}

		qwen := c.SearchNewest("qwen3.8-max").Models
		if len(qwen) == 0 || (qwen[0].ProviderID != "alibaba" && qwen[0].ProviderID != "alibaba-cn") {
			t.Fatalf("SearchNewest(qwen3.8-max): got %+v, want alibaba maker first", qwen)
		}
		for _, e := range qwen {
			if e.ProviderID == "fireworks-ai" && e.Model.ID == "accounts/fireworks/models/qwen3p8-max" {
				t.Errorf("SearchNewest(qwen3.8-max) left fireworks-ai/accounts/fireworks/models/qwen3p8-max unjoined")
			}
		}

		// Bedrock DeepSeek entries do not repeat "deepseek-" after the dot, so
		// normalization must retain the stem for Chinese search and canonical joins.
		dsBedrock := c.Search("深度求索", "amazon-bedrock").Models
		if len(dsBedrock) != 4 {
			t.Errorf("Search(深度求索, amazon-bedrock): got %d results, want 4", len(dsBedrock))
		}
		for in, want := range map[string]string{
			"minimax.minimax-m2.5":                  "minimax-m2-5",
			"zai.glm-5.3":                           "glm-5-3",
			"moonshotai.kimi-k3.1":                  "kimi-k3-1",
			"deepseek.r1-v1:0":                      "deepseek-r1-v1",
			"deepseek.v3.2":                         "deepseek-v3-2",
			"us.deepseek.r1-v1:0":                   "deepseek-r1-v1",
			"accounts/fireworks/models/qwen3p8-max": "qwen3-8-max",
		} {
			if key := chineseSearchModelKey(in); key != want {
				t.Errorf("chineseSearchModelKey(%q) = %q, want %q", in, key, want)
			}
		}
	})

	t.Run("unit catalog joins and propagates maker retirement", func(t *testing.T) {
		c := New()
		c.SetModels("minimax", Model{ID: "MiniMax-M2.5", Status: "deprecated", ReleaseDate: "2025-01-01"})
		c.SetModels("amazon-bedrock", Model{ID: "minimax.minimax-m2.5", ReleaseDate: "2026-01-01"}, Model{ID: "deepseek.v3.2", ReleaseDate: "2026-01-01"})
		c.SetModels("deepseek", Model{ID: "deepseek-v3.2", Status: "deprecated", ReleaseDate: "2025-01-01"})
		c.SetModels("alibaba", Model{ID: "qwen3.8-max", Status: "deprecated", ReleaseDate: "2025-01-01"})
		c.SetModels("fireworks-ai", Model{ID: "accounts/fireworks/models/qwen3p8-max", ReleaseDate: "2026-01-01"})
		c.SetModels("google", Model{ID: "gemini-3.5-flash", Status: "deprecated", ReleaseDate: "2025-01-01"})
		c.SetModels("google-vertex", Model{ID: "gemini-3.5-flash", Name: "Gemini 3.5 Flash Vertex"})
		c.SetModels("llmgateway-providers", Model{ID: "Google-Vertex/gemini-3.5-flash", ReleaseDate: "2026-01-01"})

		if rows := c.SearchNewest("minimax.minimax-m2.5").Models; len(rows) != 1 || rows[0].ProviderID != "amazon-bedrock" || !rows[0].Model.Retired {
			t.Errorf("minimax.minimax-m2.5 retirement not joined: %+v", rows)
		}
		if rows := c.SearchNewest("deepseek.v3.2").Models; len(rows) != 1 || rows[0].ProviderID != "amazon-bedrock" || !rows[0].Model.Retired {
			t.Errorf("deepseek.v3.2 retirement not joined: %+v", rows)
		}
		if rows := c.SearchNewest("qwen3p8").Models; len(rows) != 1 || rows[0].ProviderID != "fireworks-ai" || !rows[0].Model.Retired {
			t.Errorf("qwen3p8 retirement not joined: %+v", rows)
		}
		if rows := c.SearchNewest("gemini-3.5-flash").Models; len(rows) != 1 || rows[0].ProviderID != "google" || !rows[0].Model.Retired {
			t.Errorf("Google-Vertex/gemini-3.5-flash not joined with google: %+v", rows)
		}
		if rows := c.SearchNewest("Google-Vertex/gemini-3.5-flash").Models; len(rows) != 1 || !rows[0].Model.Retired {
			t.Errorf("exact mixed-case Google-Vertex lookup lost maker retirement: %+v", rows)
		}

		lowerCard, lowerOK := c.LookupCard("", "google-vertex/gemini-3.5-flash")
		mixedCard, mixedOK := c.LookupCard("", "Google-Vertex/gemini-3.5-flash")
		trimmedCard, trimmedOK := c.LookupCard("", "Google-Vertex /gemini-3.5-flash")
		if !lowerOK || !mixedOK || !trimmedOK || mixedCard.ProviderID != "google-vertex" || mixedCard.DisplayName != lowerCard.DisplayName || trimmedCard.ProviderID != "google-vertex" || trimmedCard.DisplayName != lowerCard.DisplayName {
			t.Errorf("LookupCard mixed-case google-vertex = (%+v, %v), trimmed = (%+v, %v), want match with (%+v, %v)", mixedCard, mixedOK, trimmedCard, trimmedOK, lowerCard, lowerOK)
		}
	})

	t.Run("CanonicalModelKey normalizes Bedrock, p-decimal, and mixed-case paths", func(t *testing.T) {
		for in, want := range map[string]string{
			"minimax.minimax-m2.5":                        "minimax-m2.5",
			"deepseek.r1-v1:0":                            "deepseek-r1",
			"deepseek.v3.2":                               "deepseek-v3.2",
			"us.deepseek.r1-v1:0":                         "deepseek-r1",
			"deepseek.deepseek-v4":                        "deepseek-v4",
			"us-gov.us.openai.gpt-5.4":                    "us.openai.gpt-5.4",
			"ca.anthropic.claude-sonnet-5-5":              "claude-sonnet-5-5",
			"us-gov.openai.gpt-oss-120b-1:0":              "gpt-oss-120b-1",
			"us-gov.openai.gpt-5.4":                       "gpt-5.4",
			"accounts/fireworks/models/qwen3p8-max":       "qwen3.8-max",
			"accounts/fireworks/models/qwen3p8-2p4t-a95b": "qwen3.8-2.4t-a95b",
			"Google-Vertex/gemini-3.5-flash":              "gemini-3.5-flash",
			"fp8":                                         "fp8",
			"1080p":                                       "1080p",
			"gpt-4p-mini":                                 "gpt-4p-mini",
			"1p2p3":                                       "1.2.3",
		} {
			if got := CanonicalModelKey(in); got != want {
				t.Errorf("CanonicalModelKey(%q) = %q, want %q", in, got, want)
			}
		}
	})
}

func TestSearchNewestMidWordProviderRanking(t *testing.T) {
	t.Run("bundled catalog llama ranks Llama models ahead of ollama-cloud", func(t *testing.T) {
		c := NewEmbedded()
		res := c.SearchNewest("llama")
		if len(res.Models) == 0 {
			t.Fatal("SearchNewest(llama): got 0 results")
		}
		for i, e := range res.Models {
			m := e.Model
			hasLlama := strings.Contains(strings.ToLower(m.ID), "llama") ||
				strings.Contains(strings.ToLower(m.Name), "llama") ||
				strings.Contains(strings.ToLower(m.Family), "llama")
			if !hasLlama {
				t.Fatalf("SearchNewest(llama)[%d] = %s/%s (name=%q, family=%q), want real llama model ahead of mid-word provider match", i, e.ProviderID, m.ID, m.Name, m.Family)
			}
		}
	})

	t.Run("unit catalog preserves word-start and model-field priority", func(t *testing.T) {
		c := New()
		c.SetModels("ollama-cloud", Model{ID: "ergo", Name: "Ergo", ReleaseDate: "2026-12-01"})
		c.SetModels("meta", Model{ID: "llama-3.3-70b", Name: "Llama 3.3 70B", ReleaseDate: "2024-12-06"})
		c.SetModels("ollama-llama", Model{ID: "hosted-x", Name: "Hosted X", ReleaseDate: "2026-10-01"})
		c.SetModels("openrouter", Model{ID: "other-model", Name: "Other Model", ReleaseDate: "2026-11-01"})

		gotLlama := c.SearchNewest("llama").Models
		if len(gotLlama) != 3 {
			t.Fatalf("SearchNewest(llama): got %d results (%+v), want 3", len(gotLlama), gotLlama)
		}
		if gotLlama[0].ProviderID != "meta" ||
			gotLlama[1].ProviderID != "ollama-llama" ||
			gotLlama[2].ProviderID != "ollama-cloud" {
			t.Fatalf("SearchNewest(llama): got %s/%s, %s/%s, %s/%s; want meta, ollama-llama, ollama-cloud",
				gotLlama[0].ProviderID, gotLlama[0].Model.ID,
				gotLlama[1].ProviderID, gotLlama[1].Model.ID,
				gotLlama[2].ProviderID, gotLlama[2].Model.ID)
		}

		for _, q := range []string{"ollama", "ollama-cloud", "cloud"} {
			rows := c.SearchNewest(q).Models
			if len(rows) == 0 || rows[0].ProviderID != "ollama-cloud" || rows[0].Model.ID != "ergo" {
				t.Errorf("SearchNewest(%q): got %+v, want ollama-cloud/ergo first", q, rows)
			}
		}

		// Mid-word provider match still appears when nothing better matches.
		if rows := c.SearchNewest("router").Models; len(rows) != 1 || rows[0].ProviderID != "openrouter" {
			t.Errorf("SearchNewest(router): got %+v, want openrouter/other-model", rows)
		}

		// Once a model's own field matches "router", it ranks ahead of openrouter's mid-word match.
		c.SetModels("acme", Model{ID: "router-1", Name: "Router 1", ReleaseDate: "2024-01-01"})
		if rows := c.SearchNewest("router").Models; len(rows) != 2 || rows[0].ProviderID != "acme" || rows[1].ProviderID != "openrouter" {
			t.Errorf("SearchNewest(router) with model match: got %+v, want acme/router-1 before openrouter/other-model", rows)
		}
	})

	t.Run("matchesWordStart boundary cases", func(t *testing.T) {
		for _, tc := range []struct {
			text, needle string
			want         bool
		}{
			{"ollama-cloud", "llama", false},
			{"ollama-llama", "llama", true},
			{"llama-cloud", "llama", true},
			{"ollama cloud", "cloud", true},
			{"ollama_cloud", "cloud", true},
			{"ollama.cloud", "cloud", true},
			{"ollama/cloud", "cloud", true},
			{"ollama2llama", "llama", false},
			{"ollama-cloud", "-cloud", true},
			{"ollama-cloud", "a-cloud", false},
			{"ollama-cloud", "llama-c", false},
			{"ollama-cloud", "", false},
		} {
			if got := matchesWordStart(tc.text, tc.needle); got != tc.want {
				t.Errorf("matchesWordStart(%q, %q) = %v, want %v", tc.text, tc.needle, got, tc.want)
			}
		}
	})

	t.Run("CanonicalID-only match is not demoted as mid-word provider", func(t *testing.T) {
		c := New()
		c.SetModels("acme", Model{ID: "alias", Name: "Alias", CanonicalID: "llama", ReleaseDate: "2024-01-01"})
		c.SetModels("ollama-cloud", Model{ID: "ergo", Name: "Ergo", ReleaseDate: "2026-12-01"})

		got := c.SearchNewest("llama").Models
		if len(got) != 2 {
			t.Fatalf("SearchNewest(llama): got %d results (%+v), want 2", len(got), got)
		}
		if got[0].ProviderID != "acme" || got[1].ProviderID != "ollama-cloud" {
			t.Fatalf("SearchNewest(llama): got %s/%s then %s/%s, want acme/alias ahead of ollama-cloud/ergo",
				got[0].ProviderID, got[0].Model.ID, got[1].ProviderID, got[1].Model.ID)
		}

		// Bundled snapshot regression: empiriolabs/ernie-light-dt-1-0 (2026-11-12)
		// matches only via CanonicalID and must stay ahead of 2026-11-11 substring hits.
		bundled := NewEmbedded()
		ernie := bundled.SearchNewest("baidu/ernie-light-dt-1.0").Models
		if len(ernie) == 0 {
			t.Fatal("SearchNewest(baidu/ernie-light-dt-1.0): got 0 results")
		}
		if ernie[0].ProviderID != "empiriolabs" || ernie[0].Model.ID != "ernie-light-dt-1-0" {
			t.Fatalf("SearchNewest(baidu/ernie-light-dt-1.0)[0] = %s/%s, want empiriolabs/ernie-light-dt-1-0",
				ernie[0].ProviderID, ernie[0].Model.ID)
		}
	})

	t.Run("field branches, retired precedence, and chinese hit", func(t *testing.T) {
		c := New()
		c.Set("test", map[string]apiProvider{
			"zeta": {
				Name: "Llama Host",
				Models: map[string]apiModel{
					"m3": {Name: "Plain", ReleaseDate: "2024-02-01"},
				},
			},
			"ollama-cloud": {
				Models: map[string]apiModel{
					"active-mid": {Name: "Active Mid", ReleaseDate: "2026-12-01"},
				},
			},
			"acme": {
				Models: map[string]apiModel{
					"old-llama": {Name: "Old", Status: "deprecated", ReleaseDate: "2026-12-10"},
				},
			},
			"beta": {
				Models: map[string]apiModel{
					"m1": {Name: "Plain", Family: "llama-fam", ReleaseDate: "2024-01-01"},
				},
			},
			"gamma": {
				Models: map[string]apiModel{
					"m2": {Name: "Plain", ReleaseDate: "2025-05-01"},
				},
			},
		})

		got := c.SearchNewest("llama").Models
		if len(got) != 4 {
			t.Fatalf("SearchNewest(llama): got %d results (%+v), want 4", len(got), got)
		}
		// zeta (ProviderName word-start, 2024-02-01), beta (Family, 2024-01-01),
		// ollama-cloud (mid-word active), acme (retired).
		want := []string{"zeta", "beta", "ollama-cloud", "acme"}
		for i, w := range want {
			if got[i].ProviderID != w {
				t.Fatalf("SearchNewest(llama)[%d] = %s/%s, want provider %s (full: %+v)",
					i, got[i].ProviderID, got[i].Model.ID, w, got)
			}
		}

		// ReleaseDate substring match ranks ahead of a newer mid-word provider match.
		c.SetModels("x2025-05host", Model{ID: "mid", Name: "Plain", ReleaseDate: "2026-12-01"})
		c.SetModels("delta", Model{ID: "m4", Name: "Plain", ReleaseDate: "2025-05-01"})
		dateRes := c.SearchNewest("2025-05").Models
		if len(dateRes) != 3 {
			t.Fatalf("SearchNewest(2025-05): got %d results (%+v), want 3", len(dateRes), dateRes)
		}
		if dateRes[2].ProviderID != "x2025-05host" {
			t.Fatalf("SearchNewest(2025-05): got %s/%s, %s/%s, %s/%s; want x2025-05host last",
				dateRes[0].ProviderID, dateRes[0].Model.ID,
				dateRes[1].ProviderID, dateRes[1].Model.ID,
				dateRes[2].ProviderID, dateRes[2].Model.ID)
		}

		entry := SearchEntry{ProviderID: "mydeepseek", ProviderName: "MyDeepSeek", Model: Model{ID: "chat"}}
		if entry.isMidWordProviderOnly("深度求索", "深度求索", true) {
			t.Fatal("isMidWordProviderOnly returned true for chineseHit=true")
		}
	})

	t.Run("maker wins dedup even when query matches maker mid-word", func(t *testing.T) {
		cEta := New()
		cEta.SetModels("meta", Model{ID: "muse-ember-1.1", Name: "Muse Ember 1.1", ReleaseDate: "2026-01-01"})
		cEta.SetModels("cloudflare-ai-gateway", Model{ID: "meta/muse-ember-1.1", Name: "Muse Ember 1.1", ReleaseDate: "2026-12-01"})
		gotEta := cEta.SearchNewest("eta").Models
		if len(gotEta) != 1 || gotEta[0].ProviderID != "meta" {
			t.Fatalf("SearchNewest(eta): got %+v, want single meta/muse-ember-1.1 entry", gotEta)
		}

		cAI := New()
		cAI.Set("test", map[string]apiProvider{
			"openai": {
				Name:   "OpenAI",
				Models: map[string]apiModel{"gpt-6": {Name: "GPT-6", ReleaseDate: "2026-01-01"}},
			},
			"302ai": {
				Name:   "302.AI",
				Models: map[string]apiModel{"gpt-6": {Name: "GPT-6", ReleaseDate: "2026-12-01"}},
			},
		})
		gotAI := cAI.SearchNewest("ai").Models
		if len(gotAI) != 1 || gotAI[0].ProviderID != "openai" {
			t.Fatalf("SearchNewest(ai): got %+v, want single openai/gpt-6 entry", gotAI)
		}

		bundled := NewEmbedded()
		eta := bundled.SearchNewest("eta").Models
		foundMeta := false
		wantKey := officialKey("muse-ember-1.1")
		for _, e := range eta {
			if officialKey(e.Model.ID) == wantKey {
				if e.ProviderID != "meta" {
					t.Fatalf("SearchNewest(eta): muse-ember-1.1 represented by %s/%s, want maker meta", e.ProviderID, e.Model.ID)
				}
				foundMeta = true
			}
		}
		if !foundMeta {
			t.Fatalf("SearchNewest(eta): meta/muse-ember-1.1 missing from top %d results", len(eta))
		}
	})
}
