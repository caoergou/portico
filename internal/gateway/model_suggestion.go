package gateway

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/access"
)

// unknownModelError reports a requested model name that does not exist (or is
// not granted to the caller in static bare-name lookup). Its suggestion is
// computed strictly from models the caller is entitled to use and that are
// available, so unentitled models are never revealed or distinguished.
type unknownModelError struct {
	asked      string
	suggestion string
}

func (e *unknownModelError) Error() string { return hintAvailableModel.Error() }
func (e *unknownModelError) Unwrap() error { return hintAvailableModel }

const maxReflectedModelLen = 80

func sanitizeModelLabel(raw string) string {
	var b strings.Builder
	b.Grow(min(len(raw), maxReflectedModelLen))
	n := 0
	for _, r := range raw {
		if n >= maxReflectedModelLen {
			break
		}
		if unicode.IsControl(r) || r == '"' || r == '\\' {
			continue
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}

func (g *Gateway) newUnknownModelError(p *access.Principal, asked string, show bool) error {
	// Valid public names containing a slash have already been resolved.
	// In hidden mode an unresolved slash may name a supplier. Check before
	// truncating the label and before consulting the caller's catalog.
	if p == nil || p.User == "" || (!show && strings.Contains(asked, "/")) {
		return hintAvailableModel
	}
	clean := sanitizeModelLabel(asked)
	if clean == "" {
		return hintAvailableModel
	}
	return &unknownModelError{
		asked:      clean,
		suggestion: g.suggestEntitledModel(p, clean, show),
	}
}

// entitledAvailableModelNames returns the deduplicated set of model names and
// fixed-name slots that this caller is entitled to call and that are currently
// available. Unentitled or unavailable models are never included. Names with a
// provider are included while members may see providers.
func (g *Gateway) entitledAvailableModelNames(p *access.Principal, show bool) []string {
	seen := map[string]struct{}{}
	add := func(name string) {
		if name == "" {
			return
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
		}
	}

	// Only models are used here, so this needs no request to read the state of tools.
	caps, slots := g.slotSafeCapabilities(context.Background(), p, show)
	for _, vs := range g.visibleSlots(p, caps, slots) {
		add(vs.name)
	}

	// Qualifiers and static short names can reuse an old subscription
	// name even after the corresponding slot disappears.
	protected, readErr := access.SpendingBoundaryNames(context.Background(), g.configRepo())
	addAlternative := func(name string) {
		if _, reserved := slotIndex(slots, name); !reserved && readErr == nil && !protected[name] {
			add(name)
		}
	}
	for _, c := range g.memberSubscriptionRoutes(p, g.channels.snapshot(), "") {
		if !c.routable() {
			continue
		}
		if g.entitledForModel(p, "managed/"+c.PublicModel, "") {
			if id := memberProviderID(c.providerID, c.billingPolicy.Mode); show && id != "" && g.validateQualifiedName(id, c.PublicModel) == nil {
				addAlternative(id + "/" + c.PublicModel)
			}
		}
	}

	for _, c := range caps {
		if c.Kind != "model" || !c.Entitled || len(c.Missing) > 0 {
			continue
		}
		if c.Plugin == "managed" {
			if c.Available {
				add(g.memberModelName(c, show))
			}
			continue
		}
		addAlternative(c.Model)
		if show {
			add(c.Name)
		}
	}

	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func (g *Gateway) suggestEntitledModel(p *access.Principal, asked string, show bool) string {
	candidates := g.entitledAvailableModelNames(p, show)
	return closestModelMatch(asked, candidates)
}

func closestModelMatch(asked string, candidates []string) string {
	target := strings.ToLower(strings.TrimSpace(asked))
	targetLen := utf8.RuneCountInString(target)
	if targetLen < 2 || len(candidates) == 0 {
		return ""
	}
	maxDist := 2
	if targetLen >= 8 {
		maxDist = 3
	} else if targetLen <= 3 {
		maxDist = 1
	}

	best := ""
	bestDist := maxDist + 1
	for _, cand := range candidates {
		lower := strings.ToLower(cand)
		if lower == target {
			continue
		}
		d := levenshteinDistance(target, lower)
		if d < bestDist || (d == bestDist && cand < best) {
			best = cand
			bestDist = d
		}
	}
	if bestDist > maxDist {
		return ""
	}
	return best
}

func levenshteinDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	la, lb := len(ra), len(rb)
	if la == 0 {
		return lb
	}
	if lb == 0 {
		return la
	}
	prev := make([]int, lb+1)
	curr := make([]int, lb+1)
	for j := 0; j <= lb; j++ {
		prev[j] = j
	}
	for i := 1; i <= la; i++ {
		curr[0] = i
		for j := 1; j <= lb; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[lb]
}
