package catalog

import (
	"slices"
	"testing"
)

func TestEmbeddedReloadReusesSnapshot(t *testing.T) {
	c := NewEmbedded()
	if len(c.index.entries) == 0 {
		t.Fatal("empty embedded catalog")
	}
	// Reopening the identical snapshot must not allocate a new search index.
	first := &c.index.entries[0]
	if err := c.LoadEmbedded(); err != nil {
		t.Fatal(err)
	}
	if first != &c.index.entries[0] {
		t.Fatal("reloaded every search entry for an unchanged snapshot")
	}
}

func TestCatalogSearchResultsAreIndependent(t *testing.T) {
	c := New()
	price := 1.25
	c.SetModels("example", Model{ID: "studio", ModelPrice: ModelPrice{Input: &price}, Modalities: &Modalities{Input: []string{"text"}}})
	for _, read := range []func() SearchResult{
		func() SearchResult { return c.Browse("example") },
		func() SearchResult { return c.Search("studio", "example") },
		func() SearchResult { return c.SearchNewest("studio") },
	} {
		first := read().Models[0].Model
		*first.Input = 9
		first.Modalities.Input[0] = "changed"
		if got := read().Models[0].Model; *got.Input != price || got.Modalities.Input[0] != "text" {
			t.Fatal("editing a search result changed the catalog")
		}
	}
}

func TestEmbeddedWritersDetach(t *testing.T) {
	const provider = "anthropic"
	const model = "claude-sonnet-5-5"
	const marker = "test-private-parameter"
	changed := func(c *Catalog) bool {
		m, ok := c.Lookup(provider, model)
		if !ok {
			t.Fatal("missing reference model")
		}
		return m.WireConstraints != nil && slices.Contains(m.WireConstraints.AllowedParams, marker)
	}
	reader := NewEmbedded()
	if changed(reader) {
		t.Fatal("unexpected custom overlay in reference")
	}
	overlay := NewEmbedded()
	if err := overlay.ApplyOverlaysJSON([]byte(`{"schema_version":1,"wire_rules":[{"prefixes_any":["claude-sonnet-5-5"],"wire_constraints":{"allowed_params":["test-private-parameter"]}}]}`)); err != nil {
		t.Fatal(err)
	}
	if !changed(overlay) {
		t.Fatal("overlay not applied")
	}
	seed := NewEmbedded()
	seed.SetModels(provider, Model{ID: "local-seed"})
	if _, ok := seed.Lookup(provider, "local-seed"); !ok {
		t.Fatal("seed not applied")
	}
	for _, c := range []*Catalog{reader, NewEmbedded()} {
		if _, ok := c.Lookup(provider, "local-seed"); ok || changed(c) {
			t.Fatal("an embedded writer changed another instance")
		}
	}
}
