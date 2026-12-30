package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
	"github.com/caoergou/tollarch/internal/subscription"
)

type reportLink struct {
	Allowance string            `json:"allowance_ref,omitempty"`
	ID        string            `json:"id"`
	Plugin    string            `json:"plugin"`
	Resource  string            `json:"resource"`
	Source    string            `json:"source"`
	Members   map[string]string `json:"members"`
	Automatic bool              `json:"automatic"`
}

// A balance belongs to the credential reviewed at connection time. Keep
// only its opaque reference, never the environment name or a secret.
func reportAccountID(a *access.ChannelRecord) string {
	return subscriptionID(a.ID, access.SubscriptionPlan{
		Provider: loadedProvider(a.BaseURL, a.ProviderID, a.Name, a.ID),
		BaseURL:  a.BaseURL, CreatedAt: a.CreatedAt,
		Credential: access.CredentialRef(a.CredentialEnv, a.SecretUpdatedAt),
	})
}

type reportView struct {
	withdrawn     bool
	subject       string
	entitlement   string
	claim         string
	receipt       [32]byte
	observed      time.Time
	previous      string
	Reference     string                  `json:"allowance_ref,omitempty"`
	SharedWith    string                  `json:"shared_with,omitempty"`
	Subscriptions []string                `json:"subscription_ids,omitempty"`
	Models        []allowanceAvailability `json:"models,omitempty"`
	ID            string                  `json:"id"`
	Plugin        string                  `json:"plugin"`
	Source        string                  `json:"source"`
	Automatic     bool                    `json:"automatic"`
	AccountIDs    []string                `json:"account_ids"`
	Missing       int                     `json:"missing"`
	Usage         subscription.Snapshot   `json:"usage"`
	Checked       *time.Time              `json:"checked_at,omitempty"`
}

type reportCache struct {
	sync.Mutex
	samples map[string]*reportSample
}

type reportSample struct {
	samples subscription.Samples
	checked time.Time
}

func (g *Gateway) reportViews(ctx context.Context, s extensionSettings, accounts poolAccounts, path string, c extension.Catalog, background bool) []reportView {
	cache := &g.reportCache
	cache.Lock()
	defer cache.Unlock()
	views := []reportView{}
	now := time.Now().UTC()
	keep := map[string]*reportSample{}
	for _, l := range s.Links {
		v := reportView{ID: l.ID, Plugin: l.Plugin, Source: l.Source, Automatic: l.Automatic, AccountIDs: []string{}}
		offer, active := s.reader(c, l.Plugin)
		for id, reference := range l.Members {
			if account := accounts[id]; account != nil && reportAccountID(account) == reference && (!active || readerAccount(offer, account)) {
				v.AccountIDs = append(v.AccountIDs, id)
			} else {
				v.Missing++
			}
		}
		slices.Sort(v.AccountIDs)
		v.Usage.State = "paused"
		if active {
			entry := cache.samples[l.ID]
			if entry == nil {
				entry = &reportSample{}
			}
			keep[l.ID] = entry
			if !background || l.Automatic {
				v.Usage, _ = entry.samples.ReadChecked(path, l.Source, l.Plugin, l.Resource, now, func(r subscription.Report) bool {
					if r.Allowance != l.Allowance {
						return false
					}
					if r.SharedEvidence(now) {
						v.withdrawn = r.Withdrawn
						v.subject = r.AllowanceSubject()
						// Keep a disputed candidate for cross-reader reconciliation,
						// even when this reader alone cannot show the quantity.
						v.claim, v.entitlement, v.observed, v.receipt = r.Allowance, r.Entitlement, r.Observed, r.AllowanceReceipt()
					}
					key := sha256.Sum256([]byte("reader:" + l.ID))
					ok, err := access.AcceptObservation(ctx, g.configRepo(), key, r.Observed, r.Receipt())
					return ok && err == nil
				})
				entry.checked = now
				v.Checked = &now
			}
		}
		if v.claim != "" && !keep[l.ID].samples.Previous.Observed.IsZero() {
			v.previous = fmt.Sprintf("%x", keep[l.ID].samples.Previous.AllowanceReceipt())
		}
		views = append(views, v)
	}
	cache.samples = keep
	g.combineAllowances(ctx, views, g.allowanceMembers(ctx, views, accounts))
	return views
}

// StartSubscriptionReports preloads only explicitly selected local reports.
// It never probes a model, starts an allowance window, signs in or buys usage.
func (g *Gateway) StartSubscriptionReports(ctx context.Context) {
	if g.PublicDemo != nil || os.Getenv("TOLLARCH_EXTENSION_DIR") == "" {
		return
	}
	go func() {
		timer := time.NewTicker(5 * time.Minute)
		defer timer.Stop()
		for {
			g.preloadReports(ctx)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
		}
	}()
}

func (g *Gateway) preloadReports(ctx context.Context) {
	repo := g.configRepo()
	if repo == nil {
		return
	}
	var settings extensionSettings
	if _, err := repo.ReadSetting(ctx, "gateway", extensionSetting, &settings); err != nil {
		return
	}
	if !slices.ContainsFunc(settings.Links, func(l reportLink) bool { return l.Automatic }) {
		return
	}
	path, c, err := extensionDirectory()
	if err == nil {
		var accounts poolAccounts
		if slices.ContainsFunc(settings.Links, func(l reportLink) bool { return l.Automatic && l.Allowance != "" }) {
			rows, err := repo.ListChannels(ctx)
			if err != nil {
				return
			}
			accounts = reportAccounts(rows)
		}
		g.reportViews(ctx, settings, accounts, path, c, true)
	}
}

type reportLinkChange struct {
	Revision *int64 `json:"revision"`
	Action   string `json:"action"`
	Plugin   string `json:"plugin"`

	Acknowledge bool   `json:"acknowledge_risk"`
	Source      string `json:"source"`
	Link        string `json:"link"`
	Accounts    []struct {
		ID       string `json:"id"`
		Revision uint64 `json:"revision"`
	} `json:"accounts"`
}

func (in reportLinkChange) apply(s *extensionSettings, c extension.Catalog, path string, accounts poolAccounts, changes *access.AuditChanges) error {
	if !validExtensionAction(in.Plugin, in.Action) {
		return errBadRequest
	}
	switch in.Action {
	case "connect":
		offer, ok := s.reader(c, in.Plugin)
		if !ok || len(s.Links) >= 256 || !extension.ValidID(in.Source) {
			return errBadRequest
		}
		var sample subscription.Samples
		if _, err := sample.Read(path, in.Source, in.Plugin, "", time.Now().UTC()); err != nil {
			if errors.Is(err, subscription.ErrReportUnreadable) {
				return hintReportUnreadable
			}
			return hintReportInvalid
		}
		link := reportLink{ID: newID(), Allowance: sample.Current.Allowance, Source: in.Source, Plugin: in.Plugin, Resource: sample.Current.Resource, Members: map[string]string{}}
		for _, ref := range in.Accounts {
			a := accounts[ref.ID]
			if a == nil || a.Revision != ref.Revision {
				return access.ErrQuotaSettingsConflict
			}
			if _, dup := link.Members[ref.ID]; dup || !readerAccount(offer, a) {
				return errBadRequest
			}
			link.Members[ref.ID] = reportAccountID(a)
			changes.Add(a.Name, "usage_report", "", "linked")
		}
		for _, other := range s.Links {
			if other.Source == link.Source || other.Resource == link.Resource && other.Plugin == link.Plugin {
				return access.ErrQuotaSettingsConflict
			}
		}
		changes.Add("", "usage_report", "", link.Source)
		s.Links = append(s.Links, link)
	case "disconnect", "preload", "pause":
		index := slices.IndexFunc(s.Links, func(l reportLink) bool { return l.ID == in.Link && l.Plugin == in.Plugin })
		if index < 0 {
			return access.ErrQuotaSettingsConflict
		}
		l := &s.Links[index]
		if in.Action == "disconnect" {
			changes.Add("", "usage_report", l.Source, "")
			s.Links = slices.Delete(s.Links, index, index+1)
		} else {
			on := in.Action == "preload"
			if on {
				if _, ok := s.reader(c, in.Plugin); !ok || !in.Acknowledge {
					return errBadRequest
				}
			}
			if on == l.Automatic {
				return errBadRequest
			}
			changes.Add(l.Source, "preload", strconv.FormatBool(l.Automatic), strconv.FormatBool(on))
			l.Automatic = on
		}
	default:
		return errBadRequest
	}
	return nil
}

func reportAccounts(rows []access.ChannelRecord) poolAccounts {
	accounts := poolAccounts{}
	for i := range rows {
		if rows[i].ArchivedAt == nil {
			accounts[rows[i].ID] = &rows[i]
		}
	}
	return accounts
}

func (g *Gateway) handleSubscriptionProviders(w http.ResponseWriter, r *http.Request) {
	if g.previewExtensions() && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		// Keep the example out of reportViews and the routing/allowance tables.
		now := time.Now().UTC()
		report := subscription.Report{
			Origin: "import", State: "ok", Observed: now, ValidUntil: now.Add(time.Hour),
			Overage: "off", DebitOrder: []string{"included", "stop"},
			Windows: []subscription.Window{{
				ID: "weekly", Kind: "fixed", Unit: "requests", Scope: "organization",
				Start: new(now.Add(-72 * time.Hour)), End: new(now.Add(96 * time.Hour)),
				Used: new(360.), Total: new(1000.),
			}},
			Resets: []subscription.Grant{},
		}
		writeJSON(w, http.StatusOK, map[string]any{"demo": true, "sample": report.Snapshot(subscription.Report{}, now), "revision": 0, "providers": []any{}, "reports": []any{}})
		return
	}
	repo := g.configRepo()
	if repo == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	rows, err := repo.ListChannels(r.Context())
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	accounts := reportAccounts(rows)
	path, c, _ := extensionDirectory()
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		settings := extensionSettings{Installed: map[string]installation{}}
		rev, err := repo.ReadSetting(r.Context(), "gateway", extensionSetting, &settings)
		if err != nil || settings.Installed == nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		type choice struct {
			ID       string   `json:"id"`
			Name     string   `json:"name"`
			Provider string   `json:"provider"`
			Plan     string   `json:"plan"`
			Eligible []string `json:"eligible"`
		}
		choices := []choice{}
		for _, offer := range c.Offers {
			if _, ok := settings.reader(c, offer.ID); ok {
				eligible := []string{}
				for id, account := range accounts {
					if readerAccount(offer, account) {
						eligible = append(eligible, id)
					}
				}
				slices.Sort(eligible)
				choices = append(choices, choice{offer.ID, offer.Name, offer.Vendor, offer.Product, eligible})
			}
		}
		out := map[string]any{"revision": rev, "providers": choices, "reports": g.reportViews(r.Context(), settings, accounts, path, c, false)}
		if c.LoadError != "" {
			out["catalog_error"] = c.LoadError
		}
		if c.Unreadable > 0 {
			out["catalog_unreadable"] = c.Unreadable
		}
		if c.BadSignature > 0 {
			out["catalog_bad_signature"] = c.BadSignature
		}
		if c.Rejected > 0 {
			out["catalog_rejected"] = c.Rejected
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var in reportLinkChange
	if err := decodeChannelJSON(r.Body, &in); err != nil || in.Revision == nil || *in.Revision < 0 {
		writeErr(w, errBadRequest)
		return
	}
	actor := g.auditActor(w, r)
	refs := make(poolAccounts)
	if in.Action == "connect" {
		for _, ref := range in.Accounts {
			if a := accounts[ref.ID]; a != nil {
				refs[ref.ID] = a
			}
		}
	}
	rev, err := access.UpdateAccountSetting(r.Context(), repo, refs, extensionSetting, func(cur int64, decode func(any) error) (int64, any, access.AuditEvent, error) {
		fail := func(err error) (int64, any, access.AuditEvent, error) { return 0, nil, access.AuditEvent{}, err }
		if cur != *in.Revision {
			return fail(access.ErrQuotaSettingsConflict)
		}
		var settings extensionSettings
		if err := decode(&settings); err != nil || cur > 0 && settings.Installed == nil {
			return fail(errLedgerUnavailable)
		}
		var changes access.AuditChanges
		if err := in.apply(&settings, c, path, accounts, &changes); err != nil {
			return fail(err)
		}
		return cur, settings, routeAudit(actor, "subscription_provider."+in.Action, "gateway", extensionSetting, in.Plugin, "", changes), nil
	})
	writeExtensionResult(w, rev, err)
}
