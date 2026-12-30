package gateway

import (
	"context"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
)

// memberModelName uses the same spelling in the model catalog, portal and client setup.
func (g *Gateway) memberModelName(c Capability, show bool) string {
	if show || c.Model == "" {
		return c.Name
	}
	if c.Plugin == "managed" && c.Name != c.Model {
		return g.hiddenManagedQualifier(c.Model)
	}
	return c.Model
}

// publicCapabilityID 按成员供应商可见开关返回面向成员侧的公开能力 ID。
// 隐藏模式下将静态模型的 model:<supplier>/<model> 投影为 model:<model>（保留模型名中的斜杠），
// 托管模型使用不与静态公开名称重叠的限定名。
func (g *Gateway) publicCapabilityID(capID string, show bool) string {
	if show {
		return capID
	}
	rest, ok := strings.CutPrefix(capID, "model:")
	if !ok {
		return capID
	}
	if name, managed := strings.CutPrefix(rest, "managed/"); managed {
		return "model:" + g.hiddenManagedQualifier(name)
	}
	if _, name, hasSlash := strings.Cut(rest, "/"); hasSlash && name != "" {
		return "model:" + name
	}
	return capID
}

func (g *Gateway) projectMemberRequest(req access.Request, show bool) access.Request {
	if !show {
		req.Capability = g.publicCapabilityID(req.Capability, false)
	}
	return req
}

func (g *Gateway) projectMemberRequests(reqs []access.Request, show bool) []access.Request {
	if len(reqs) == 0 {
		return []access.Request{}
	}
	out := make([]access.Request, len(reqs))
	for i, r := range reqs {
		out[i] = g.projectMemberRequest(r, show)
	}
	return out
}

// A granted but offline route must not make a different, usable route callable.
// Use the same preference when displaying a shared name and choosing an approval target.
func hiddenRouteRank(c Capability) int {
	switch {
	case c.Available && c.Entitled:
		return 3
	case c.Available:
		return 2
	case c.Entitled:
		return 1
	default:
		return 0
	}
}

// resolveMemberRequestTarget 将成员提交的公开能力 ID 解析为真实授权对象。
// 隐藏模式下仅接受门户公开能力 ID，任意供应商限定的内部静态模型 ID 均统一返回 found=false，避免存在性预言机。
func (g *Gateway) resolveMemberRequestTarget(ctx context.Context, p *access.Principal, capID string, show bool) (targetID string, entitled bool, found bool) {
	caps, _ := g.slotSafeCapabilities(ctx, p, show)
	if show {
		for _, c := range caps {
			if c.ID == capID {
				return c.ID, c.Entitled, true
			}
		}
		return "", false, false
	}
	var matches []Capability
	for _, c := range caps {
		if g.publicCapabilityID(c.ID, false) == capID {
			matches = append(matches, c)
		}
	}
	if len(matches) == 0 {
		return "", false, false
	}
	slices.SortStableFunc(matches, func(a, b Capability) int {
		if rank := hiddenRouteRank(b) - hiddenRouteRank(a); rank != 0 {
			return rank
		}
		aPending := a.Request != nil && a.Request.Status == "pending"
		bPending := b.Request != nil && b.Request.Status == "pending"
		if aPending != bPending {
			if aPending {
				return -1
			}
			return 1
		}
		if a.Priority != b.Priority {
			if a.Priority > b.Priority {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return matches[0].ID, matches[0].Entitled, true
}

func mergeHiddenRequest(a, b *access.Request, entitled bool) *access.Request {
	keep := func(r *access.Request) *access.Request {
		if r == nil || (entitled && r.Status == "approved") {
			return nil
		}
		cp := *r
		return &cp
	}
	a, b = keep(a), keep(b)
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if (a.Status == "pending") != (b.Status == "pending") {
		if b.Status == "pending" {
			return b
		}
		return a
	}
	if b.Created.After(a.Created) || (b.Created.Equal(a.Created) && b.ID < a.ID) {
		return b
	}
	return a
}
