package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/seal"
)

const proxySealKey = seal.EnvSealKey
const previousProxySealKey = seal.EnvPreviousSealKey

type proxySpec struct {
	Name    string `json:"name"`
	Scheme  string `json:"scheme"`
	Address string `json:"address"`
}

type savedProxy struct {
	proxySpec
	Revision  uint64 `json:"revision"`
	Secret    string `json:"secret,omitempty"`
	url       *url.URL
	createdAt time.Time
}

type proxyInput struct {
	proxySpec
	Revision uint64     `json:"revision"`
	Auth     *proxyAuth `json:"auth,omitempty"`
}

type proxyAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type proxyReference struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type proxyView struct {
	proxySpec
	ID          string           `json:"id"`
	Revision    uint64           `json:"revision"`
	ReadOnly    bool             `json:"read_only"`
	Configured  bool             `json:"configured"`
	HasAuth     bool             `json:"has_auth"`
	Connections []proxyReference `json:"connections"`
}

func (p proxySpec) addressURL() (*url.URL, error) {
	if strings.TrimSpace(p.Name) == "" || len([]rune(p.Name)) > 120 || strings.ContainsFunc(p.Name, unicode.IsControl) {
		return nil, errors.New("enter a proxy name with 1–120 printable characters")
	}
	switch p.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New("choose HTTP, HTTPS, SOCKS5 or SOCKS5h")
	}
	host, port, err := net.SplitHostPort(p.Address)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || host == "" || portErr != nil || number == 0 || len(p.Address) > 255 ||
		strings.ContainsAny(host, "@/\\?#%") || strings.ContainsFunc(host, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return nil, errors.New("enter a proxy host and port without credentials")
	}
	u, err := url.Parse(p.Scheme + "://" + p.Address)
	if err != nil || u.Hostname() != host || u.User != nil || u.Path != "" || u.Port() != port {
		return nil, errors.New("enter a valid proxy host and port")
	}
	if _, err := egress.Check(u.Host); err != nil {
		return nil, err
	}
	return u, nil
}

func (a proxyAuth) valid(scheme string) bool {
	if a.Username == "" || len(a.Username) > 255 || len(a.Password) > 255 ||
		strings.ContainsFunc(a.Username+a.Password, unicode.IsControl) {
		return false
	}
	if strings.HasPrefix(scheme, "http") {
		return !strings.Contains(a.Username, ":")
	}
	return a.Password != ""
}

func (p savedProxy) open(id string) (proxyAuth, error) {
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		return proxyAuth{}, err
	}
	return p.openWith(kr, id)
}

func (p savedProxy) openWith(kr *seal.Keyring, id string) (proxyAuth, error) {
	raw, err := kr.OpenOriginSecret(seal.KindProxy, id, p.Scheme+"://"+p.Address, p.Secret)
	if err != nil {
		return proxyAuth{}, err
	}
	var auth proxyAuth
	unmarshalErr := json.Unmarshal(raw, &auth)
	clear(raw)
	if unmarshalErr != nil || !auth.valid(p.Scheme) {
		return proxyAuth{}, seal.ErrOpen
	}
	return auth, nil
}

func loadProxies(rows map[string]savedProxy) error {
	for id, p := range rows {
		u, err := p.addressURL()
		if err != nil || p.Revision == 0 || !model.IsManagedProxy(id) {
			return errors.New("invalid saved proxy configuration")
		}
		if p.Secret != "" {
			auth, err := p.open(id)
			if err != nil {
				slog.Warn("proxy credential unavailable on load", "proxy_id", id, "reason", credentialProblemFromError(err))
				continue // the profile remains visible in the admin UI for recovery
			}
			u.User = url.UserPassword(auth.Username, auth.Password)
		}
		p.url = u
		rows[id] = p
	}
	return nil
}

func (g *Gateway) proxyProfiles() []string {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	list := model.ProxyProfiles()
	start := len(list)
	for id := range g.channels.proxies {
		list = append(list, id)
	}
	slices.Sort(list[start:])
	return list
}

func (g *Gateway) proxyLabels() map[string]string {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	labels := make(map[string]string, len(g.channels.proxies))
	for id, p := range g.channels.proxies {
		labels[id] = p.Name
	}
	return labels
}

// setProxiesLocked is the only place that replaces the list of proxies, so a
// client never outlives its proxy, also on a replica that reads the change.
func (g *Gateway) setProxiesLocked(proxies map[string]savedProxy) {
	g.channels.proxies = proxies
	urls := make(map[string]*url.URL, len(proxies))
	for id, p := range proxies {
		urls[id] = p.url
	}
	model.SetManagedProxies(urls)
}

func (g *Gateway) proxyURL(id string) *url.URL {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	return g.channels.proxies[id].url
}

func (g *Gateway) proxyReferencesLocked(id string) []proxyReference {
	refs := []proxyReference{}
	for _, c := range g.channels.connections {
		profile := c.Proxy
		if profile == "" {
			profile = "system"
		}
		if profile == id {
			refs = append(refs, proxyReference{c.ID, c.Name})
		}
	}
	return refs
}

func (g *Gateway) proxyViewLocked(id string, p savedProxy) proxyView {
	return proxyView{proxySpec: p.proxySpec, ID: id, Revision: p.Revision, Configured: p.url != nil,
		HasAuth: p.Secret != "", Connections: g.proxyReferencesLocked(id)}
}

// display is the address without credentials.
func (p savedProxy) display() string {
	if p.Address == "" {
		return ""
	}
	return p.Scheme + "://" + p.Address
}

func (g *Gateway) listProxies(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	echo := configuredProxyEcho()
	writeJSON(w, http.StatusOK, map[string]any{"proxies": g.proxyInventory(), "echo_configured": echo.url != "", "echo_source": echo.source})
}

func (g *Gateway) proxyInventory() []proxyView {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	rows := make([]proxyView, 0, len(g.channels.proxies)+2)
	for _, id := range model.ProxyProfiles() {
		rows = append(rows, proxyView{ID: id, proxySpec: proxySpec{Name: id}, ReadOnly: true,
			Configured: true, Connections: g.proxyReferencesLocked(id)})
	}
	start := len(rows)
	for id, p := range g.channels.proxies {
		rows = append(rows, g.proxyViewLocked(id, p))
	}
	slices.SortFunc(rows[start:], func(a, b proxyView) int { return strings.Compare(a.ID, b.ID) })
	return rows
}

func decodeProxyRequest(w http.ResponseWriter, r *http.Request, body any) bool {
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		writeCatalogError(w, http.StatusUnsupportedMediaType, "Send the proxy request as application/json.")
		return false
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), body); err != nil {
		writeCatalogError(w, http.StatusBadRequest, "Invalid proxy request JSON.")
		return false
	}
	return true
}

func (g *Gateway) handleSaveProxy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body *proxyInput
	if !decodeProxyRequest(w, r, &body) {
		return
	}
	if body == nil {
		writeErr(w, errBadRequest)
		return
	}
	create := r.Method == http.MethodPost
	id := r.PathValue("id")
	if create {
		id = "proxy-" + newID()
	}
	row, err := g.saveProxyWithAudit(id, *body, create, g.auditActor(w, r))
	writeChannelSaveResult(w, create, row, err)
}

func (g *Gateway) saveProxy(id string, input proxyInput, create bool) (proxyView, error) {
	return g.saveProxyWithAudit(id, input, create, g.defaultAuditActor())
}

func (g *Gateway) saveProxyWithAudit(id string, input proxyInput, create bool, actor auditActorContext) (proxyView, error) {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	previous, exists := g.channels.proxies[id]
	switch {
	case !model.IsManagedProxy(id), !create && !exists:
		return proxyView{}, channelNotFound
	case exists == create || previous.Revision != input.Revision:
		return proxyView{}, fmt.Errorf("%w: proxy changed, reload before saving", channelConflict)
	}
	if g.configRepo() == nil {
		return proxyView{}, badRequestHint("Configure a state path before managing proxies.")
	}
	next := savedProxy{proxySpec: input.proxySpec, createdAt: previous.createdAt}
	u, err := next.addressURL()
	if err != nil {
		return proxyView{}, badRequestCause("Check the proxy type, host, and port.", err)
	}
	auth := input.Auth
	authChanged := input.Auth != nil
	if auth == nil && previous.Secret != "" {
		if previous.Address != next.Address || previous.Scheme != next.Scheme {
			return proxyView{}, badRequestHint("Enter credentials again or clear them when changing the proxy address or type.")
		}
		kept, err := previous.open(id)
		if err != nil {
			return proxyView{}, badRequestHint("Restore the sealing key or enter proxy credentials again.")
		}
		auth = &kept
	}
	if auth != nil && *auth != (proxyAuth{}) {
		if !auth.valid(next.Scheme) {
			return proxyView{}, badRequestHint("Invalid proxy credentials.")
		}
		raw, err := json.Marshal(auth)
		if err != nil {
			return proxyView{}, err
		}
		kr, err := seal.NewKeyringFromEnv()
		if errors.Is(err, seal.ErrUnavailable) {
			clear(raw)
			return proxyView{}, badRequestHint("Configure credential encryption before saving proxy credentials.")
		}
		if err != nil {
			clear(raw)
			return proxyView{}, err
		}
		cred, err := kr.SealOriginSecret(seal.KindProxy, id, next.Scheme+"://"+next.Address, raw)
		clear(raw)
		if err != nil {
			return proxyView{}, err
		}
		next.Secret = cred.Envelope
		u.User = url.UserPassword(auth.Username, auth.Password)
	}
	next.Revision, err = nextRevision(previous.Revision)
	if err != nil {
		return proxyView{}, err
	}
	next.url = u
	rows := make(map[string]savedProxy, len(g.channels.proxies)+1)
	maps.Copy(rows, g.channels.proxies)
	rows[id] = next

	action := "proxy.update"
	if create {
		action = "proxy.create"
	}
	var changes access.AuditChanges
	changes.Add("", "name", previous.Name, next.Name)
	changes.Add("", "address", previous.display(), next.display())
	if !create && authChanged {
		changes.Replace("auth")
	}
	ev := access.AuditEvent{
		RequestID:     actor.requestID,
		Actor:         actor.actor,
		AuthMethod:    actor.authMethod,
		Action:        action,
		TargetKind:    "proxy",
		TargetID:      id,
		TargetName:    next.Name,
		Changes:       changes.List,
		ChangedFields: changes.Fields(),
		Summary:       fmt.Sprintf("%s proxy %s (%s://%s, has_auth=%t, rev=%d)", action, id, next.Scheme, next.Address, next.Secret != "", next.Revision),
		CreatedAt:     g.clockUTC(),
	}
	if err := g.commitRoutingWithAudit(g.channels.connections, rows, &ev); err != nil {
		return proxyView{}, err
	}
	return g.proxyViewLocked(id, next), nil
}

func (g *Gateway) handleDeleteProxy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Revision uint64 `json:"revision"`
	}
	if !decodeProxyRequest(w, r, &body) {
		return
	}
	id := r.PathValue("id")
	err := g.deleteProxyWithAudit(id, body.Revision, g.auditActor(w, r))
	writeChannelSaveResult(w, false, map[string]string{"id": id}, err)
}

func (g *Gateway) deleteProxy(id string, revision uint64) error {
	return g.deleteProxyWithAudit(id, revision, g.defaultAuditActor())
}

func (g *Gateway) deleteProxyWithAudit(id string, revision uint64, actor auditActorContext) error {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	p, ok := g.channels.proxies[id]
	switch {
	case !ok:
		return channelNotFound
	case p.Revision != revision:
		return fmt.Errorf("%w: proxy changed, reload before deleting", channelConflict)
	case len(g.proxyReferencesLocked(id)) > 0:
		return fmt.Errorf("%w: remove all connection references before deleting this proxy", channelConflict)
	default:
		rows := maps.Clone(g.channels.proxies)
		delete(rows, id)
		ev := access.AuditEvent{
			RequestID:     actor.requestID,
			Actor:         actor.actor,
			AuthMethod:    actor.authMethod,
			Action:        "proxy.delete",
			TargetKind:    "proxy",
			TargetID:      id,
			TargetName:    p.Name,
			ChangedFields: []string{"deleted"},
			Summary:       fmt.Sprintf("deleted proxy %s (%s://%s, rev=%d)", id, p.Scheme, p.Address, p.Revision),
			CreatedAt:     g.clockUTC(),
		}
		return g.commitRoutingWithAudit(g.channels.connections, rows, &ev)
	}
}
