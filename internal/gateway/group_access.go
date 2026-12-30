package gateway

import (
	"context"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/quota"
)

// managedProvider stands for every model of the connected accounts in a capability ID.
const managedProvider = "managed"

// unlisted is a name no model or provider can have. A group that may use it may
// use every other one too, including those added later.
const unlisted = "\x00"

// groupView is a group with what it means for its members, as enforcement decides it.
type groupView struct {
	groupRow
	Access groupAccess `json:"access"`
	// MemberLimits is what a member of only this group has without a personal limit.
	MemberLimits []memberDefault `json:"member_limits"`
}

type groupAccess struct {
	SearchAvailable  bool `json:"search_available"`
	WebSearch        bool `json:"web_search"`
	SearchConfigured bool `json:"search_configured"`
	// AllModels and Providers cover models added later as well.
	AllModels bool            `json:"all_models"`
	Providers []modelProvider `json:"providers"`
	// Patterns allow models by a part of the name, later ones too, and are not covered by the two above.
	Patterns []string `json:"patterns"`
	// Models are the existing ones: "managed/<name>", or "<provider>/<model>" of the configuration file.
	Models []string `json:"models"`
	// Configured are those of Models that the configuration file allows. The portal cannot take them away.
	Configured []string `json:"configured"`
	// Other are the permissions that are not about models.
	Other []string `json:"other"`
	// Revision goes back with a change of the group's models.
	Revision string `json:"revision"`
}

type modelProvider struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type memberDefault struct {
	Layer string `json:"layer"` // group or everyone
	quota.Limit
}

// configuredModel describes a model of the configuration file, with the field names of a model summary.
type configuredModel struct {
	PublicModel string           `json:"public_model"`
	DisplayName string           `json:"display_name,omitempty"`
	Family      string           `json:"family,omitempty"`
	ModelType   string           `json:"model_type,omitempty"`
	Retired     bool             `json:"retired,omitempty"`
	Context     int              `json:"context,omitempty"`
	Price       *adminModelPrice `json:"price"`
}

func (g *Gateway) configuredModels() ([]modelProvider, []configuredModel) {
	providers, models := []modelProvider{}, []configuredModel{}
	seen := map[string]bool{}
	for _, m := range g.Plugins() {
		if m.Kind != manifest.KindModel {
			continue
		}
		provider := m.Provider()
		if !slices.ContainsFunc(providers, func(p modelProvider) bool { return p.ID == provider }) {
			providers = append(providers, modelProvider{provider, m.Name})
		}
		for _, id := range g.modelIDs(m) {
			if seen[id] {
				continue
			}
			seen[id] = true
			name := strings.TrimPrefix(id, provider+"/")
			row := configuredModel{PublicModel: id}
			if g.Catalog != nil {
				if card, ok := g.Catalog.Lookup(provider, name); ok {
					row.DisplayName, row.Family, row.ModelType = card.Name, card.Family, card.ModelType
					row.Retired = card.Retired || card.Status == "deprecated"
				}
			}
			var lines []PriceLine
			lines, row.Context = g.modelPrices(m, name)
			for _, line := range lines {
				if row.Price == nil {
					row.Price = &adminModelPrice{Currency: line.Currency, Source: "configuration"}
				}
				switch line.Dim {
				case "input_tokens":
					row.Price.Input = &line.Amount
				case "output_tokens":
					row.Price.Output = &line.Amount
				case "cache_read_tokens":
					row.Price.CacheRead = &line.Amount
				case "cache_write_tokens":
					row.Price.CacheWrite = &line.Amount
				}
			}
			models = append(models, row)
		}
	}
	return providers, models
}

// existingModels lists the models that exist now, as capabilities name them without "model:".
func (g *Gateway) existingModels(configured []configuredModel) []string {
	ids := []string{}
	for _, c := range g.channels.snapshot() {
		ids = append(ids, managedProvider+"/"+c.PublicModel)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	for _, m := range configured {
		ids = append(ids, m.PublicModel)
	}
	return ids
}

// groupViews answers for every group with the checks that a request goes through.
func (g *Gateway) groupViews(ctx context.Context, groups []groupRow) ([]groupView, []configuredModel, error) {
	reach, err := g.Access.GroupReach()
	if err != nil {
		return nil, nil, err
	}
	providers, configured := g.configuredModels()
	providers = append([]modelProvider{{ID: managedProvider}}, providers...)
	ids := g.existingModels(configured)
	out := make([]groupView, len(groups))
	searchAvailable := len(g.Router.Vendors(g.Plugins(), "web-search")) > 0
	for i, row := range groups {
		allows := func(model string) bool { return reach.Allows(row.Name, "model:"+model) }
		a := groupAccess{SearchAvailable: searchAvailable, WebSearch: reach.Allows(row.Name, access.WebSearch), SearchConfigured: reach.Configured(row.Name, access.WebSearch), AllModels: allows(unlisted + "/" + unlisted), Providers: []modelProvider{}, Patterns: []string{},
			Models: []string{}, Configured: []string{}, Other: []string{}, Revision: reach.Revision(row.Name)}
		for _, p := range providers {
			if allows(p.ID + "/" + unlisted) {
				a.Providers = append(a.Providers, p)
			}
		}
		for _, id := range ids {
			if allows(id) {
				a.Models = append(a.Models, id)
				if reach.Configured(row.Name, "model:"+id) {
					a.Configured = append(a.Configured, id)
				}
			}
		}
		for _, permission := range row.Allow {
			model, ok := strings.CutPrefix(permission, "model:")
			if !ok && !slices.Contains(a.Other, permission) {
				a.Other = append(a.Other, permission)
			}
			provider, _, _ := strings.Cut(model, "/")
			covered := a.AllModels || slices.ContainsFunc(a.Providers, func(p modelProvider) bool { return p.ID == provider })
			if ok && strings.Contains(model, "*") && !covered && !slices.Contains(a.Patterns, model) {
				a.Patterns = append(a.Patterns, model)
			}
		}
		out[i] = groupView{groupRow: row, Access: a, MemberLimits: []memberDefault{}}
	}
	read := func(tx access.QuotaTx) error {
		for i := range out {
			layers, err := g.readQuotaLayers(ctx, tx, &access.Principal{Groups: []string{out[i].Name}})
			if err != nil {
				return err
			}
			for _, limit := range layers.effective() {
				out[i].MemberLimits = append(out[i].MemberLimits, memberDefault{limit.Layer, limit})
			}
		}
		return nil
	}
	if store := g.quotaRepo(); store != nil {
		return out, configured, store.WithQuotaRead(ctx, read)
	}
	return out, configured, read(nil)
}
