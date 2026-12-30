package gateway

import (
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"time"
)

func (g *Gateway) handleFeatureProbes(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if r.Method == http.MethodGet {
		for _, c := range g.channels.snapshot() {
			if c.ID == id {
				writeJSON(w, http.StatusOK, map[string]any{"channel_id": id, "revision": c.Revision, "results": g.featureProbeResults(c)})
				return
			}
		}
		writeChannelSaveResult(w, false, nil, channelNotFound)
		return
	}
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the test as application/json."}})
		return
	}
	var input struct {
		Revision uint64 `json:"revision"`
		Protocol string `json:"protocol"`
		Feature  string `json:"feature"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1024), &input); err != nil || input.Revision == 0 ||
		!supportsChannelProtocol(input.Protocol) || !slices.Contains(probeFeatures, input.Feature) {
		writeErr(w, badRequestHint("Supply the saved revision, one client protocol and one supported feature."))
		return
	}
	key := featureProbeKey{id, input.Protocol, input.Feature}
	c, binding, err := g.beginFeatureProbe(key, input.Revision)
	if err != nil {
		writeChannelSaveResult(w, false, nil, err)
		return
	}
	defer g.endFeatureProbe(key)
	if g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	status, detail, ids := g.runFeatureProbe(r.Context(), c, input.Protocol, input.Feature)
	reqID := ""
	if len(ids) > 0 {
		reqID = ids[0]
		if status == "denied" {
			reqID = ids[len(ids)-1] // a tool test can be refused on its second step
		}
		w.Header().Set("X-Tollarch-Request-Id", reqID)
	}
	probeErr := func(typ, msg string) map[string]string {
		e := map[string]string{"type": typ, "message": msg}
		if reqID != "" {
			e["request_id"] = reqID
		}
		return e
	}
	// Local preconditions and administrative cancellation say nothing about
	// the model. Preserve any previously confirmed result in these cases.
	switch detail {
	case secretDetected:
		writeActionableError(w, http.StatusBadRequest, secretDetected, secretDetected, false, nil)
		return
	case "guardrail_policy_unavailable":
		writeErr(w, errGuardrailPolicyUnavailable)
		return
	case "guardrail_policy_unread":
		writeErr(w, errGuardrailPolicyUnread)
		return
	case "subscription_restricted":
		writeJSON(w, http.StatusForbidden, map[string]any{"error": probeErr(detail, "The provider's subscription policy prevents this test.")})
		return
	case "quota_denied":
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": probeErr(detail, "The organization's quota or budget prevented the test.")})
		return
	case "ledger_unavailable":
		writeErr(w, errLedgerUnavailable)
		return
	case "config_changed":
		writeChannelSaveResult(w, false, nil, fmt.Errorf("%w: channel configuration changed before the test", channelConflict))
		return
	case "cancelled":
		writeJSON(w, http.StatusRequestTimeout, map[string]any{"error": probeErr(detail, "The test was canceled before a result was obtained.")})
		return
	}
	if ids == nil {
		ids = []string{}
	}
	result, err := g.saveFeatureProbe(c, binding, featureProbeResult{
		ChannelID: id, Revision: c.Revision, Protocol: input.Protocol, Feature: input.Feature,
		Status: status, Detail: detail, RequestIDs: ids, CheckedAt: time.Now().UTC(),
	})
	if errors.Is(err, channelConflict) {
		writeChannelSaveResult(w, false, nil, err)
		return
	}
	if err != nil {
		slog.Error("save model capability probe", "channel", c.ID, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": probeErr("probe_save_failed", "The test ran but its result could not be saved."), "request_ids": ids})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": result})
}
