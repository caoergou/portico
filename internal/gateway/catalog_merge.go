package gateway

import (
	"slices"

	"github.com/caoergou/tollarch/internal/catalog"
)

// mergedCatalogModel describes one public model served by several routes, such
// as the Chat and Messages endpoints of the same account. Identity fields come
// from the first matched record; a capability is claimed only when every
// route agrees, and limits use the smallest known value. When any route has no
// catalog match, one route must not speak for the whole pool, so the result is nil.
func (g *Gateway) mergedCatalogModel(routes []Channel) *catalog.Model {
	var out *catalog.Model
	for _, route := range routes {
		rec := g.describeChannelDestination(route).CatalogModel
		if rec == nil {
			return nil
		}
		if out == nil {
			copy := *rec
			copy.Retired = copy.Retired || copy.Status == "deprecated"
			if rec.Modalities != nil {
				copy.Modalities = &catalog.Modalities{Input: slices.Clone(rec.Modalities.Input), Output: slices.Clone(rec.Modalities.Output)}
			}
			if len(rec.Tiers) > 0 {
				copy.Tiers = slices.Clone(rec.Tiers)
			}
			if len(rec.ReasoningOptions) > 0 {
				copy.ReasoningOptions = slices.Clone(rec.ReasoningOptions)
			}
			out = &copy
			continue
		}
		recRetired := rec.Retired || rec.Status == "deprecated"
		out.Retired = out.Retired && recRetired
		if !out.Retired && out.Status == "deprecated" {
			out.Status = rec.Status
		}
		out.ToolCall = andCapability(out.ToolCall, rec.ToolCall)
		out.Reasoning = andCapability(out.Reasoning, rec.Reasoning)
		out.StructuredOutput = andCapability(out.StructuredOutput, rec.StructuredOutput)
		out.Context = minPositive(out.Context, rec.Context)
		out.MaxOutput = minPositive(out.MaxOutput, rec.MaxOutput)
		switch {
		case out.Modalities == nil:
		case rec.Modalities == nil:
			out.Modalities = nil
		default:
			out.Modalities.Input = intersect(out.Modalities.Input, rec.Modalities.Input)
			out.Modalities.Output = intersect(out.Modalities.Output, rec.Modalities.Output)
		}
	}
	return out
}

// mergedInputPolicy intersects per-route input allowlists. A nil policy allows
// every modality the catalog lists, so it does not narrow the others.
func mergedInputPolicy(routes []Channel) []string {
	var out []string
	restricted := false
	for _, route := range routes {
		if route.InputModalities == nil {
			continue
		}
		if !restricted {
			out, restricted = slices.Clone(route.InputModalities), true
			continue
		}
		out = intersect(out, route.InputModalities)
	}
	if restricted && out == nil {
		return []string{}
	}
	return out
}

// resolveDisplayCatalogModel 为展示层返回模型目录元数据；精确合并失败时按规范模型名回填，不改变计费与路由校验。
func (g *Gateway) resolveDisplayCatalogModel(routes []Channel, publicModel string) *catalog.Model {
	if rec := g.mergedCatalogModel(routes); rec != nil {
		return rec
	}
	for _, r := range routes {
		if rec := g.describeChannelDestination(r).CatalogModel; rec != nil {
			return rec
		}
	}
	if g.Catalog == nil {
		return nil
	}
	for _, r := range routes {
		hint := g.describeChannelDestination(r).SupplierID
		if rec, ok := g.Catalog.LookupCanonicalDisplay(hint, r.effectiveCatalogModel()); ok {
			return &rec
		}
	}
	if rec, ok := g.Catalog.LookupCanonicalDisplay("", publicModel); ok {
		return &rec
	}
	return nil
}

func andCapability(a, b *bool) *bool {
	switch {
	case a == nil || b == nil:
		if a != nil && !*a || b != nil && !*b {
			no := false
			return &no
		}
		return nil
	default:
		v := *a && *b
		return &v
	}
}

func minPositive(a, b int) int {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	default:
		return min(a, b)
	}
}

func intersect(a, b []string) []string {
	var out []string
	for _, v := range a {
		if slices.Contains(b, v) {
			out = append(out, v)
		}
	}
	return out
}
