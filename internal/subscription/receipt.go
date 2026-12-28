package subscription

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"slices"
	"time"
)

func instant(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	return new(at.UTC())
}

// AllowanceReceipt covers the supplier facts at the observation instant.
// Reader names, delivery channel, local aliases and freshness policy stay
// with the individual reader. Set ordering and clock offsets are immaterial.
func (r Report) AllowanceReceipt() [32]byte {
	r.Plugin, r.Resource, r.Origin = "", "", ""
	r.Observed, r.ValidUntil = r.Observed.UTC(), time.Time{}
	r.Windows = slices.Clone(r.Windows)
	for i := range r.Windows {
		w := &r.Windows[i]
		w.Start, w.End, w.Next = instant(w.Start), instant(w.End), instant(w.Next)
		w.Models = slices.Sorted(slices.Values(w.Models))
	}
	slices.SortFunc(r.Windows, func(a, b Window) int { return cmp.Compare(a.ID, b.ID) })
	r.Resets = slices.Clone(r.Resets)
	for i := range r.Resets {
		g := &r.Resets[i]
		g.Expires, g.ConsumedAt = instant(g.Expires), instant(g.ConsumedAt)
		g.Covers = slices.Sorted(slices.Values(g.Covers))
		g.Usable = g.usable()
		g.Available = nil
	}
	slices.SortFunc(r.Resets, func(a, b Grant) int { return cmp.Compare(a.ID, b.ID) })
	body, _ := json.Marshal(r)
	return sha256.Sum256(body)
}
