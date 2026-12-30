package gateway

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

// One current proposal per source, model and kind. A later observation of
// different terms replaces it. Acceptance removes only the proposal, leaving
// the last observed terms in the directory as the baseline for the next read.
type providerChange struct {
	Kind      string                     `json:"kind"`
	Model     string                     `json:"model"`
	Source    string                     `json:"source"`
	Observed  time.Time                  `json:"observed"`
	Later     *time.Time                 `json:"later,omitempty"`
	Before    *catalog.CardCurrencyPrice `json:"before,omitempty"`
	After     *catalog.CardCurrencyPrice `json:"after,omitempty"`
	Previous  string                     `json:"previous,omitempty"`
	Date      string                     `json:"date,omitempty"`
	Successor string                     `json:"successor,omitempty"`
}

func snapshotText(s *connectionSyncState) *string {
	if s == nil {
		return nil
	}
	if s.raw != nil {
		return s.raw
	}
	return encodeSyncState(s)
}

func sameSnapshot(a, b *connectionSyncState) bool {
	return reflect.DeepEqual(snapshotText(a), snapshotText(b))
}

func (p providerChange) id(c Connection) string {
	b, _ := json.Marshal([]any{c.ID, c.Revision, p, c.SyncState.LastError != "", c.SyncState.Unchecked})
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

// ordered returns a price with its tiers from low to high, as billing reads
// them. A provider can publish the same tiers in another order.
func ordered(p *catalog.CardCurrencyPrice) *catalog.CardCurrencyPrice {
	if p == nil || len(p.Tiers) < 2 {
		return p
	}
	out := *p
	out.Tiers = slices.SortedFunc(slices.Values(p.Tiers), func(a, b catalog.CardPriceTier) int { return cmp.Compare(a.AboveTokens, b.AboveTokens) })
	return &out
}

func (g *Gateway) observeChanges(c Connection, s *connectionSyncState, prev map[string]upstreamModelEntry, now time.Time) {
	if c.SyncState != nil && c.SyncState.LastSyncedAt != nil && !c.SyncState.PartialBaseline && c.SyncState.ListAddress == s.ListAddress {
		s.Changes = slices.Clone(c.SyncState.Changes)
	} else {
		prev = nil
	}
	current := c
	current.SyncState = s
	current.notePlan()
	type key struct{ model, source, kind string }
	changes := map[key]providerChange{}
	for _, p := range s.Changes {
		changes[key{p.Model, p.Source, p.Kind}] = p
	}
	priceChange := func(model, source string, before, after *catalog.CardCurrencyPrice) {
		k := key{model, source, "price"}
		before, after = ordered(before), ordered(after)
		if open, ok := changes[k]; ok {
			if reflect.DeepEqual(open.After, after) {
				return
			}
			before = open.Before
		}
		if reflect.DeepEqual(before, after) {
			delete(changes, k)
			return
		}
		changes[k] = providerChange{Kind: "price", Model: model, Source: source, Observed: now, Before: before, After: after}
	}
	for i := range s.Upstream {
		m := &s.Upstream[i]
		old, known := prev[m.ID]
		if prev == nil || m.Status == "unchecked" {
			continue
		}
		put := func(p providerChange) {
			p.Observed, p.Model = now, m.ID
			changes[key{p.Model, p.Source, p.Kind}] = p
		}
		if m.Status != "new" {
			delete(changes, key{m.ID, "list", "addition"})
		} else if !known {
			put(providerChange{Kind: "addition", Source: "list"})
		}
		if known && !s.OnPlan && !c.SyncState.OnPlan {
			priceChange(m.ID, "list", old.ListPrice, m.ListPrice)
		}
		if m.OfflineAt != "" && (old.OfflineAt != m.OfflineAt || old.SuccessorModel != m.SuccessorModel) {
			for _, source := range []string{"directory", "list", "catalog"} {
				delete(changes, key{m.ID, source, "retirement"})
			}
			put(providerChange{Kind: "retirement", Source: m.DateSource, Date: m.OfflineAt, Previous: old.OfflineAt, Successor: m.SuccessorModel})
		}
	}
	// Use the same price selection as the next request. Persist quotes
	// across program upgrades, including an explicitly linked price list.
	s.Official = map[string]*catalog.CardCurrencyPrice{}
	for _, d := range current.Deployments {
		if d.archivedAt != nil || g.Catalog == nil || s.OnPlan {
			continue
		}
		ch, err := current.channel(d)
		if err != nil {
			continue
		}
		list := g.describeChannelDestination(ch).CatalogID
		model, source := ch.UpstreamModel, "catalog"
		q := ch.priceQuery(list)
		rates := g.resolvePrice(q)
		if link := d.OfficialPrice; link != nil {
			list, model = link.List, link.Model
			source = list + "/" + model
		} else if from, linked := rates.Source.List(); linked {
			list, model = from, rates.BaseModel // the account charges the official price
			source = list + "/" + model
		} else {
			if rates.Source == pricing.SourceBaseModel || rates.FactoredSource == pricing.SourceBaseModel {
				model = rates.BaseModel
				q.model, q.base = model, ""
				rates = g.resolvePrice(q)
			}
			if rates.Source != pricing.SourceCatalog && rates.FactoredSource != pricing.SourceCatalog {
				continue
			}
		}
		currency := rates.Currency
		if rates.Charged != nil {
			currency = rates.Charged.From // the maker's price, before the terms of the account
		}
		card, _ := g.Catalog.LookupCard(list, model)
		var price *catalog.CardCurrencyPrice
		if quote, ok := card.Prices[currency]; ok {
			price = &quote
		}
		target := ch.UpstreamModel
		if source == "catalog" {
			target = model
		}
		id := target + "\x00" + source
		s.Official[id] = price
		if prev != nil {
			if old, ok := c.SyncState.Official[id]; ok {
				// An account currency preference selects another baseline.
				if old != nil && price != nil && old.Currency != price.Currency {
					delete(changes, key{target, source, "price"})
					continue
				}
				priceChange(target, source, old, price)
			}
		}
	}
	s.Changes = nil
	for _, p := range changes {
		if p.Source == "catalog" {
			if listed, ok := changes[key{p.Model, "list", "price"}]; ok && reflect.DeepEqual(listed.After, p.After) && reflect.DeepEqual(listed.Before, p.Before) {
				continue
			}
		}
		if p.Kind == "price" && p.Source != "list" {
			if _, ok := s.Official[p.Model+"\x00"+p.Source]; !ok {
				continue
			}
		}
		s.Changes = append(s.Changes, p)
	}
	slices.SortFunc(s.Changes, func(a, b providerChange) int {
		if n := b.Observed.Compare(a.Observed); n != 0 {
			return n
		}
		return strings.Compare(a.Model+"\x00"+a.Kind+"\x00"+a.Source, b.Model+"\x00"+b.Kind+"\x00"+b.Source)
	})
}

// Only consult the ledger when the list changed for an unconfigured model.
// A read error must not discard the old snapshot and its pending decisions.
func (g *Gateway) filterProviderChanges(ctx context.Context, c Connection, s *connectionSyncState, now time.Time) error {
	configured := map[string]bool{}
	for _, d := range c.Deployments {
		if d.archivedAt == nil {
			configured[d.UpstreamModel] = true
			configured[strings.TrimSpace(d.BaseModel)] = true
		}
	}
	relevant := func(p providerChange) bool { return p.Kind == "addition" || configured[p.Model] }
	if !slices.ContainsFunc(s.Changes, func(p providerChange) bool { return !relevant(p) }) {
		return nil
	}
	if err := g.Ledger.EachSince(ctx, now.Add(-30*24*time.Hour), func(r meter.Row) {
		for _, a := range r.Attempts {
			if reviewAttempt(r, a, now) && auditAccount(a) == c.ID {
				configured[a.UpstreamModel] = true
			}
		}
	}); err != nil {
		return err
	}
	s.Changes = slices.DeleteFunc(s.Changes, func(p providerChange) bool { return !relevant(p) })
	return nil
}
