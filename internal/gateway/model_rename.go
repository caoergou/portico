package gateway

import (
	"errors"
	"fmt"
	"math"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
)

type modelRenameRequest struct {
	Model  string     `json:"model"`
	Name   string     `json:"name"`
	Routes []routeRef `json:"routes"` // every route of the model, as it was read
	// Merge confirms joining a model that already has the new name.
	Merge bool `json:"merge,omitempty"`
	// FixedNames is the list reviewed even when the administrator opts out.
	FixedNames       []string `json:"fixed_names"`
	UpdateFixedNames bool     `json:"update_fixed_names,omitempty"`
}

var errModelNameTaken = errors.New("a model with this name already exists")

// renameModel changes the name clients call, for every supplier at once. The
// access granted for the old name moves along, unless the model joins another
// one: then the rules of that model apply.
func (g *Gateway) renameModel(req modelRenameRequest, actor auditActorContext) error {
	if !channelModel.MatchString(req.Name) {
		return badRequestHint("Use a model name of at most 128 letters, digits, dots, dashes, underscores or colons.")
	}
	if req.Name == req.Model {
		return badRequestHint("Choose a different model name.")
	}
	if _, fixed := g.lookupSlot(req.Name); fixed {
		return badRequestHint("A fixed model name already uses this name. Choose another name.")
	}
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	if g.configRepo() == nil {
		return badRequestHint("Configure SQLite storage before renaming a model.")
	}
	conns := slices.Clone(g.channels.connections)
	want, err := matchRoutes(conns, req.Routes, func(_ Connection, d Deployment) bool { return d.PublicModel == req.Model })
	if err != nil {
		return err
	}
	merge, err := g.mergeTarget(req)
	if err != nil {
		return err
	}
	priorities := map[int32]int32{}
	if merge {
		if priorities, err = g.prioritiesBelow(req); err != nil {
			return err
		}
	} else if err := g.validatePublicName(req.Name, req.Model); err != nil {
		return err
	}
	var changes access.AuditChanges
	for ci := range conns {
		previous := conns[ci]
		c := previous.clone()
		changed := false
		for i := range c.Deployments {
			d := &c.Deployments[i]
			if _, ok := want[d.ID]; !ok {
				continue
			}
			d.PublicModel, changed = req.Name, true
			if next, ok := priorities[d.Priority]; ok {
				d.Priority = next
			}
			if d.Revision, err = nextRevision(d.Revision); err != nil {
				return err
			}
			row, err := c.channel(*d)
			if err != nil {
				return err
			}
			if err := g.validateChannel(row); err != nil {
				return badRequestCause("This model name is already in use by the configuration. Choose another name.", err)
			}
		}
		if !changed {
			continue
		}
		if c.Revision, err = nextRevision(c.Revision); err != nil {
			return err
		}
		conns[ci] = c
	}
	changes.Add("", "public_model", req.Model, req.Name)
	ev := routeAudit(actor, "model.rename", "model", req.Name, req.Name,
		fmt.Sprintf("model.rename %s -> %s (routes=%d, merge=%t)", req.Model, req.Name, len(want), merge), changes)
	return g.commitRoutingRename(conns, g.channels.proxies, &ev, func() (access.ModelRename, error) {
		slices.Sort(req.FixedNames)
		rename := access.ModelRename{From: req.Model, To: req.Name, Merge: merge, Reviewed: req.FixedNames, UpdateFixedNames: req.UpdateFixedNames}
		if !req.UpdateFixedNames {
			return rename, nil
		}
		for _, slot := range g.slotList() {
			next, used := repointSlot(slot, req.Model, req.Name)
			if !used {
				continue
			}
			rename.Slots = append(rename.Slots, next)
			changes.Add(slot.Name, "primary_model", slot.PrimaryModel, next.PrimaryModel)
			changes.Add(slot.Name, "fallback_models", strings.Join(slot.FallbackModels, ", "), strings.Join(next.FallbackModels, ", "))
		}
		ev = withAuditChanges(ev, req.Name, changes)
		return rename, nil
	})
}

// mergeTarget reports whether the new name belongs to a live model. Joining it
// needs a confirmation, and no provider may supply the same model twice.
func (g *Gateway) mergeTarget(req modelRenameRequest) (bool, error) {
	supplied := map[string]bool{}
	for _, row := range g.channels.rows {
		if row.PublicModel == req.Name {
			supplied[row.ConnectionID+"\x00"+row.UpstreamModel] = true
		}
	}
	if len(supplied) == 0 {
		return false, nil
	}
	if !req.Merge {
		return false, errModelNameTaken
	}
	for _, row := range g.channels.rows {
		if row.PublicModel == req.Model && supplied[row.ConnectionID+"\x00"+row.UpstreamModel] {
			return false, badRequestHint("One provider supplies both models with the same provider model ID. Remove it from one of them first.")
		}
	}
	return true, nil
}

// prioritiesBelow keeps the order of the renamed suppliers and places them
// after the suppliers of the model they join.
func (g *Gateway) prioritiesBelow(req modelRenameRequest) (map[int32]int32, error) {
	lowest := int64(math.MaxInt32)
	var levels []int32 // rows are sorted by falling priority
	for _, row := range g.channels.rows {
		switch row.PublicModel {
		case req.Name:
			lowest = min(lowest, int64(row.Priority))
		case req.Model:
			if !slices.Contains(levels, row.Priority) {
				levels = append(levels, row.Priority)
			}
		}
	}
	if lowest-int64(len(levels)) < math.MinInt32 {
		return nil, badRequestHint("Change the provider order of the existing model, then rename again.")
	}
	out := make(map[int32]int32, len(levels))
	for i, level := range levels {
		out[level] = int32(lowest - int64(i) - 1)
	}
	return out, nil
}

// repointSlot replaces a model in a fixed name's chain. A model never appears
// twice in one chain.
func repointSlot(slot modelSlot, from, to string) (modelSlot, bool) {
	chain := append([]string{slot.PrimaryModel}, slot.FallbackModels...)
	if !slices.Contains(chain, from) {
		return slot, false
	}
	next := []string{}
	for _, name := range chain {
		if name == from {
			name = to
		}
		if !slices.Contains(next, name) {
			next = append(next, name)
		}
	}
	slot.PrimaryModel, slot.FallbackModels = next[0], next[1:]
	return slot, true
}

func (g *Gateway) handleRenameModel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the new name as application/json."}})
		return
	}
	var req modelRenameRequest
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 64<<10), &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Invalid rename JSON or unknown field."}})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	err := g.renameModel(req, g.auditActor(w, r))
	var changed *access.FixedNamesChanged
	switch {
	case errors.As(err, &changed):
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"type": "conflict", "code": "fixed_names_changed", "message": changed.Error(), "fixed_names": changed.Names, "request_id": w.Header().Get("X-Tollarch-Request-Id")}})
		return
	case errors.Is(err, errModelNameTaken):
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"type": "conflict", "code": "model_name_taken", "request_id": w.Header().Get("X-Tollarch-Request-Id"), "message": "A model with this name already exists. Confirm to merge the two models."}})
		return
	case errors.Is(err, access.ErrSlotConflict):
		err = errRoutesChanged
	}
	writeChannelSaveResult(w, false, map[string]any{"ok": true, "name": req.Name}, err)
}
