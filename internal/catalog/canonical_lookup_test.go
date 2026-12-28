package catalog

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// scanCanonical is the rule as a search through every entry: a model of the
// hinted provider, else of a first party, else the first one, in the order of
// the entries.
func scanCanonical(c *Catalog, entries []SearchEntry, names [][2]string, hint, target string) (Model, bool) {
	want := CanonicalModelKey(target)
	if want == "" {
		return Model{}, false
	}
	var first *Model
	for i, entry := range entries {
		m := entry.Model
		if names[i][0] != want && names[i][1] != want {
			continue
		}
		if hint != "" && strings.EqualFold(entry.ProviderID, hint) ||
			slices.Contains([]string{"anthropic", "amazon-bedrock", "openai", "google"}, entry.ProviderID) {
			return m.at(c.now()), true
		}
		if first == nil {
			found := m.at(c.now())
			first = &found
		}
	}
	if first == nil {
		return Model{}, false
	}
	return *first, true
}

func TestCanonicalLookupFindsWhatASearchOfTheCatalogFinds(t *testing.T) {
	c := NewEmbedded()
	targets := []string{"", " ", "no-such-model", "Pro/deepseek-ai/DeepSeek-V3.2", "vip/gpt-5.4", "claude-sonnet-4-6", "us.anthropic.claude-sonnet-4-6-v1:0"}
	entries := sortedEntries(c.providers, c.names)
	names := make([][2]string, len(entries))
	for i, entry := range entries {
		names[i] = [2]string{CanonicalModelKey(entry.Model.ID), CanonicalModelKey(entry.Model.CanonicalID)}
	}
	for i := 0; i < len(entries); i += 25 {
		targets = append(targets, entries[i].Model.ID)
		if id := entries[i].Model.CanonicalID; id != "" {
			targets = append(targets, id)
		}
	}
	for _, target := range targets {
		for _, hint := range []string{"", "nobody", "OpenRouter", "openai", " azure "} {
			want, found := scanCanonical(c, entries, names, strings.TrimSpace(hint), target)
			got, ok := c.LookupCanonicalDisplay(hint, target)
			if ok != found || !reflect.DeepEqual(got, want) {
				t.Errorf("%q with the hint %q = %s (%v), want %s (%v)", target, hint, got.ID, ok, want.ID, found)
			}
		}
	}
}

func TestCanonicalLookupFollowsTheCatalog(t *testing.T) {
	c := New()
	if _, ok := c.LookupCanonicalDisplay("", "house-model"); ok {
		t.Fatal("an empty catalog has a model")
	}
	find := func(want string) {
		t.Helper()
		m, ok := c.LookupCanonicalDisplay("", "vip/house-model")
		if !ok || m.Name != want {
			t.Fatalf("found %q (%v), want %q", m.Name, ok, want)
		}
	}
	c.SetModels("house", Model{ID: "house-model", Name: "First"})
	find("First")
	c.SetModels("house", Model{ID: "house-model", Name: "Second"})
	find("Second")
	// Another provider names the same model by its canonical ID, and a first party goes first.
	c.SetModels("openai", Model{ID: "other", Name: "Official", CanonicalID: "maker/house-model"})
	find("Official")
	if err := c.LoadEmbedded(); err != nil {
		t.Fatal(err)
	}
	if m, ok := c.LookupCanonicalDisplay("", "house-model"); ok {
		t.Fatalf("a replaced catalog still has %q", m.Name)
	}
	if _, ok := c.LookupCanonicalDisplay("", "claude-sonnet-4-6"); !ok {
		t.Fatal("the bundled catalog has no claude-sonnet-4-6")
	}
	if err := c.ApplyOverlaysJSON([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.LookupCanonicalDisplay("", "claude-sonnet-4-6"); !ok {
		t.Fatal("new rules lost claude-sonnet-4-6")
	}
}

// A page asks several times for each model it lists, so a name that no provider
// has must not cost a pass through the catalog.
func TestCanonicalLookupReadsNoOtherModel(t *testing.T) {
	c := NewEmbedded()
	if allocs := testing.AllocsPerRun(5, func() { c.LookupCanonicalDisplay("nobody", "no-such-model") }); allocs > 50 {
		t.Errorf("a miss made %.0f allocations in a catalog of %d models", allocs, c.Status()["models"])
	}
}

func BenchmarkCanonicalLookup(b *testing.B) {
	c := NewEmbedded()
	for name, target := range map[string]string{"hit": "claude-sonnet-4-6", "miss": "no-such-model"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				c.LookupCanonicalDisplay("nobody", target)
			}
		})
	}
}

func BenchmarkLoadEmbedded(b *testing.B) {
	c := NewEmbedded()
	b.ReportAllocs()
	for b.Loop() {
		if err := c.LoadEmbedded(); err != nil {
			b.Fatal(err)
		}
	}
}
