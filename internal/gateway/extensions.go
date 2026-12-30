package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"sync"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
)

const extensionSetting = "extensions"

type installation struct {
	Permission  string           `json:"permission,omitempty"`
	Activation  int64            `json:"activation,omitempty"`
	Publisher   string           `json:"publisher,omitempty"`
	Declaration *extension.Entry `json:"declaration,omitempty"`
	Origin      string           `json:"origin"`
	Subtype     string           `json:"subtype"`
	Digest      string           `json:"digest"`
	Kind        string           `json:"kind"`
	Name        string           `json:"name"`
	Version     string           `json:"version"`
	Enabled     bool             `json:"enabled"`
}

// One revision covers installed packages and their bindings. In particular,
// removing a package and attaching a consumer cannot both succeed.
type extensionSettings struct {
	Installed map[string]installation `json:"installed"`
	Links     []reportLink            `json:"links"`
}

type extensionLoadState struct {
	mu           sync.Mutex
	loadError    string
	unreadable   int
	badSignature int
	rejected     int
	emptyWarned  bool
}

var extLoadLog extensionLoadState

func resetExtensionLoadLog() {
	extLoadLog.mu.Lock()
	extLoadLog.loadError = ""
	extLoadLog.unreadable = 0
	extLoadLog.badSignature = 0
	extLoadLog.rejected = 0
	extLoadLog.emptyWarned = false
	extLoadLog.mu.Unlock()
}

func logExtensionCatalog(c extension.Catalog) {
	if !c.Configured {
		resetExtensionLoadLog()
		return
	}
	empty := c.LoadError == "" && len(c.Offers) == 0 && c.Unreadable == 0 && c.BadSignature == 0 && c.Rejected == 0
	extLoadLog.mu.Lock()
	warnLoad := c.LoadError != "" && c.LoadError != extLoadLog.loadError
	warnUnreadable := c.Unreadable > 0 && c.Unreadable != extLoadLog.unreadable
	warnBadSig := c.BadSignature > 0 && c.BadSignature != extLoadLog.badSignature
	warnRejected := c.Rejected > 0 && c.Rejected != extLoadLog.rejected
	warnEmpty := empty && !extLoadLog.emptyWarned
	extLoadLog.loadError = c.LoadError
	extLoadLog.unreadable = c.Unreadable
	extLoadLog.badSignature = c.BadSignature
	extLoadLog.rejected = c.Rejected
	extLoadLog.emptyWarned = empty
	extLoadLog.mu.Unlock()

	if warnLoad {
		slog.Warn("extension catalog could not be loaded", "reason", c.LoadError)
	}
	if warnUnreadable {
		slog.Warn("extension package files could not be read", "reason", "package_unreadable", "count", c.Unreadable)
	}
	if warnBadSig {
		slog.Warn("extension packages failed signature verification", "reason", "signature_mismatch", "count", c.BadSignature)
	}
	if warnRejected {
		slog.Warn("extension packages failed manifest validation", "reason", "manifest_invalid", "count", c.Rejected)
	}
	if warnEmpty {
		slog.Warn("extension directory contains no signed packages", "reason", "no_packages_found")
	}
}

func extensionDirectory() (string, extension.Catalog, error) {
	path := os.Getenv("TOLLARCH_EXTENSION_DIR")
	c, err := extension.Load(path, os.Getenv("TOLLARCH_EXTENSION_PUBLIC_KEY"))
	logExtensionCatalog(c)
	return path, c, err
}

func pinned(o extension.Offer) installation {
	permission := extension.UsageRead
	if _, ok := o.HostPreset(); ok {
		permission = extension.Inference
	}
	return installation{Permission: permission, Publisher: o.Publisher, Declaration: &o.Entry, Origin: o.Origin, Digest: o.Digest, Kind: o.Kind, Subtype: o.Subtype, Name: o.Name, Version: o.Version, Enabled: true}
}

func (i installation) matches(o extension.Offer) bool {
	return i.Origin != "" && i.Origin == o.Origin && i.Digest == o.Digest && i.Kind == o.Kind && i.Subtype == o.Subtype
}

func (s extensionSettings) reader(c extension.Catalog, id string) (extension.Offer, bool) {
	i := s.Installed[id]
	o, ok := c.Lookup(id, i.Digest)
	return o, ok && (i.Permission == "" || i.Permission == extension.UsageRead) && i.Enabled && i.matches(o) && o.Kind == extension.ProviderKind && o.Subtype == extension.SubscriptionSubtype && o.Capabilities[extension.UsageRead].Driver == "local-report-v1"
}

type extensionChange struct {
	Previous    string `json:"previous"`
	Preview     string `json:"preview"`
	Origin      string `json:"origin"`
	Revision    *int64 `json:"revision"`
	Action      string `json:"action"`
	Plugin      string `json:"plugin"`
	Digest      string `json:"digest"`
	Acknowledge bool   `json:"acknowledge_risk"`
}

// Granting permissions requires an addressable catalog entry. A saved
// identifier can always be used to release an existing dependency, including
// when the host no longer recognizes its contract.
func validExtensionAction(id, action string) bool {
	switch action {
	case "remove", "disable", "disconnect", "pause":
		return extension.ValidReference(id) || extension.ValidID(id)
	}
	return extension.ValidReference(id)
}

func (in extensionChange) apply(s *extensionSettings, c extension.Catalog, changes *access.AuditChanges) error {
	if !validExtensionAction(in.Plugin, in.Action) {
		return errBadRequest
	}
	if s.Installed == nil {
		s.Installed = map[string]installation{}
	}
	old, exists := s.Installed[in.Plugin]
	offer, verified := c.Lookup(in.Plugin, in.Digest)
	if in.Action != "install" && in.Action != "replace" && (!exists || in.Digest != old.Digest) {
		return errBadRequest
	}
	switch in.Action {
	case "install", "replace":
		if exists != (in.Action == "replace") || !verified || !in.Acknowledge || in.Origin != offer.Origin {
			return errBadRequest
		}
		next := pinned(offer)
		if exists {
			// A changed file cannot substitute another publisher or add
			// inference to a reader. Replacing an installed package is a
			// separate, reviewed action, including for a rollback.
			if old.Declaration == nil || old.Digest != in.Previous || old.Digest == offer.Digest || old.Origin != offer.Origin ||
				old.Publisher != offer.Publisher || old.Permission != next.Permission || old.Kind != offer.Kind || old.Subtype != offer.Subtype ||
				old.Declaration.Vendor != offer.Vendor || old.Declaration.Product != offer.Product {
				return errBadRequest
			}
			if slices.ContainsFunc(s.Links, func(l reportLink) bool { return l.Plugin == in.Plugin }) {
				return access.ErrQuotaSettingsConflict
			}
			next.Enabled = old.Enabled
		}
		if next.Permission == extension.Inference {
			if in.Revision == nil {
				return errBadRequest
			}
			next.Activation = *in.Revision + 1
		}
		s.Installed[in.Plugin] = next
		changes.Add("", "package", old.Digest, in.Digest)
		changes.Add("", "version", old.Version, offer.Version)
		changes.Add("", "capability", old.Permission, next.Permission)
		changes.Add("", "origin", "", offer.Origin)
		changes.Add("", "name", "", offer.Name)
		changes.Add("", "address", "", offer.Terms)
	case "disable", "enable":
		on := in.Action == "enable"
		if on == old.Enabled || on && (!verified || !in.Acknowledge || !old.matches(offer) || in.Origin != offer.Origin) {
			return errBadRequest
		}
		changes.Add("", "enabled", strconv.FormatBool(old.Enabled), strconv.FormatBool(on))
		if on && old.Permission == extension.Inference {
			if in.Revision == nil {
				return errBadRequest
			}
			old.Activation = *in.Revision + 1
		}
		old.Enabled = on
		s.Installed[in.Plugin] = old
	case "remove":
		if slices.ContainsFunc(s.Links, func(l reportLink) bool { return l.Plugin == in.Plugin }) {
			return access.ErrQuotaSettingsConflict
		}
		delete(s.Installed, in.Plugin)
		changes.Add("", "package", old.Digest, "")
	default:
		return errBadRequest
	}
	return nil
}

// Expose only a small inventory of file-managed plugins. Never send a manifest's
// connection settings, headers or credential names to the package browser.
func (g *Gateway) writeExtensionInventory(ctx context.Context, w http.ResponseWriter, rev int64, c extension.Catalog, s extensionSettings, unavailable bool) {
	type entry struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	managed := []entry{}
	for _, m := range g.Plugins() {
		managed = append(managed, entry{m.ID, m.Name, m.Kind})
	}
	bindings := map[string]int{}
	for _, l := range s.Links {
		bindings[l.Plugin]++
	}
	deps, err := g.presetImpacts(ctx, s)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, 200, map[string]any{"dependencies": deps, "demo": g.previewExtensions(), "revision": rev, "catalog": c, "unavailable": unavailable, "installed": s.Installed, "bindings": bindings, "managed": managed})
}

// Only the two demo modes can offer a browser-only walkthrough. A local
// operator who stages packages must still see and manage the real catalog.
func (g *Gateway) previewExtensions() bool {
	return g.PublicDemo != nil || g.demoSimulator && os.Getenv("TOLLARCH_EXTENSION_DIR") == ""
}

func (g *Gateway) handleExtensions(w http.ResponseWriter, r *http.Request) {
	if g.previewExtensions() && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		// The hosted demo may list its fixtures, never the operator's directory.
		g.writeExtensionInventory(r.Context(), w, 0, extension.Catalog{Offers: []extension.Offer{}}, extensionSettings{Installed: map[string]installation{}}, false)
		return
	}
	repo := g.configRepo()
	if repo == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	_, c, loadErr := extensionDirectory()
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		s := extensionSettings{Installed: map[string]installation{}}
		rev, err := repo.ReadSetting(r.Context(), "gateway", extensionSetting, &s)
		if err != nil || s.Installed == nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		g.writeExtensionInventory(r.Context(), w, rev, c, s, loadErr != nil)
		return
	}
	var in extensionChange
	if decodeChannelJSON(r.Body, &in) != nil || in.Revision == nil || *in.Revision < 0 || !validExtensionAction(in.Plugin, in.Action) {
		writeErr(w, errBadRequest)
		return
	}
	actor := g.auditActor(w, r)
	rev, err := g.changeExtension(r.Context(), in, c, actor)
	writeExtensionResult(w, rev, err)
}

func writeExtensionResult(w http.ResponseWriter, rev int64, err error) {
	if err != nil {
		if !errors.Is(err, errBadRequest) && !errors.Is(err, access.ErrQuotaSettingsConflict) {
			err = errLedgerUnavailable
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": rev})
}
