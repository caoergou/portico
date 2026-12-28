package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/manifest"
	"github.com/caoergou/portico/internal/model"
	"github.com/caoergou/portico/internal/provider"
)

// connectionSyncInterval is the daily background directory refresh cadence.
const connectionSyncInterval = 24 * time.Hour

var errCatalogAddressBlocked = errors.New("the outbound security policy blocked the provider address")

// connectionSyncDiff is the summary returned to the console after one refresh.
type connectionSyncDiff struct {
	Unchecked       bool     `json:"unchecked,omitempty"`
	Added           []string `json:"added"`
	Retired         []string `json:"retired"`
	UpstreamCount   int      `json:"upstream_count"`
	NewCount        int      `json:"new_count"`
	ConfiguredCount int      `json:"configured_count"`
	RetiredCount    int      `json:"retired_count"`
	Truncated       bool     `json:"truncated"`
}

// connectionCatalogTarget resolves the catalog origin and base override for a
// stored connection, mirroring the provider-models safety pipeline: workspace
// templates are substituted from the connection's own workspace host, regional
// endpoints and custom relays derive from the connection base, and the
// credential origin must match the resolved target.
func connectionCatalogTarget(conn Connection, providerID string) (targetOrigin, baseOverride string, err error) {
	vendor, hasVendor := provider.Lookup(providerID)
	baseOverride = provider.CatalogOverrideForConnection(providerID, conn.BaseURL)
	targetOrigin = conn.BaseURL
	if hasVendor {
		targetOrigin = vendor.CatalogURL
		if baseOverride != "" {
			targetOrigin = provider.CatalogURLForConnection(providerID, conn.BaseURL)
			if targetOrigin == "" {
				return "", "", badRequestHint("The stored connection endpoint has no supported model catalog.")
			}
		}
	}
	if targetOrigin != "" && !sameCatalogOrigin(providerID, conn.BaseURL, targetOrigin) {
		return "", "", badRequestHint("Stored credential origin does not match the target provider endpoint.")
	}
	return targetOrigin, baseOverride, nil
}

func connectionCatalogCredential(conn Connection, targetOrigin string) (string, error) {
	sec, err := conn.resolveSealedSecret()
	if err != nil {
		return "", badRequestHint("Could not open the stored connection credential.")
	}
	if sec != "" {
		return sec, nil
	}
	if conn.CredentialEnv != "" && provider.CheckCredentialOrigin(conn.CredentialEnv, targetOrigin) == nil {
		return os.Getenv(conn.CredentialEnv), nil
	}
	return "", nil
}

// fetchConnectionModels reads the account's live directory through the shared
// egress choke point. It never probes inference and never writes configuration.
func (g *Gateway) fetchConnectionModels(ctx context.Context, conn Connection) (provider.ModelList, string, error) {
	// A model-call preset grants no directory access.
	if !g.permitsCatalog(conn.ID, conn.subscriptionPlan()) {
		return provider.ModelList{}, "", access.ErrNotEntitled
	}
	providerID := derefStr(conn.ProviderID)
	targetOrigin, baseOverride, err := connectionCatalogTarget(conn, providerID)
	if err != nil {
		return provider.ModelList{}, "", err
	}
	credential, err := connectionCatalogCredential(conn, targetOrigin)
	if err != nil {
		return provider.ModelList{}, "", err
	}
	proxyURL := g.proxyURL(conn.Proxy)
	if proxyURL == nil && model.CheckProxyProfile(conn.Proxy) != nil {
		return provider.ModelList{}, "", badRequestHint("Select an available gateway connection profile.")
	}
	var blocked error
	list, err := provider.ListModelsWithCredential(ctx, providerID, conn.Proxy, credential, baseOverride, func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
		m.ProxyURL = proxyURL
		res, err := model.DoChannelRequest(m, req)
		if blocked = nil; errors.Is(err, model.ErrBlockedAddress) {
			blocked = err
		}
		return res, err
	})
	if err != nil {
		if blocked != nil {
			return provider.ModelList{}, baseOverride, fmt.Errorf("%w: %w", errCatalogAddressBlocked, blocked)
		}
		return provider.ModelList{}, baseOverride, err
	}
	return list, baseOverride, nil
}

// diffUpstreamDirectory compares the fresh upstream list with the configured
// deployments and the previous snapshot. A missing model may be hidden by permissions; nothing is disabled, deleted or re-granted here.
func (g *Gateway) diffUpstreamDirectory(conn Connection, list provider.ModelList, baseOverride string, now time.Time) (*connectionSyncState, *connectionSyncDiff) {
	providerID := derefStr(conn.ProviderID)
	configured := make(map[string]bool, len(conn.Deployments))
	for _, d := range conn.Deployments {
		if d.archivedAt == nil {
			configured[d.UpstreamModel] = true
		}
	}
	previous := make(map[string]upstreamModelEntry)
	address := provider.CatalogURLForConnection(providerID, conn.BaseURL)
	if conn.SyncState != nil && conn.SyncState.ListAddress == address {
		for _, entry := range conn.SyncState.Upstream {
			previous[entry.ID] = entry
		}
	}
	state := &connectionSyncState{LastSyncedAt: &now, Upstream: []upstreamModelEntry{},
		ListAddress: address, OnPlan: conn.onPlan()}
	diff := &connectionSyncDiff{Added: []string{}, Retired: []string{}}
	seen := make(map[string]bool, len(list.Models))
	for _, id := range list.Models {
		seen[id] = true
		card := g.enrichProviderModelCard(providerID, baseOverride, id)
		if live, ok := list.Cards[id]; ok {
			card = mergeLiveModelCard(card, live)
		}
		entry := upstreamModelEntry{providerModelCard: card}
		if entry.OfflineAt != "" {
			entry.DateSource = "catalog"
			if list.Cards[id].OfflineAt != "" {
				entry.DateSource = "list"
			}
			if _, err := time.Parse(time.DateOnly, entry.OfflineAt); err != nil {
				if _, err = time.Parse(time.RFC3339, entry.OfflineAt); err != nil {
					entry.OfflineAt = ""
				}
			}
		}
		if old := previous[id]; entry.OfflineAt == "" && old.OfflineAt != "" {
			entry.OfflineAt, entry.SuccessorModel, entry.DateSource = old.OfflineAt, old.SuccessorModel, old.DateSource
			entry.Retired = entry.Retired || old.Retired
		}
		entry.GatewaySupported = g.supportsModel(entry.providerModelCard)
		status := "new"
		if configured[id] {
			status = "configured"
		}
		if entry.Retired {
			status = "retired"
		}
		switch status {
		case "new":
			diff.NewCount++
			diff.Added = append(diff.Added, id)
		case "configured":
			diff.ConfiguredCount++
		case "retired":
			diff.RetiredCount++
			diff.Retired = append(diff.Retired, id)
		}
		entry.Status = status
		switch live := list.Cards[id]; {
		case live.Price != nil:
			entry.ListPrice, entry.ListPriceAt = live.Price, &now
		case !live.PriceStated:
			// The list says nothing now, so the last price it stated stays.
			entry.ListPrice, entry.ListPriceAt = previous[id].ListPrice, previous[id].ListPriceAt
		}
		state.Upstream = append(state.Upstream, entry)
	}
	unchecked := make([]string, 0)
	for id := range configured {
		if !seen[id] {
			unchecked = append(unchecked, id)
		}
	}
	for id := range previous {
		if !seen[id] && !configured[id] {
			unchecked = append(unchecked, id)
		}
	}
	slices.Sort(unchecked)
	for _, id := range unchecked {
		entry := previous[id]
		card := entry.providerModelCard
		// Older snapshots treated absence alone as retirement.
		if !list.Truncated && card.OfflineAt == "" {
			card.Retired = false
		}
		if card.ID == "" {
			card = g.enrichProviderModelCard(providerID, baseOverride, id)
		}
		card.GatewaySupported = g.supportsModel(card)
		entry.Status, entry.providerModelCard = "unchecked", card
		state.Upstream = append(state.Upstream, entry)
	}
	slices.SortFunc(state.Upstream, func(a, b upstreamModelEntry) int { return strings.Compare(a.ID, b.ID) })
	state.index()
	state.Unchecked = list.Truncated
	state.PartialBaseline = list.Truncated && (conn.SyncState == nil || conn.SyncState.ListAddress != address || conn.SyncState.LastSyncedAt == nil || conn.SyncState.PartialBaseline)
	if conn.AutoSync {
		g.observeChanges(conn, state, previous, now)
	} else if conn.SyncState != nil && conn.SyncState.ListAddress == address {
		state.Changes = slices.Clone(conn.SyncState.Changes)
		state.Official = conn.SyncState.Official
	}
	// The immediate diff also warns about individual missing entries.
	diff.Unchecked = state.Unchecked || len(unchecked) > 0
	slices.Sort(diff.Added)
	slices.Sort(diff.Retired)
	diff.UpstreamCount = len(list.Models)
	diff.Truncated = list.Truncated
	return state, diff
}

// persistSyncState writes the snapshot (or the error marker) with one audit
// record, CAS-guarded on the connection revision. Deployments keep their
// revisions; a directory refresh is metadata, not a routing change.
func (g *Gateway) persistSyncState(ctx context.Context, connID string, revision uint64, state *connectionSyncState, ev access.AuditEvent, prior ...*connectionSyncState) error {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	idx := connectionIndex(g.channels.connections, connID)
	if idx < 0 {
		return channelNotFound
	}
	current := g.channels.connections[idx]
	if current.Revision != revision {
		return fmt.Errorf("%w: connection revision changed, reload before syncing", channelConflict)
	}
	// Prices in the list apply to the next request, so both views change together.
	conns := slices.Clone(g.channels.connections)
	conns[idx].SyncState = state
	rows, err := projectChannels(conns, g.channels.proxies)
	if err != nil {
		return err
	}
	if len(prior) > 0 && !sameSnapshot(current.SyncState, prior[0]) {
		return channelConflict
	}
	raw := encodeSyncState(state)
	if raw == nil {
		return errors.New("invalid directory snapshot")
	}
	state.raw = raw
	if repo := g.configRepo(); repo != nil {
		applied, err := repo.UpdateChannelSyncState(ctx, connID, revision, raw, ev, snapshotText(current.SyncState))
		if err != nil {
			return err
		}
		if !applied {
			return fmt.Errorf("%w: connection revision changed, reload before syncing", channelConflict)
		}
	} else if g.requiresPersistentDatabase() {
		return errors.New("database store is closed")
	} else if g.Access != nil && g.Access.Store() != nil {
		if _, err := g.Access.InsertAuditEvent(ctx, ev); err != nil {
			return err
		}
	}
	g.channels.connections, g.channels.rows = conns, rows
	g.reviewUsage.Store(nil)
	return nil
}

// syncConnection refreshes one account's upstream directory. On failure the
// previous snapshot is preserved and only last_error is recorded.
func (g *Gateway) syncConnection(ctx context.Context, conn Connection, actor auditActorContext) (*connectionSyncState, *connectionSyncDiff, error) {
	now := time.Now().UTC()
	list, baseOverride, fetchErr := g.fetchConnectionModels(ctx, conn)
	if fetchErr != nil {
		state := conn.SyncState.clone()
		if state == nil {
			state = &connectionSyncState{Upstream: []upstreamModelEntry{}}
		}
		state.LastError = syncErrorMessage(fetchErr)
		ev := access.AuditEvent{
			RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod,
			Action: "connection.sync", TargetKind: "connection", TargetID: conn.ID,
			ChangedFields: []string{"sync_state"}, TargetName: conn.Name, Failure: syncFailureCode(fetchErr),
			Summary:   fmt.Sprintf("connection.sync %s failed (rev=%d): %s", conn.ID, conn.Revision, state.LastError),
			CreatedAt: now,
		}
		if err := g.persistSyncState(ctx, conn.ID, conn.Revision, state, ev, conn.SyncState); err != nil {
			slog.Warn("could not record connection sync failure", "connection_id", conn.ID, "err", err)
		}
		return nil, nil, fetchErr
	}
	state, diff := g.diffUpstreamDirectory(conn, list, baseOverride, now)
	if conn.AutoSync {
		if err := g.filterProviderChanges(ctx, conn, state, now); err != nil {
			return nil, nil, err
		}
	}
	var changes access.AuditChanges
	changes.Add("", "new_models", "", countText(diff.NewCount))
	changes.Add("", "retired_models", "", countText(diff.RetiredCount))
	auditListPrices(&changes, conn, state)
	ev := access.AuditEvent{
		RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod,
		Action: "connection.sync", TargetKind: "connection", TargetID: conn.ID,
		ChangedFields: []string{"sync_state"}, TargetName: conn.Name, Changes: changes.List,
		Summary: fmt.Sprintf("connection.sync %s (rev=%d, upstream=%d, new=%d, configured=%d, retired=%d)",
			conn.ID, conn.Revision, diff.UpstreamCount, diff.NewCount, diff.ConfiguredCount, diff.RetiredCount),
		CreatedAt: now,
	}
	if err := g.persistSyncState(ctx, conn.ID, conn.Revision, state, ev, conn.SyncState); err != nil {
		return nil, nil, err
	}
	return state, diff, nil
}

func countText(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// syncFailureCode is the stable reason shown with a failed sync.
func syncFailureCode(err error) string {
	switch {
	case errors.Is(err, provider.ErrCatalogRateLimited):
		return "provider_rate_limited"
	case errors.Is(err, errCatalogAddressBlocked):
		return "egress_address_blocked"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed_out"
	case errors.Is(err, provider.ErrCatalogCredential), errors.Is(err, provider.ErrNoModelCatalog):
		return "not_supported"
	default:
		return "provider_error"
	}
}

func syncErrorMessage(err error) string {
	switch {
	case errors.Is(err, errCatalogAddressBlocked):
		return "The outbound security policy blocked the provider address."
	case errors.Is(err, context.DeadlineExceeded):
		return "The provider model catalog timed out."
	default:
		return err.Error()
	}
}

func (g *Gateway) handleConnectionSync(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Body != nil && r.ContentLength != 0 {
		if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
			writeSyncError(w, http.StatusUnsupportedMediaType, "invalid_request", "Send the sync request as application/json.")
			return
		}
		var body struct{}
		if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 8<<10), &body); err != nil {
			writeSyncError(w, http.StatusBadRequest, "invalid_request", "Send an empty JSON object.")
			return
		}
	}
	conn, ok := g.findConnection(r.PathValue("id"))
	if !ok {
		writeSyncError(w, http.StatusNotFound, "not_found", "The selected connection was not found.")
		return
	}
	actor := g.auditActor(w, r)
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	state, diff, err := g.syncConnection(ctx, conn, actor)
	if refusedByDemo(w, err) {
		return
	}
	if err != nil {
		status, kind := http.StatusBadGateway, "connection_sync_error"
		switch {
		case errors.Is(err, channelConflict):
			status, kind = http.StatusConflict, "conflict"
		case errors.Is(err, channelNotFound):
			status, kind = http.StatusNotFound, "not_found"
		case errors.Is(err, errBadRequest):
			status, kind = http.StatusBadRequest, "invalid_request"
		case errors.Is(err, errCatalogAddressBlocked):
			kind = "egress_address_blocked"
		case errors.Is(err, provider.ErrCatalogRateLimited):
			kind = "provider_rate_limited"
		case errors.Is(err, context.DeadlineExceeded):
			status = http.StatusGatewayTimeout
		case errors.Is(err, provider.ErrCatalogCredential), errors.Is(err, provider.ErrNoModelCatalog):
			status = http.StatusBadRequest
		}
		writeSyncError(w, status, kind, syncErrorMessage(err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"sync_state": state, "diff": diff})
}

func writeSyncError(w http.ResponseWriter, status int, kind, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"type": kind, "message": message}})
}

// runAutoSync refreshes every account that opted into automatic directory
// sync and holds a credential. It is free (no inference probes); failures
// keep the previous snapshot and only record the error.
func (g *Gateway) runAutoSync(ctx context.Context) {
	for _, conn := range g.listConnections() {
		if !conn.AutoSync || (conn.sealedSecret == "" && conn.CredentialEnv == "") {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		actor := g.defaultAuditActor()
		if _, _, err := g.syncConnection(ctx, conn, actor); err != nil {
			slog.Warn("daily connection sync failed", "connection_id", conn.ID, "err", syncErrorMessage(err))
		}
	}
}

func (g *Gateway) startConnectionSyncLoop() {
	// The loop never ends, so it would keep every gateway of a demo that starts
	// again in the same process. The simulated provider has no model list anyway.
	if g.PublicDemo != nil {
		return
	}
	g.syncOnce.Do(func() { g.scheduleNextConnectionSync() })
}

func (g *Gateway) scheduleNextConnectionSync() {
	time.AfterFunc(connectionSyncInterval, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		g.runAutoSync(ctx)
		g.scheduleNextConnectionSync()
	})
}
