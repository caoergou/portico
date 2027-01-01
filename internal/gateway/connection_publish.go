package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/provider"
)

// publishProbeConcurrency bounds parallel paid probes during one batch publish.
const publishProbeConcurrency = 4

// modelSelection is one upstream model the operator chose to publish, with an
// optional protocol filter (the console's protocol chips).
type modelSelection struct {
	UpstreamModel string `json:"upstream_model"`
	BaseModel     string `json:"base_model,omitempty"`
	// PublicModel adds the account as a supplier of that model instead of
	// publishing under the name derived from the provider model.
	PublicModel string   `json:"public_model,omitempty"`
	Protocols   []string `json:"protocols,omitempty"`
}

func (s modelSelection) publicName() string {
	if s.PublicModel != "" {
		return s.PublicModel
	}
	return publicModelForUpstream(s.UpstreamModel)
}

// covers reports whether an existing route belongs to the selection. Without a
// name, every route of the provider model does, renamed ones included.
func (s modelSelection) covers(d Deployment) bool {
	return d.archivedAt == nil && d.UpstreamModel == s.UpstreamModel && (s.PublicModel == "" || d.PublicModel == s.PublicModel)
}

// key separates one provider model added under several names.
func (s modelSelection) key() string { return s.UpstreamModel + "\x00" + s.PublicModel }

// publishDeploymentResult.Status is one of:
//   - enabled: enabled after its probe passed, either created by this publish or an
//     existing disabled route that had never been enabled before
//   - reenabled: existed disabled, had been enabled before, was selected, and was
//     enabled after its probe passed
//   - existing: was already enabled before this publish and left as is
//   - staged: created disabled because the request turned probing off
//   - disabled: exists and stays disabled (probing off, or a protocol not selected)
//   - probe_failed: created or selected for re-enabling, but its probe failed
type publishDeploymentResult struct {
	ID          string            `json:"id"`
	Protocol    string            `json:"protocol"`
	PublicModel string            `json:"public_model"`
	Status      string            `json:"status"`
	Revision    uint64            `json:"revision"`
	RequestID   string            `json:"request_id,omitempty"`
	HTTPStatus  int               `json:"http_status,omitempty"`
	Error       map[string]string `json:"error,omitempty"`
}

type publishModelResult struct {
	UpstreamModel string                    `json:"upstream_model"`
	PublicModel   string                    `json:"public_model"`
	Deployments   []publishDeploymentResult `json:"deployments"`
	Groups        []string                  `json:"groups"`
	GroupsStatus  string                    `json:"groups_status"`
	GroupsError   string                    `json:"groups_error,omitempty"`
}

// publicModelForUpstream derives the public name from the upstream ID with the
// same rule the preset suggestions use: bare IDs stay, slashes become colons,
// and anything else is sanitized into a bounded identifier.
func publicModelForUpstream(upstream string) string {
	if channelModel.MatchString(upstream) {
		return upstream
	}
	named := strings.ReplaceAll(upstream, "/", ":")
	var b strings.Builder
	for _, r := range named {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == ':' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	named = strings.TrimLeft(b.String(), "-._:")
	if named != "" && len(named) <= 128 && channelModel.MatchString(named) {
		return named
	}
	if len(named) > 119 {
		named = named[:119]
	}
	if named == "" {
		named = "model"
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(upstream))
	return named + "-" + strconv.FormatUint(uint64(h.Sum32()), 36)
}

// connectionProtocolBases maps every native protocol of the supplier to the
// origin-relative base path it needs on this connection. Only protocols whose
// endpoint stays on the connection's credential origin are offered; workspace
// templates are bound to the connection's own workspace host and region.
func connectionProtocolBases(conn Connection) map[string]string {
	out := map[string]string{}
	pid := derefStr(conn.ProviderID)
	endpoints := provider.ProtocolEndpointsForBase(pid, conn.BaseURL)
	if endpoints == nil {
		out["openai-chat"] = ""
		return out
	}
	connURL, err := url.Parse(conn.BaseURL)
	if err != nil {
		return out
	}
	connHost := strings.ToLower(connURL.Hostname())
	connLabel, connSuffix, _ := strings.Cut(connHost, ".")
	connPath := strings.TrimRight(connURL.Path, "/")
	for protocol, template := range endpoints {
		base := template
		if strings.Contains(template, "{workspace}") {
			tplURL, err := url.Parse(strings.ReplaceAll(template, "{workspace}", "ws"))
			if err != nil {
				continue
			}
			tplSuffix := strings.TrimPrefix(strings.ToLower(tplURL.Hostname()), "ws.")
			// One supplier can serve the same workspace paths from several regions.
			sameSupplier := tplSuffix == connSuffix ||
				provider.IsOfficialHost(pid, "https://"+connHost) && provider.IsOfficialHost(pid, "https://ws."+tplSuffix)
			if !sameSupplier || connLabel == "" {
				continue
			}
			base = "https://" + connHost + tplURL.Path
		}
		if !sameEndpointOrigin(conn.BaseURL, base) {
			continue
		}
		basePath := ""
		if u, err := url.Parse(base); err == nil {
			basePath = strings.TrimRight(u.Path, "/")
			if basePath == connPath {
				basePath = ""
			}
		}
		out[protocol] = basePath
	}
	return out
}

// formatsInUse returns the formats and paths that the models of a connection
// already use. Formats turned off count only when no other is on.
func formatsInUse(conn Connection) map[string]string {
	out := map[string]string{}
	for _, enabled := range []bool{true, false} {
		for _, d := range conn.Deployments {
			if _, known := out[d.Protocol]; !known && d.archivedAt == nil && d.Enabled == enabled {
				out[d.Protocol] = d.BasePath
			}
		}
		if len(out) > 0 {
			break
		}
	}
	return out
}

func deploymentClientLabel(protocol string) string {
	switch protocol {
	case "openai-responses":
		return "Codex"
	case "anthropic":
		return "Claude Code"
	case "gemini":
		return "Gemini"
	default:
		return "API"
	}
}

// expandNativeDeployments builds the missing disabled deployments for the
// selected models, one per native protocol the supplier supports on this
// connection. Existing deployments are never rewritten.
func (g *Gateway) expandNativeDeployments(conn Connection, selections []modelSelection) ([]Deployment, error) {
	bases := connectionProtocolBases(conn)
	liveCards := make(map[string]upstreamModelEntry)
	if conn.SyncState != nil {
		for _, entry := range conn.SyncState.Upstream {
			liveCards[entry.ID] = entry
		}
	}
	protocols := make([]string, 0, len(bases))
	for protocol := range bases {
		protocols = append(protocols, protocol)
	}
	// A custom provider has no known endpoints, so its other models are the guide.
	if used := formatsInUse(conn); len(used) > 0 && provider.ProtocolEndpointsForBase(derefStr(conn.ProviderID), conn.BaseURL) == nil {
		protocols = slices.Collect(maps.Keys(used))
		maps.Copy(bases, used)
	}
	slices.Sort(protocols)
	created := make([]Deployment, 0)
	seen := make(map[string]bool)
	for _, sel := range selections {
		upstream := sel.UpstreamModel
		if seen[sel.key()] {
			continue
		}
		seen[sel.key()] = true
		wanted := protocols
		if len(sel.Protocols) > 0 {
			wanted = slices.Clone(sel.Protocols)
			slices.Sort(wanted)
		}
		lookupModel := upstream
		if sel.BaseModel != "" {
			lookupModel = sel.BaseModel
		}
		card := g.enrichProviderModelCard(derefStr(conn.ProviderID), conn.BaseURL, lookupModel)
		if sel.BaseModel == "" {
			if entry, ok := liveCards[upstream]; ok {
				card = entry.providerModelCard
			}
		}
		displayName := card.Name
		if displayName == "" {
			displayName = upstream
		}
		for _, protocol := range wanted {
			basePath, supported := bases[protocol]
			if !supported {
				return nil, badRequestHint("The supplier does not support that protocol on this connection endpoint.")
			}
			if slices.ContainsFunc(slices.Concat(conn.Deployments, created), func(d Deployment) bool { return d.Protocol == protocol && sel.covers(d) }) {
				continue
			}
			name := displayName + " · " + deploymentClientLabel(protocol)
			if runes := []rune(name); len(runes) > 120 {
				name = string(runes[:120])
			}
			d := Deployment{
				ID: newID(), Name: name, Protocol: protocol,
				PublicModel: sel.publicName(), UpstreamModel: upstream, BaseModel: sel.BaseModel,
				BasePath: basePath, Enabled: false, Priority: g.newRoutePriority(conn, sel),
				OfficialPrice: conn.supplierOfficialPrice(sel.publicName(), upstream),
			}
			if card.Modalities != nil {
				d.InputModalities = newModelInputs(card.Modalities.Input)
			}
			created = append(created, d)
		}
	}
	return created, nil
}

// newRoutePriority places a new supplier of an existing model after the others
// and a new format of a supplier beside its other formats.
func (g *Gateway) newRoutePriority(conn Connection, sel modelSelection) int32 {
	if sel.PublicModel == "" {
		return 0
	}
	if i := slices.IndexFunc(conn.Deployments, sel.covers); i >= 0 {
		return conn.Deployments[i].Priority
	}
	last, found := int32(0), false
	for _, row := range g.channels.rows {
		if row.PublicModel == sel.PublicModel && (!found || row.Priority < last) {
			last, found = row.Priority, true
		}
	}
	if !found {
		return 0
	}
	return max(last, math.MinInt32+1) - 1
}

func parsePublishSelections(rawModels []json.RawMessage) ([]modelSelection, error) {
	if len(rawModels) == 0 {
		return nil, badRequestHint("Select at least one model to publish.")
	}
	if len(rawModels) > 200 {
		return nil, badRequestHint("Publish at most 200 models at once.")
	}
	selections := make([]modelSelection, 0, len(rawModels))
	for _, raw := range rawModels {
		var asString string
		if err := json.Unmarshal(raw, &asString); err == nil {
			selections = append(selections, modelSelection{UpstreamModel: strings.TrimSpace(asString)})
			continue
		}
		var sel modelSelection
		if err := json.Unmarshal(raw, &sel); err != nil {
			return nil, badRequestHint("Each model must be an upstream ID or an object with upstream_model.")
		}
		sel.UpstreamModel = strings.TrimSpace(sel.UpstreamModel)
		sel.BaseModel = strings.TrimSpace(sel.BaseModel)
		selections = append(selections, sel)
	}
	for _, sel := range selections {
		if sel.UpstreamModel == "" || len(sel.UpstreamModel) > 256 ||
			strings.ContainsFunc(sel.UpstreamModel, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return nil, badRequestHint("Each upstream model must be a non-empty identifier of at most 256 bytes.")
		}
		if sel.PublicModel != "" && !channelModel.MatchString(sel.PublicModel) {
			return nil, badRequestHint("Use a model name of at most 128 letters, digits, dots, dashes, underscores or colons.")
		}
		if len(sel.BaseModel) > 256 || strings.ContainsFunc(sel.BaseModel, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return nil, badRequestHint("Each base_model must be an identifier of at most 256 bytes without whitespace.")
		}
		for _, protocol := range sel.Protocols {
			if !supportsChannelProtocol(protocol) {
				return nil, badRequestHint("Unknown protocol in the model selection.")
			}
		}
	}
	return selections, nil
}

// stagePublish creates the missing deployments as disabled routes in one
// revisioned, audited configuration write.
func (g *Gateway) stagePublish(connID string, revision uint64, selections []modelSelection, actor auditActorContext) (Connection, []string, map[string]bool, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	idx := connectionIndex(g.channels.connections, connID)
	if idx < 0 {
		return Connection{}, nil, nil, channelNotFound
	}
	previous := g.channels.connections[idx]
	if revision != 0 && previous.Revision != revision {
		return Connection{}, nil, nil, fmt.Errorf("%w: connection revision changed, reload before publishing", channelConflict)
	}
	preExisting := make(map[string]bool, len(g.channels.rows))
	for _, row := range g.channels.rows {
		preExisting[row.PublicModel] = true
	}
	created, err := g.expandNativeDeployments(previous, selections)
	if err != nil {
		return Connection{}, nil, nil, err
	}
	if len(created) == 0 {
		return previous.clone(), nil, preExisting, nil
	}
	c := previous.clone()
	c.Deployments = append(slices.Clone(c.Deployments), created...)
	if err := g.prepareDeployments(&c, previous); err != nil {
		return Connection{}, nil, nil, err
	}
	if c.Revision, err = nextRevision(previous.Revision); err != nil {
		return Connection{}, nil, nil, err
	}
	conns := slices.Clone(g.channels.connections)
	conns[idx] = c
	ids := make([]string, 0, len(created))
	modelNames := make([]string, 0, len(created))
	for _, d := range created {
		ids = append(ids, d.ID)
		if name := access.CleanCapabilityLabel(d.PublicModel); name != "" && !slices.Contains(modelNames, name) {
			modelNames = append(modelNames, name)
		}
	}
	var changes []access.AuditChange
	if len(modelNames) > 0 {
		changes = []access.AuditChange{{Field: "models_added", To: strings.Join(modelNames, ", ")}}
	}
	ev := access.AuditEvent{
		RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod,
		Action: "connection.publish", TargetKind: "connection", TargetID: c.ID, TargetName: c.Name,
		ChangedFields: []string{"deployments"},
		Changes:       changes,
		Summary:       fmt.Sprintf("connection.publish %s staged %d deployment(s) (rev=%d)", c.ID, len(created), c.Revision),
		CreatedAt:     g.clockUTC(),
	}
	if err := g.commitRoutingWithAudit(conns, g.channels.proxies, &ev); err != nil {
		return Connection{}, nil, nil, err
	}
	return c.clone(), ids, preExisting, nil
}

// enablePublishDeployments enables the deployments whose probes passed, in one
// revisioned, audited write. Failed probes stay disabled.
func (g *Gateway) enablePublishDeployments(connID string, revision uint64, ids []string, actor auditActorContext) (Connection, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	idx := connectionIndex(g.channels.connections, connID)
	if idx < 0 {
		return Connection{}, channelNotFound
	}
	previous := g.channels.connections[idx]
	if previous.Revision != revision {
		return Connection{}, fmt.Errorf("%w: connection revision changed, reload before publishing", channelConflict)
	}
	if len(ids) == 0 {
		return previous.clone(), nil
	}
	passed := make(map[string]bool, len(ids))
	for _, id := range ids {
		passed[id] = true
	}
	c := previous.clone()
	enabled := 0
	enabledUpstream := make(map[string]bool, len(ids))
	enabledModels := make([]string, 0, len(ids))
	for i := range c.Deployments {
		d := &c.Deployments[i]
		if !passed[d.ID] || d.Enabled {
			continue
		}
		d.Enabled, d.EverEnabled, d.DisabledAt = true, true, nil
		enabledUpstream[d.UpstreamModel] = true
		if name := access.CleanCapabilityLabel(d.PublicModel); name != "" && !slices.Contains(enabledModels, name) {
			enabledModels = append(enabledModels, name)
		}
		var err error
		if d.Revision, err = nextRevision(d.Revision); err != nil {
			return Connection{}, err
		}
		row, err := c.channel(*d)
		if err != nil {
			return Connection{}, err
		}
		proxy := g.channels.proxies[row.Proxy]
		row.proxyURL, row.proxyLabel = proxy.url, proxy.Name
		if err := g.validateChannelWrite(row); err != nil {
			return Connection{}, err
		}
		enabled++
	}
	syncChanged := false
	if c.SyncState != nil {
		for i := range c.SyncState.Upstream {
			entry := &c.SyncState.Upstream[i]
			if entry.Status == "new" && enabledUpstream[entry.ID] {
				entry.Status = "configured"
				syncChanged = true
			}
		}
	}
	var err error
	if c.Revision, err = nextRevision(previous.Revision); err != nil {
		return Connection{}, err
	}
	conns := slices.Clone(g.channels.connections)
	conns[idx] = c
	changedFields := []string{"deployments"}
	if syncChanged {
		changedFields = append(changedFields, "sync_state")
	}
	var changes []access.AuditChange
	if len(enabledModels) > 0 {
		changes = []access.AuditChange{{Field: "models_added", To: strings.Join(enabledModels, ", ")}}
	}
	ev := access.AuditEvent{
		RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod,
		Action: "connection.publish", TargetKind: "connection", TargetID: c.ID, TargetName: c.Name,
		ChangedFields: changedFields,
		Changes:       changes,
		Summary:       fmt.Sprintf("connection.publish %s enabled %d deployment(s) (rev=%d)", c.ID, enabled, c.Revision),
		CreatedAt:     g.clockUTC(),
	}
	if err := g.commitRoutingWithAudit(conns, g.channels.proxies, &ev); err != nil {
		return Connection{}, err
	}
	return c.clone(), nil
}

type publishProbeOutcome struct {
	RequestID string
	Passed    bool
	Status    int
	// HTTPStatus is the provider's own status; 0 when it did not answer.
	HTTPStatus int
	Error      map[string]string
}

// probePublishDeployments runs bounded inference probes in parallel (at most
// publishProbeConcurrency at once), each with its own request ID and ledger
// record. No channel lock is held while probes do I/O.
func (g *Gateway) probePublishDeployments(ctx context.Context, w http.ResponseWriter, conn Connection, ids []string) map[string]publishProbeOutcome {
	type target struct {
		id      string
		channel Channel
	}
	targets := make([]target, 0, len(ids))
	g.channels.mu.RLock()
	for _, id := range ids {
		for _, d := range conn.Deployments {
			if d.ID != id {
				continue
			}
			row, err := conn.channel(d)
			if err != nil {
				continue
			}
			proxy := g.channels.proxies[row.Proxy]
			row.proxyURL, row.proxyLabel = proxy.url, proxy.Name
			targets = append(targets, target{id: id, channel: row})
		}
	}
	g.channels.mu.RUnlock()

	outcomes := make(map[string]publishProbeOutcome, len(targets))
	var mu sync.Mutex
	sem := make(chan struct{}, publishProbeConcurrency)
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Add(1)
		go func(t target) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			pctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			call := newProbeCall(pctx, t.channel)
			outcome := publishProbeOutcome{RequestID: call.RequestID}
			if err := provider.CheckCredentialOrigin(t.channel.CredentialEnv, t.channel.BaseURL); err != nil {
				outcome.Status, outcome.Error = http.StatusBadRequest, map[string]string{"type": "invalid_request", "message": "Use an endpoint that matches the configured credential."}
			} else if err := t.channel.checkProxy(); err != nil {
				outcome.Status, outcome.Error = http.StatusBadRequest, map[string]string{"type": "invalid_request", "message": "Select a proxy that is ready to use."}
			} else if !t.channel.configured() {
				outcome.Status, outcome.Error = http.StatusBadRequest, map[string]string{"type": "invalid_request", "message": "Configure the provider credential before testing."}
			} else if err := g.Bus.Serial(pctx, hooks.QuotaReserve, call); err != nil {
				call.Status, call.Err = "denied", err.Error()
				g.Bus.Emit(pctx, hooks.MeterRecord, call)
				status, code := errStatus(w.Header(), err)
				outcome.Status, outcome.Error = status, map[string]string{"type": code, "message": "The probe was refused before it reached the provider."}
			} else {
				result, code, err := g.runProbe(pctx, t.channel, call, false)
				outcome.Status, outcome.Passed = code, code == http.StatusOK
				if err != nil {
					status, typ := errStatus(nil, err)
					outcome.Status, outcome.Error = status, map[string]string{"type": typ, "message": "The probe was refused before it reached the provider."}
				}
				outcome.HTTPStatus, _ = result["http_status"].(int)
				if failure, ok := result["error"].(map[string]string); ok {
					outcome.Error = failure
				}
			}
			mu.Lock()
			outcomes[t.id] = outcome
			mu.Unlock()
		}(t)
	}
	wg.Wait()
	return outcomes
}

func (g *Gateway) handleConnectionPublish(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		writeSyncError(w, http.StatusUnsupportedMediaType, "invalid_request", "Send the publish request as application/json.")
		return
	}
	var body struct {
		Models   []json.RawMessage `json:"models"`
		Probe    *bool             `json:"probe"`
		Groups   json.RawMessage   `json:"groups"`
		Revision *uint64           `json:"revision"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<20), &body); err != nil {
		writeSyncError(w, http.StatusBadRequest, "invalid_request", "Invalid publish JSON or unknown field.")
		return
	}
	if body.Revision == nil {
		writeSyncError(w, http.StatusBadRequest, "invalid_request", "Include the connection revision when publishing models.")
		return
	}
	selections, err := parsePublishSelections(body.Models)
	if err != nil {
		writeErr(w, err)
		return
	}
	probe := body.Probe == nil || *body.Probe
	groups, inherit, err := parsePublishGroups(body.Groups)
	if err != nil {
		writeErr(w, err)
		return
	}
	conn, ok := g.findConnection(r.PathValue("id"))
	if !ok {
		writeSyncError(w, http.StatusNotFound, "not_found", "The selected connection was not found.")
		return
	}
	if *body.Revision != conn.Revision {
		writeSyncError(w, http.StatusConflict, "conflict", "Connection revision changed; reload before publishing.")
		return
	}
	if !inherit {
		if err := g.validateConnectionGroups(groups); err != nil {
			writeErr(w, err)
			return
		}
	}
	if probe && g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	actor := g.auditActor(w, r)
	staged, createdIDs, preExisting, err := g.stagePublish(conn.ID, conn.Revision, selections, actor)
	if err != nil {
		writePublishError(w, err)
		return
	}
	// A selected deployment that already exists but is disabled is probed and
	// enabled like a new one; otherwise publishing it would silently do nothing.
	reenable := disabledSelectedDeployments(staged, selections, createdIDs)
	targets := append(slices.Clone(createdIDs), reenable...)
	previouslyEnabled := make(map[string]bool, len(staged.Deployments))
	for _, d := range staged.Deployments {
		if d.EverEnabled {
			previouslyEnabled[d.ID] = true
		}
	}
	outcomes := map[string]publishProbeOutcome{}
	if probe && len(targets) > 0 {
		outcomes = g.probePublishDeployments(r.Context(), w, staged, targets)
	}
	passed := make([]string, 0, len(targets))
	for _, id := range targets {
		if outcomes[id].Passed {
			passed = append(passed, id)
		}
	}
	final := staged
	if probe && len(passed) > 0 {
		final, err = g.enablePublishDeployments(staged.ID, staged.Revision, passed, actor)
		if err != nil {
			writePublishError(w, err)
			return
		}
	}
	if inherit {
		groups = final.DefaultGroups
	}
	results := g.publishResults(final, selections, createdIDs, reenable, outcomes, preExisting, probe, previouslyEnabled)
	if probe {
		g.applyPublishGroups(final, results, preExisting, groups, actor)
	} else {
		for i := range results {
			if !preExisting[results[i].PublicModel] {
				results[i].GroupsStatus = "skipped"
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"connection": g.viewForConnection(final),
		"probe":      probe,
		"results":    results,
	})
}

func parsePublishGroups(raw json.RawMessage) (groups []string, inherit bool, err error) {
	if len(raw) == 0 {
		return nil, true, nil
	}
	var asString string
	if json.Unmarshal(raw, &asString) == nil {
		if asString != "inherit" {
			return nil, false, badRequestHint("Groups must be \"inherit\" or a list of group names.")
		}
		return nil, true, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, false, badRequestHint("Groups must be \"inherit\" or a list of group names.")
	}
	return normalizeConnectionGroups(list), false, nil
}

// disabledSelectedDeployments lists the existing disabled deployments that the
// selections ask to publish: same upstream model and, when the selection names
// protocols, one of them.
func disabledSelectedDeployments(conn Connection, selections []modelSelection, createdIDs []string) []string {
	var out []string
	for _, d := range conn.Deployments {
		if d.Enabled || d.archivedAt != nil || slices.Contains(createdIDs, d.ID) || slices.Contains(out, d.ID) {
			continue
		}
		for _, sel := range selections {
			if sel.covers(d) && (len(sel.Protocols) == 0 || slices.Contains(sel.Protocols, d.Protocol)) {
				out = append(out, d.ID)
				break
			}
		}
	}
	return out
}

func (g *Gateway) publishResults(conn Connection, selections []modelSelection, createdIDs, reenable []string, outcomes map[string]publishProbeOutcome, preExisting map[string]bool, probe bool, previouslyEnabled map[string]bool) []publishModelResult {
	created := make(map[string]bool, len(createdIDs))
	for _, id := range createdIDs {
		created[id] = true
	}
	reenabling := make(map[string]bool, len(reenable))
	for _, id := range reenable {
		reenabling[id] = true
	}
	results := make([]publishModelResult, 0, len(selections))
	seen := make(map[string]bool)
	for _, sel := range selections {
		if seen[sel.key()] {
			continue
		}
		seen[sel.key()] = true
		result := publishModelResult{
			UpstreamModel: sel.UpstreamModel,
			PublicModel:   sel.publicName(),
			Deployments:   []publishDeploymentResult{},
			Groups:        []string{},
			GroupsStatus:  "unchanged",
		}
		for _, d := range conn.Deployments {
			if !sel.covers(d) {
				continue
			}
			entry := publishDeploymentResult{ID: d.ID, Protocol: d.Protocol, PublicModel: d.PublicModel, Revision: d.Revision}
			switch {
			case created[d.ID] && !probe:
				entry.Status = "staged"
			case (created[d.ID] || reenabling[d.ID]) && probe && outcomes[d.ID].Passed && d.Enabled:
				entry.Status = "enabled"
				if reenabling[d.ID] && previouslyEnabled[d.ID] {
					entry.Status = "reenabled"
				}
				entry.RequestID = outcomes[d.ID].RequestID
			case (created[d.ID] || reenabling[d.ID]) && probe:
				entry.Status = "probe_failed"
				entry.RequestID = outcomes[d.ID].RequestID
				entry.HTTPStatus = outcomes[d.ID].HTTPStatus
				entry.Error = outcomes[d.ID].Error
			case d.Enabled:
				entry.Status = "existing"
			default:
				entry.Status = "disabled"
			}
			result.Deployments = append(result.Deployments, entry)
		}
		if preExisting[result.PublicModel] {
			result.GroupsStatus = "unchanged"
			if g.Access != nil {
				result.Groups = g.Access.ModelGroups("model:managed/" + result.PublicModel).Groups
			}
		}
		results = append(results, result)
	}
	return results
}

// applyPublishGroups grants the new public names to the account's default
// groups (or the explicit selection). Existing public names keep their
// grants untouched. Each grant write carries its own revision and audit.
func (g *Gateway) applyPublishGroups(conn Connection, results []publishModelResult, preExisting map[string]bool, groups []string, actor auditActorContext) {
	for i := range results {
		result := &results[i]
		if preExisting[result.PublicModel] {
			continue
		}
		published := false
		for _, d := range result.Deployments {
			if d.Status == "enabled" {
				published = true
				break
			}
		}
		if !published || len(groups) == 0 {
			result.GroupsStatus = "skipped"
			continue
		}
		if g.Access == nil {
			result.GroupsStatus = "skipped"
			continue
		}
		capability := "model:managed/" + result.PublicModel
		revision := g.Access.ModelGroups(capability).Revision
		selection := &modelGroupSelection{Groups: slices.Clone(groups), Revision: &revision}
		event := access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod, CreatedAt: g.clockUTC()}
		policy, err := g.modelGroupPolicy(result.PublicModel, selection, event)
		if err != nil {
			result.GroupsStatus = "failed"
			result.GroupsError = "Could not save group permissions; reload and try again."
			continue
		}
		result.Groups = policy.Groups
		result.GroupsStatus = "applied"
	}
}

func writePublishError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, channelConflict):
		writeSyncError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, channelNotFound):
		writeSyncError(w, http.StatusNotFound, "not_found", "The selected connection was not found.")
	case errors.Is(err, errBadRequest), errors.Is(err, access.ErrNotEntitled):
		writeErr(w, err)
	default:
		writeErr(w, err)
	}
}
