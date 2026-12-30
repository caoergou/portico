package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
	"github.com/caoergou/tollarch/internal/subscription"
)

// Snapshot the optional, supplier-reported limits relevant to a decision.
// An inference request never advances a reader, installs a package or causes
// a provider call. The independently required provider hard stop still owns
// admission when a chart is absent or stale.
type capacityReader struct {
	ctx      context.Context
	repo     access.ConfigRepository
	loaded   bool
	path     string
	catalog  extension.Catalog
	settings extensionSettings
	accounts poolAccounts
	heads    map[string]subscription.Snapshot
}

func (g *Gateway) capacityReader(ctx context.Context) *capacityReader {
	return &capacityReader{ctx: ctx, repo: g.configRepo()}
}

func (r *capacityReader) load() {
	r.loaded = true
	if r.repo == nil || os.Getenv("TOLLARCH_EXTENSION_DIR") == "" {
		return
	}
	var settings extensionSettings
	if _, err := r.repo.ReadSetting(r.ctx, "gateway", extensionSetting, &settings); err != nil || len(settings.Links) == 0 {
		return
	}
	path, catalog, err := extensionDirectory()
	if err != nil {
		return
	}
	rows, err := r.repo.ListChannels(r.ctx)
	if err != nil {
		return
	}
	r.path, r.catalog, r.settings, r.accounts = path, catalog, settings, reportAccounts(rows)
	r.heads = map[string]subscription.Snapshot{}
}

// Resolve each resource once for the whole set of accounts. The two receipts
// check both the configured reader (including expiry) and the cross-reader
// watermark. A changed file alone cannot claim either, including on a replica.
func (r *capacityReader) read(ref string) subscription.Snapshot {
	if !r.loaded {
		r.load()
	}
	if r.heads == nil {
		return subscription.Snapshot{}
	}
	if s, ok := r.heads[ref]; ok {
		return s
	}
	r.heads[ref] = subscription.Snapshot{}
	for _, l := range r.settings.Links {
		if l.Allowance != ref {
			continue
		}
		offer, ok := r.settings.reader(r.catalog, l.Plugin)
		if !ok {
			continue
		}
		matches := false
		for id, binding := range l.Members {
			if a := r.accounts[id]; a != nil && reportAccountID(a) == binding && readerAccount(offer, a) {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		var samples subscription.Samples
		now := time.Now().UTC()
		s, err := samples.ReadChecked(r.path, l.Source, l.Plugin, l.Resource, now, func(rep subscription.Report) bool {
			if rep.State != "ok" || rep.Withdrawn || rep.Allowance != ref || !rep.SharedEvidence(now) {
				return false
			}
			reader := sha256.Sum256([]byte("reader:" + l.ID))
			head := allowanceKey(ref)
			checks := []access.Observation{{Key: reader, At: rep.Observed, Digest: rep.Receipt()}, {Key: head, At: rep.Observed, Digest: rep.AllowanceReceipt()}}
			verified, err := access.CurrentObservations(r.ctx, r.repo, checks)
			return err == nil && verified[reader] && verified[head]
		})
		if err == nil && s.State == "ok" {
			r.heads[ref] = s
			break
		}
	}
	return r.heads[ref]
}

type planCapacity struct {
	blocked bool
	unit    string
	last    bool
}

func (r *capacityReader) capacity(consent access.SubscriptionConsent, model string) planCapacity {
	a := consent.Attribution
	if a == nil || len(a.Allowances) == 0 || len(a.Allowances) > 1 && !consent.Simultaneous {
		return planCapacity{}
	}
	var out planCapacity
	for _, ref := range a.Allowances {
		s := r.read(ref)
		limit := s.ForConsumer(model, "", a.Account, a.Project)
		if limit.Blocked {
			return planCapacity{blocked: true}
		}
		if limit.Unknown || len(a.Allowances) != 1 || len(s.Windows) != 1 {
			continue
		}
		w := s.Windows[0]
		// A remaining request is comparable only to another request in
		// an equivalent window. Never compare tokens to dollars or credits.
		if w.Unit == "requests" && w.Remaining != nil && w.Kind != "usage" {
			period, _ := json.Marshal([]any{w.RollingSeconds, w.Start, w.End})
			out.unit = planRouteRef(w.Unit, w.Kind, w.Scope, w.Schedule, w.Timezone, string(period))
			out.last = *w.Remaining <= 1
		}
	}
	return out
}

// Preserve WRR and affinity ordering except when all remaining choices in
// this tier have comparable request counts. Spend a last unit only when no
// peer has more room. The healthy continuation of a session wins first.
func preferRequestRoom(rows []candidate) []candidate {
	if len(rows) < 2 || !rows[0].planRoute.capacity.last {
		return rows
	}
	unit := rows[0].planRoute.capacity.unit
	if unit == "" || slices.ContainsFunc(rows, func(c candidate) bool { return c.planRoute.capacity.unit != unit }) {
		return rows
	}
	out := slices.Clone(rows)
	slices.SortStableFunc(out, func(a, b candidate) int {
		if a.planRoute.capacity.last == b.planRoute.capacity.last {
			return 0
		}
		if a.planRoute.capacity.last {
			return 1
		}
		return -1
	})
	return out
}
