package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/skills"
)

func (g *Gateway) skill(id string) *skills.Skill {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.skills[id]
}

const agentSkillsDiscoverySchema = "https://schemas.agentskills.io/discovery/0.2.0/schema.json"

type wellKnownAgentSkillEntry struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url"`
	Digest      string `json:"digest"`
}

type wellKnownAgentSkillsIndex struct {
	Schema string                     `json:"$schema"`
	Skills []wellKnownAgentSkillEntry `json:"skills"`
}

// handleWellKnownAgentSkills implements RFC 8615 /.well-known/agent-skills/index.json
// following the agentskills.io discovery schema with sha256 digests and ETag caching.
func (g *Gateway) handleWellKnownAgentSkills(w http.ResponseWriter, r *http.Request) {
	if w.Header().Get("X-Tollarch-Request-Id") == "" {
		w.Header().Set("X-Tollarch-Request-Id", newID())
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"error": map[string]string{"type": "method_not_allowed", "message": "method not allowed"},
		})
		return
	}

	// Data-plane key auth only (B1): anonymous or browser-cookie callers receive 401 so
	// discovery disclosure is monotonically <= the least-privileged signed-in member.
	p := principalFrom(r.Context())
	if p == nil {
		rawKey := access.BearerKey(r)
		if rawKey == "" {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Vary", "Authorization, X-API-Key")
			writeErr(w, access.ErrUnauthenticated)
			return
		}
		authP, err := g.Access.Authenticate(rawKey)
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Vary", "Authorization, X-API-Key")
			writeErr(w, err)
			return
		}
		p = authP
	}

	list := g.mySkills(p)
	cacheControl := "private, max-age=60"

	base := g.baseURL(r)
	entries := make([]wellKnownAgentSkillEntry, 0, len(list))
	for _, s := range list {
		raw, err := s.ReadFile("SKILL.md")
		if err != nil {
			continue // INV-03: unreadable skill stays absent rather than empty hash.
		}
		sum := sha256.Sum256(raw)
		name := s.Name
		if name == "" {
			name = s.ID
		}
		entries = append(entries, wellKnownAgentSkillEntry{
			Name:        name,
			Type:        "skill-md",
			Description: s.Description,
			URL:         base + "/v1/skills/" + url.PathEscape(name) + "/files/SKILL.md",
			Digest:      "sha256:" + hex.EncodeToString(sum[:]),
		})
	}

	payload, err := json.MarshalIndent(wellKnownAgentSkillsIndex{
		Schema: agentSkillsDiscoverySchema,
		Skills: entries,
	}, "", "  ")
	if err != nil {
		writeErr(w, err)
		return
	}
	payload = append(payload, '\n')
	etagSum := sha256.Sum256(payload)
	etag := fmt.Sprintf(`"%x"`, etagSum[:16])

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("Vary", "Authorization, X-API-Key, Cookie")
	w.Header().Set("ETag", etag)
	if etagMatches(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func etagMatches(headerVal, etag string) bool {
	for _, part := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" || cand == etag || strings.TrimPrefix(cand, "W/") == etag {
			return true
		}
	}
	return false
}

// mySkills lists the skills a principal may read, sorted by name.
func (g *Gateway) mySkills(p *access.Principal) []*skills.Skill {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []*skills.Skill
	for id, s := range g.skills {
		if g.Access.Entitled(p, "skill:"+id) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// findSkill resolves a plugin id or a SKILL.md name among the caller's skills.
func (g *Gateway) findSkill(p *access.Principal, name string) *skills.Skill {
	for _, s := range g.mySkills(p) {
		if s.ID == name || s.Name == name {
			return s
		}
	}
	return nil
}

var errNoSkill = errors.New("no such skill")

// withHeaderBilling snapshots billing and task attribution for capabilities
// that only recognize task markers from request headers.
func (g *Gateway) withHeaderBilling(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, err := g.withHeaderAttribution(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		next(w, r.WithContext(ctx))
	}
}

// Check the task after resolving an authorized skill and before reading any
// files. A paused download has one receipt, even if it would pull many skills.
func (g *Gateway) checkSkillPause(ctx context.Context, p *access.Principal, s *skills.Skill) (string, error) {
	pause, err := g.taskPause(ctx, p)
	if err != nil || pause == nil {
		return "", err
	}
	// Preserve entitlement errors without asking for a quota reservation.
	// A request already stopped by a pause cannot spend anything.
	call := &Call{
		RequestID: newID(), Principal: p, Client: recordedClient(ctx), Started: time.Now(),
		Capability: "skill:" + s.ID, microdollars: new(int64), priceSource: priceNoEgress,
	}
	bindRecordedRequestID(ctx, call.RequestID)
	err = g.checkCallEntitlement(ctx, call)
	if err == nil {
		err = pause
		call.sessionPaused = true
	}
	call.deny(err)
	if err := g.recordDurableCall(ctx, call); err != nil {
		return call.RequestID, errLedgerUnavailable
	}
	return call.RequestID, err
}

// readSkill meters one read of a skill file.
func (g *Gateway) readSkill(ctx context.Context, p *access.Principal, name, file string) ([]byte, *skills.Skill, string, error) {
	s := g.findSkill(p, name)
	if s == nil {
		return nil, nil, "", fmt.Errorf("%w: %s", errNoSkill, name)
	}
	ctx, err := withMCPBillingGroup(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	if id, err := g.checkSkillPause(ctx, p, s); err != nil {
		return nil, nil, id, err
	}
	call, err := g.begin(ctx, p, "skill:"+s.ID)
	if err != nil {
		return nil, nil, callID(call), err
	}
	if file == "" {
		file = "SKILL.md"
	}
	b, err := s.ReadFile(file)
	g.finish(ctx, call, g.plugin(s.ID), "", map[string]float64{"read": 1}, err)
	return b, s, call.RequestID, err
}

func (g *Gateway) handleSkills(w http.ResponseWriter, r *http.Request) {
	list := g.mySkills(principalFrom(r.Context()))
	if list == nil {
		list = []*skills.Skill{}
	}
	writeJSON(w, 200, map[string]any{"skills": list})
}

func (g *Gateway) handleSkill(w http.ResponseWriter, r *http.Request) {
	b, s, id, err := g.readSkill(r.Context(), principalFrom(r.Context()), r.PathValue("id"), "")
	if id != "" {
		w.Header().Set("X-Tollarch-Request-Id", id)
	}
	if err != nil {
		writeSkillErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"skill": s, "content": string(b)})
}

func (g *Gateway) handleSkillFile(w http.ResponseWriter, r *http.Request) {
	b, _, id, err := g.readSkill(r.Context(), principalFrom(r.Context()), r.PathValue("id"), r.PathValue("path"))
	if id != "" {
		w.Header().Set("X-Tollarch-Request-Id", id)
	}
	if err != nil {
		writeSkillErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(b)
}

func (g *Gateway) handleSkillsArchive(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	list := g.mySkills(p)
	// The first pull supplies the request ID for the whole archive.
	if len(list) > 0 {
		if id, err := g.checkSkillPause(r.Context(), p, list[0]); err != nil {
			if id != "" {
				w.Header().Set("X-Tollarch-Request-Id", id)
			}
			writeSkillErr(w, err)
			return
		}
	}
	b, err := skills.Archive(list)
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, s := range list {
		call, err := g.begin(r.Context(), p, "skill:"+s.ID)
		if call != nil && w.Header().Get("X-Tollarch-Request-Id") == "" {
			w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
		}
		if err == nil {
			g.finish(r.Context(), call, g.plugin(s.ID), "", map[string]float64{"pull": 1}, nil)
		}
	}
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="skills.tar.gz"`)
	w.Write(b)
}

// handlePullScript needs no key: the script itself reads TOLLARCH_API_KEY.
func (g *Gateway) handlePullScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Write([]byte(skills.PullScript(g.baseURL(r))))
}

func (g *Gateway) baseURL(r *http.Request) string {
	if g.Cfg.PublicURL != "" {
		return strings.TrimRight(g.Cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func writeSkillErr(w http.ResponseWriter, err error) {
	if errors.Is(err, errNoSkill) {
		writeJSON(w, 404, map[string]any{"error": map[string]string{"type": "not_found", "message": err.Error()}})
		return
	}
	writeErr(w, err)
}

// --- skills over MCP ---

func (g *Gateway) skillTools(p *access.Principal) []mcp.Tool {
	list := g.mySkills(p)
	if len(list) == 0 {
		return nil
	}
	var b strings.Builder
	for _, s := range list {
		fmt.Fprintf(&b, "\n- %s: %s", s.Name, s.Description)
	}
	return []mcp.Tool{{
		Name:        "get_skill",
		Description: "Read a company skill (instructions for a task). Call with a name to get its SKILL.md, add file to read a file it mentions. Skills you can use:" + b.String(),
		InputSchema: map[string]any{"type": "object", "required": []string{"name"}, "properties": map[string]any{
			"name": map[string]any{"type": "string"},
			"file": map[string]any{"type": "string", "description": "path inside the skill, default SKILL.md"},
		}},
		Annotations: map[string]any{"readOnlyHint": true},
	}}
}

func (g *Gateway) callGetSkill(ctx context.Context, p *access.Principal, args map[string]any) (mcp.Result, error) {
	name, _ := args["name"].(string)
	file, _ := args["file"].(string)
	b, s, id, err := g.readSkill(ctx, p, name, file)
	if errors.Is(err, errMCPBillingGroupUnavailable) {
		return mcp.Result{}, err
	}
	var pause *pausedSession
	if errors.As(err, &pause) || errors.Is(err, errLedgerUnavailable) {
		return mcpToolError(ctx, err, g.showProviders(), id), nil
	}
	if err != nil {
		return withMCPRequestID(mcp.TextResult(err.Error(), true), id), nil
	}
	text := string(b)
	if file == "" || file == "SKILL.md" {
		text += "\n\n---\nFiles in this skill: " + strings.Join(s.Files, ", ")
	}
	return mcp.TextResult(text, false), nil
}

// --- tool fingerprint pinning ---

// fingerprint covers what the model reads: name, description and input schema.
func fingerprint(t mcp.Tool) string {
	b, _ := json.Marshal(struct {
		N string         `json:"n"`
		D string         `json:"d"`
		S map[string]any `json:"s"`
	}{t.Name, t.Description, t.InputSchema})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func pinKey(plugin, tool string) string { return plugin + "/" + tool }

// handleApproveDrift accepts the version that the administrator has read. The
// server can have changed the tool again since then.
func (g *Gateway) handleApproveDrift(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pending string `json:"pending"`
	}
	if err := decode(r, &body); err != nil || body.Pending == "" {
		writeErr(w, badRequestHint("Send the pending value of the version that you have read, from GET /admin/api/drift."))
		return
	}
	key := pinKey(r.PathValue("plugin"), r.PathValue("tool"))
	actor := g.auditActor(w, r)
	err := g.Access.ApprovePin(r.Context(), key, body.Pending, access.AuditEvent{
		RequestID:     actor.requestID,
		Actor:         actor.actor,
		AuthMethod:    actor.authMethod,
		Action:        "tool.approve",
		TargetKind:    "tool",
		TargetID:      key,
		TargetName:    key,
		ChangedFields: []string{"status"},
		Changes:       []access.AuditChange{{Field: "status", From: "pending", To: "approved"}},
		Summary:       "accepted the changed version of tool " + key,
	})
	if errors.Is(err, access.ErrNotFound) {
		writeJSON(w, 404, map[string]any{"error": map[string]string{"type": "not_found", "message": "no pending change for " + key}})
		return
	}
	if errors.Is(err, access.ErrPinChanged) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"type": "conflict", "message": key + " changed again. Read the new version before you accept it."}})
		return
	}
	if err != nil {
		writeAccessStoreError(w, err)
		return
	}
	g.toolCache.Range(func(k, _ any) bool { g.toolCache.Delete(k); return true })
	writeJSON(w, 200, map[string]any{"approved": key})
}
