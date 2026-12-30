package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
)

const (
	catalogSyncTarget      = "catalog_sync"
	catalogSyncKind        = "gateway"
	catalogSyncAuditAction = "proxy.update"
)

type catalogSyncSettingDoc struct {
	Proxy string `json:"proxy"`
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (g *Gateway) catalogHTTPClientForProfile(proxyProfile string) *http.Client {
	return &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			// Scheduled refreshes have no explicit selection. Resolve the
			// persisted profile on each request, including after a restart.
			profile := proxyProfile
			if profile == "" {
				var err error
				profile, err = g.readCatalogProxySetting(req.Context())
				if err != nil {
					return nil, errors.New("catalog sync proxy unavailable")
				}
			}
			m := &manifest.Manifest{
				ProxyProfile: profile,
				ProxyURL:     g.proxyURL(profile),
			}
			return model.DoChannelRequest(m, req)
		}),
	}
}

var errCatalogProxyUnchanged = errors.New("catalog sync proxy unchanged")

// The previous writer stored the document under the audit key
// (gateway, catalog_sync). Keep that key so existing revisions still apply.
func (d catalogSyncSettingDoc) profile() (string, error) {
	if d.Proxy == "" || !model.ValidProxyProfile(d.Proxy) {
		return "", errors.New("invalid catalog sync proxy profile")
	}
	return d.Proxy, nil
}

func (g *Gateway) readCatalogProxySetting(ctx context.Context) (string, error) {
	store := g.configRepo()
	if store == nil {
		if g.requiresPersistentDatabase() {
			return "", errors.New("catalog settings unavailable")
		}
		return "system", nil
	}
	var doc catalogSyncSettingDoc
	rev, err := store.ReadSetting(ctx, catalogSyncKind, catalogSyncTarget, &doc)
	if err != nil {
		return "", err
	}
	if rev == 0 {
		return "system", nil
	}
	return doc.profile()
}

func (g *Gateway) saveCatalogProxySetting(ctx context.Context, nextProxy string, actor auditActorContext) error {
	store := g.configRepo()
	if store == nil {
		return errors.New("catalog settings unavailable")
	}
	_, err := store.UpdateSetting(ctx, catalogSyncKind, catalogSyncTarget, func(curRev int64, decodePrev func(any) error) (int64, any, access.AuditEvent, error) {
		var prev catalogSyncSettingDoc
		if curRev == 0 {
			prev.Proxy = "system"
		} else {
			if err := decodePrev(&prev); err != nil {
				return 0, nil, access.AuditEvent{}, err
			}
			if _, err := prev.profile(); err != nil {
				return 0, nil, access.AuditEvent{}, err
			}
		}
		if prev.Proxy == nextProxy {
			return 0, nil, access.AuditEvent{}, errCatalogProxyUnchanged
		}
		ev := access.AuditEvent{
			Action:        catalogSyncAuditAction,
			TargetKind:    catalogSyncKind,
			TargetID:      catalogSyncTarget,
			Actor:         actor.actor,
			AuthMethod:    actor.authMethod,
			RequestID:     actor.requestID,
			ChangedFields: []string{"proxy"},
			Changes:       []access.AuditChange{{Field: "proxy", From: prev.Proxy, To: nextProxy}},
			Summary:       fmt.Sprintf("catalog sync proxy: %s -> %s", prev.Proxy, nextProxy),
		}
		return curRev, catalogSyncSettingDoc{Proxy: nextProxy}, ev, nil
	})
	if errors.Is(err, errCatalogProxyUnchanged) {
		return nil
	}
	return err
}

func (g *Gateway) handleGetCatalogStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if g.Catalog == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"available": false,
			"proxy":     "system",
		})
		return
	}
	proxy, err := g.readCatalogProxySetting(r.Context())
	if err != nil {
		writeCatalogError(w, http.StatusInternalServerError, "Could not read the catalog sync proxy.")
		return
	}
	writeJSON(w, http.StatusOK, g.catalogStatus(proxy))
}

// catalogStatus is the state of the model catalog for the settings page, which
// replaces what it shows with the answer of an update.
func (g *Gateway) catalogStatus(proxy string) map[string]any {
	st := g.Catalog.Status()
	st["proxy"] = proxy
	st["proxy_profiles"] = g.proxyProfiles()
	st["proxy_labels"] = g.proxyLabels()
	st["sync_enabled"] = g.catalogSyncURL() != "off"
	return st
}

// catalogSyncURL is the address of the periodic update: empty for the default,
// "off" when an administrator turned the updates off.
func (g *Gateway) catalogSyncURL() string {
	address := strings.TrimSpace(g.Catalog.SyncURL())
	if address == "" && g.Cfg != nil {
		address = strings.TrimSpace(g.Cfg.CatalogURL)
	}
	return address
}

func (g *Gateway) handlePostCatalogSync(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if g.Catalog == nil {
		writeCatalogError(w, http.StatusServiceUnavailable, "Model catalog is not initialized on this gateway.")
		return
	}
	var in struct {
		Proxy string `json:"proxy"`
		URL   string `json:"url"`
	}
	if r.ContentLength != 0 {
		media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if media != "" && media != "application/json" {
			writeCatalogError(w, http.StatusUnsupportedMediaType, "Send the catalog sync request as application/json.")
			return
		}
		err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 4<<10), &in)
		if err != nil && !errors.Is(err, io.EOF) {
			writeCatalogError(w, http.StatusBadRequest, "Send a valid JSON object with an optional proxy profile.")
			return
		}
	}

	proxy := strings.TrimSpace(in.Proxy)
	if proxy == "" {
		var err error
		proxy, err = g.readCatalogProxySetting(r.Context())
		if err != nil {
			writeCatalogError(w, http.StatusInternalServerError, "Could not read the catalog sync proxy.")
			return
		}
	}
	if g.proxyURL(proxy) == nil && model.CheckProxyProfile(proxy) != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{
			"type": "catalog_proxy_unavailable", "message": "The catalog sync proxy is unavailable. Choose an available proxy and try again.",
		}})
		return
	}
	if strings.TrimSpace(in.Proxy) != "" {
		if err := g.saveCatalogProxySetting(r.Context(), proxy, g.auditActor(w, r)); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, access.ErrQuotaSettingsConflict) {
				status = http.StatusConflict
			}
			writeJSON(w, status, map[string]any{"error": map[string]string{
				"type": "catalog_proxy_save_failed", "message": "Could not save the catalog sync proxy. The update did not start.",
			}})
			return
		}
	}

	targetURL := g.catalogSyncURL()
	if targetURL == "" || targetURL == "off" {
		targetURL = catalog.EmbeddedSnapshotSourceURL
	}
	// Allow test overrides only when loopback egress is explicitly enabled in test harnesses.
	if strings.TrimSpace(in.URL) != "" && loopEgressAllowed() {
		targetURL = strings.TrimSpace(in.URL)
	}

	syncErr := g.Catalog.SyncWithClient(r.Context(), targetURL, g.catalogHTTPClientForProfile(proxy))
	st := g.catalogStatus(proxy)
	if refusedByDemo(w, syncErr) {
		return
	}
	if syncErr != nil {
		if errors.Is(syncErr, model.ErrBlockedAddress) {
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"error":  map[string]string{"type": "egress_address_blocked", "message": "The outbound security policy blocked the catalog address."},
				"status": st,
			})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":  map[string]string{"type": "catalog_sync_failed", "message": "Remote catalog sync failed; active model snapshot remains unchanged."},
			"status": st,
		})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func loopEgressAllowed() bool {
	return os.Getenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS") == "1"
}
