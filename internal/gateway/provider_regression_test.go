package gateway

import (
	"errors"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/provider"
)

func TestProviderReviewSnapshot(t *testing.T) {
	e := newPriceEnv(t)
	c := e.conn()
	e.listed(quoteUSD(3, 4, 1))
	if err := e.g.persistSyncState(t.Context(), c.ID, c.Revision, &connectionSyncState{}, access.AuditEvent{}, c.SyncState); !errors.Is(err, channelConflict) {
		t.Fatalf("stale snapshot: %v", err)
	}
}

func TestProviderChangeDirectory(t *testing.T) {
	e := newPriceEnv(t)
	c := e.conn()
	c.AutoSync = true
	const id = "a-deployment"
	list := provider.ModelList{Models: []string{id, "unused"}, Cards: map[string]provider.ModelCard{}}
	refresh := func() { c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", time.Now().UTC()) }
	refresh()
	if len(c.SyncState.Changes) != 0 {
		t.Error("initial list created changes")
	}
	c.SyncState = nil
	list.Truncated = true
	refresh()
	list.Truncated = false
	list.Models = append(list.Models, "not-in-partial")
	refresh()
	if len(c.SyncState.Changes) != 0 {
		t.Error("partial first read created additions")
	}
	c.SyncState.ListAddress = "other"
	list.Models = append(list.Models, "other")
	refresh()
	if len(c.SyncState.Changes) != 0 {
		t.Error("address change created changes")
	}
	list.Cards[id] = provider.ModelCard{OfflineAt: "2027-02-29"}
	refresh()
	if len(c.SyncState.Changes) != 0 || c.SyncState.Upstream[0].OfflineAt != "" || c.SyncState.Unchecked {
		t.Error("invalid date accepted or list marked unknown")
	}
	list.Cards[id] = provider.ModelCard{OfflineAt: "2027-01-01", Retired: true}
	refresh()
	if items := c.SyncState.Changes; len(items) != 1 || items[0].Source != "list" || items[0].Previous != "" {
		t.Errorf("date source: %+v", items)
	}
	list.Models = nil
	refresh()
	if m := c.SyncState.Upstream[0]; c.SyncState.Unchecked || m.Status != "unchecked" || !m.Retired || m.OfflineAt != "2027-01-01" {
		t.Errorf("missing model lost evidence or hid count: %+v", m)
	}
	list.Models = []string{id}
	delete(list.Cards, id)
	refresh()
	if c.SyncState.Upstream[0].OfflineAt != "2027-01-01" || c.SyncState.Unchecked {
		t.Error("silent list lost date or hid count")
	}
	c.AutoSync = false
	refresh()
	if len(c.SyncState.Changes) != 1 {
		t.Error("manual refresh lost review")
	}
	c.SyncState = nil
	list.Models = nil
	refresh()
	if c.SyncState.Unchecked {
		t.Error("custom deployment made list unknown")
	}
}

func TestProviderChangeChain(t *testing.T) {
	for _, source := range []string{"list", "official", "catalog"} {
		t.Run(source, func(t *testing.T) {
			e := newOfficialEnv(t)
			if source == "official" {
				e.save(chooseChina, 200)
			}
			c := e.conn()
			if source == "catalog" {
				c.BaseURL = "https://api.openai.com/v1"
				c.ProviderID = new("openai")
			}
			c.AutoSync = true
			list := provider.ModelList{Models: []string{"glm-9"}, Cards: map[string]provider.ModelCard{}}
			for i, n := range []int64{4800000, 5280000, 5290000, 4800000} {
				switch source {
				case "list":
					list.Cards["glm-9"] = provider.ModelCard{Price: quoteUSD(n, 0, 0)}
				case "official":
					e.sells("glm-9", float64(n)/1e6, 1, 0.1)
				case "catalog":
					e.g.Catalog = upgradeCatalog()
					e.g.Catalog.SetModels("openai", priced("glm-9", float64(n)/1e6, 1))
				}
				c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", time.Now().UTC())
				c.SyncState = decodeSyncState(encodeSyncState(c.SyncState))
				items := c.SyncState.Changes
				if i == 0 || i == 3 {
					if len(items) != 0 {
						t.Errorf("step %d: %+v", i, items)
					}
				} else if len(items) != 1 || items[0].Before == nil || *items[0].Before.InputMicrosPer1M != 4800000 || *items[0].After.InputMicrosPer1M != n {
					t.Errorf("step %d: lost original quote: %+v", i, items)
				}
			}
		})
	}
}

func TestProviderChangeRelevance(t *testing.T) {
	e := newPriceEnv(t)
	e.g.Ledger = meter.New()
	c := e.conn()
	c.AutoSync = true
	now := time.Now().UTC()
	list := provider.ModelList{Models: []string{"unused", "used", "stale"}, Cards: map[string]provider.ModelCard{}}
	for _, id := range list.Models {
		list.Cards[id] = provider.ModelCard{Price: quoteUSD(1, 2, 3)}
	}
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", now)
	for _, id := range list.Models {
		list.Cards[id] = provider.ModelCard{Price: quoteUSD(2, 3, 4), OfflineAt: "2028-04-01"}
		if id == "unused" {
			continue
		}
		at := now
		if id == "stale" {
			at = at.Add(-31 * 24 * time.Hour)
		}
		if err := e.g.Ledger.Record(meter.Row{RequestID: id, Time: at, Attempts: []meter.Attempt{{ConnectionID: "a", UpstreamModel: id, Status: "ok"}}}); err != nil {
			t.Fatal(err)
		}
	}
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", now)
	if err := e.g.filterProviderChanges(t.Context(), c, c.SyncState, now); err != nil {
		t.Fatal(err)
	}
	if changes := c.SyncState.Changes; len(changes) != 2 || changes[0].Model != "used" || changes[1].Model != "used" {
		t.Errorf("unexpected reviews: %+v", changes)
	}
	e.g.channels.connections = []Connection{c}
	if items, u := e.g.providerReviews(now); len(items) != 2 || len(u) != 0 {
		t.Errorf("reviews: %d unknown %v", len(items), u)
	}
	e.g.channels.connections[0].AutoSync = false
	if items, u := e.g.providerReviews(now); len(items) != 0 || len(u) != 0 {
		t.Error("disabled account visible")
	}
	e.g.channels.connections[0].AutoSync = true
	e.g.channels.connections[0].BaseURL = "https://elsewhere.invalid/v1"
	if items, u := e.g.providerReviews(now); len(items) != 0 || len(u) != 1 {
		t.Error("old address visible")
	}
}
