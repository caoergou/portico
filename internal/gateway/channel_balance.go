package gateway

import (
	"context"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
	"mime"
	"net/http"
)

func (g *Gateway) handleChannelBalance(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the balance check as application/json."}})
		return
	}
	for _, c := range g.channels.snapshot() {
		if c.ID == r.PathValue("id") {
			writeJSON(w, http.StatusOK, c.checkBalance(r.Context(), model.DoChannelRequest))
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"type": "not_found", "message": "Channel not found."}})
}

func (c Channel) checkBalance(ctx context.Context, do func(*manifest.Manifest, *http.Request) (*http.Response, error)) provider.BalanceResult {
	return provider.CheckBalance(ctx, c.BaseURL, c.manifest(), do)
}
