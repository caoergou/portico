package catalog

import (
	"fmt"
	"slices"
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
