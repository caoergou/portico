package gateway

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
)

// unsavedTools are the versions of tools that a server listed and that could not
// be saved. Calls and the pages for administrators must still know of them.
type unsavedTools struct {
	mu   sync.Mutex
	seen map[toolVersion]firstAndLast // when a version was listed, in the order of asked
}

type toolVersion struct{ key, hash string }

// seenTool is a version in the list that a server was asked for at asked, and
// that it had answered at answered.
type seenTool struct {
	toolVersion
	desc            string
	asked, answered time.Time
}

type firstAndLast struct{ first, last seenTool }

func (u *unsavedTools) keep(t seenTool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.seen == nil {
		u.seen = map[toolVersion]firstAndLast{}
	}
	seen, ok := u.seen[t.toolVersion]
	if !ok || t.asked.Before(seen.first.asked) {
		seen.first = t
	}
	if !ok || t.asked.After(seen.last.asked) {
		seen.last = t
	}
	u.seen[t.toolVersion] = seen
}

// drop removes this version only, and keeps what a later list had of it.
func (u *unsavedTools) drop(t seenTool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if seen, ok := u.seen[t.toolVersion]; ok && !seen.last.asked.After(t.asked) {
		delete(u.seen, t.toolVersion)
	} else if ok && !seen.first.asked.After(t.asked) {
		seen.first = seen.last
		u.seen[t.toolVersion] = seen
	}
}

// of returns the unsaved versions of one tool, or of all tools without a key, in
// the order in which the servers were asked.
func (u *unsavedTools) of(key string) []seenTool {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []seenTool
	for v, seen := range u.seen {
		if key != "" && v.key != key {
			continue
		}
		out = append(out, seen.first)
		if seen.last.asked.After(seen.first.asked) {
			out = append(out, seen.last)
		}
	}
	slices.SortFunc(out, func(a, b seenTool) int {
		return cmp.Or(a.asked.Compare(b.asked), cmp.Compare(a.hash, b.hash))
	})
	return out
}

// saveTool pins or compares a version that a server listed, after those of the
// tool that are still unsaved. When that fails it is unsaved too.
func (g *Gateway) saveTool(ctx context.Context, t seenTool) error {
	if len(g.unsaved.of(t.key)) == 0 {
		err := g.Access.CheckPin(ctx, t.key, t.hash, t.desc, t.asked, t.answered)
		if err != nil {
			g.unsaved.keep(t)
		}
		return err
	}
	g.unsaved.keep(t)
	return g.saveUnsaved(ctx, t.key)
}

// saveUnsaved saves what is unsaved of one tool, or of all without a key. The
// oldest comes first: the first version that was seen is the one to trust, and
// the last one is the one to review.
func (g *Gateway) saveUnsaved(ctx context.Context, key string) error {
	for _, t := range g.unsaved.of(key) {
		if err := g.Access.CheckPin(ctx, t.key, t.hash, t.desc, t.asked, t.answered); err != nil {
			return err
		}
		g.unsaved.drop(t)
	}
	return nil
}

// saveListedTools saves the versions in a list, also those that only other
// members may use: they share the cached list.
func (g *Gateway) saveListedTools(ctx context.Context, m *manifest.Manifest, tools []mcp.Tool, asked, answered time.Time) (saved bool) {
	inGroup := map[string]bool{}
	for _, names := range m.Tools {
		for _, name := range names {
			inGroup[name] = true
		}
	}
	saved = true
	for _, t := range tools {
		if !inGroup[t.Name] {
			continue
		}
		if err := g.saveTool(ctx, seenTool{toolVersion{pinKey(m.ID, t.Name), fingerprint(t)}, t.Description, asked, answered}); err != nil {
			saved = false
		}
	}
	return saved
}

// toolHeld returns the reviewed version of a tool and whether another one waits,
// saved or not. It writes nothing.
func (g *Gateway) toolHeld(ctx context.Context, key string) (reviewed string, held bool) {
	unsaved := g.unsaved.of(key) // before the row: a version leaves here once it is saved there
	reviewed, pending, err := g.Access.ToolPin(ctx, key)
	if err != nil || pending != "" {
		return "", true
	}
	for _, t := range unsaved {
		held = held || t.hash != reviewed
	}
	return reviewed, held
}

// toolChanged reports whether a tool must not be called until an admin reviews
// it. It writes only when another version of this tool is still unsaved.
func (g *Gateway) toolChanged(ctx context.Context, key string) (bool, error) {
	unsaved := g.unsaved.of(key) // before the row, as in toolHeld
	reviewed, pending, err := g.Access.ToolPin(ctx, key)
	if err != nil || pending != "" {
		return true, err
	}
	if !slices.ContainsFunc(unsaved, func(t seenTool) bool { return t.hash != reviewed }) {
		for _, t := range unsaved {
			g.unsaved.drop(t) // the row has it, and another replica can change the row
		}
		return false, nil
	}
	if err := g.saveUnsaved(ctx, key); err != nil {
		return true, err
	}
	_, held := g.toolHeld(ctx, key)
	return held, nil
}

func (g *Gateway) handleDrift(w http.ResponseWriter, r *http.Request) {
	if err := g.saveUnsaved(r.Context(), ""); err != nil {
		writeErr(w, err)
		return
	}
	drifted, err := g.Access.Drifted(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"drifted": drifted})
}
