package gateway

import (
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/provider"
)

func TestProviderChangeObservations(t *testing.T) {
	e := newPriceEnv(t)
	c := e.conn()
	c.AutoSync = false
	list := provider.ModelList{Models: []string{"a-deployment", "extra"}, Cards: map[string]provider.ModelCard{"a-deployment": {Price: quoteUSD(4800000, 0, 0)}}}
	refresh := func() { c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", time.Now().UTC()) }
	refresh()
	if len(c.SyncState.Changes) != 0 {
		t.Fatal("not opted in")
	}
	c.AutoSync = true
	c.SyncState = nil
	refresh()
	if len(c.SyncState.Changes) != 0 {
		t.Fatal("first reading must be a baseline")
	}
	list.Models = append(list.Models, "new-model")
	refresh()
	if len(c.SyncState.Changes) != 1 || c.SyncState.Changes[0].Kind != "addition" || c.SyncState.Changes[0].Model != "new-model" {
		t.Fatalf("addition: %+v", c.SyncState.Changes)
	}
	list.Cards["a-deployment"] = provider.ModelCard{Price: quoteUSD(5280000, 0, 0), OfflineAt: "2027-04-01"}
	refresh()
	refresh()
	if len(c.SyncState.Changes) != 3 {
		t.Fatalf("duplicate or missing: %+v", c.SyncState.Changes)
	}
	list.Models = nil
	list.Truncated = true
	refresh()
	if !c.SyncState.Unchecked || len(c.SyncState.Changes) != 3 || c.SyncState.Upstream[0].Retired {
		t.Fatalf("partial list: %+v", c.SyncState)
	}
}

func TestProviderChangeOfficialAndOwn(t *testing.T) {
	e := newOfficialEnv(t)
	e.save(chooseChina, 200)
	c := e.conn()
	c.AutoSync = true
	list := provider.ModelList{Models: []string{"glm-9"}}
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", time.Now().UTC())
	e.sells("glm-9", 0.7, 1, 0.1)
	s, _ := e.g.diffUpstreamDirectory(c, list, "", time.Now().UTC())
	if len(s.Changes) != 1 || s.Changes[0].Source != "zhipuai/glm-9" || *s.Changes[0].After.InputMicrosPer1M != 700000 {
		t.Fatalf("official: %+v", s.Changes)
	}
	e.save(ownPrice, 200)
	e.readList(map[string]provider.ModelCard{"glm-9": {Price: quoteUSD(9000000, 0, 0)}})
	if p := e.adminPrice(); p == nil || p.Source != "rate_card" || *p.Input != 3 {
		t.Fatalf("overwrote own price: %+v", p)
	}
}
