package gateway

import (
	"context"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/hooks"
	"github.com/caoergou/portico/internal/pricing"
)

// Writes and tests that cover one whole supplier (see supplier_status.go). A
// write reaches every API format of the supplier or none of them.

// supplierSettings are the settings that all formats of a supplier share. An
// absent field keeps what each format has.
type supplierSettings struct {
	UpstreamModel *string `json:"upstream_model,omitempty"`
	// Inputs turns single kinds of input on or off. Each format keeps its other
	// kinds, while InputModalities gives all formats the same list.
	Inputs          map[string]bool   `json:"inputs,omitempty"`
	InputModalities []string          `json:"input_modalities,omitempty"`
	RateCard        *pricing.RateCard `json:"rate_card,omitempty"`
	ClearRateCard   bool              `json:"clear_rate_card,omitempty"`
	// BaseModel is the model whose price applies when nothing else has one.
	// Empty removes it.
	BaseModel *string `json:"base_model,omitempty"`
	// OfficialPrice is an entry that the view of the supplier offers. It replaces
	// an own price, and an own price replaces it.
	OfficialPrice      *pricing.OfficialLink `json:"official_price,omitempty"`
	ClearOfficialPrice bool                  `json:"clear_official_price,omitempty"`
}

func (s supplierSettings) apply(d *Deployment) error {
	if s.OfficialPrice != nil && (s.RateCard != nil || s.ClearOfficialPrice) {
		return badRequestHint("Send one of rate_card, official_price and clear_official_price.")
	}
	if s.UpstreamModel != nil && *s.UpstreamModel != d.UpstreamModel {
		// The saved directory model and price described the previous provider model.
		d.UpstreamModel, d.BaseModel, d.OfficialPrice, d.priceOpen = *s.UpstreamModel, "", nil, false
	}
	if s.BaseModel != nil {
		d.BaseModel = strings.TrimSpace(*s.BaseModel)
	}
	if s.InputModalities != nil {
		d.InputModalities = slices.Clone(s.InputModalities)
	}
	var err error
	if d.InputModalities, err = switchInputs(d.InputModalities, s.Inputs); err != nil {
		return err
	}
	price, err := applyRateCard(d.rateCardID, s.RateCard, s.ClearRateCard || s.OfficialPrice != nil)
	if err != nil {
		return err
	}
	d.rateCardID, d.RateCard = price, nil
	switch {
	case s.OfficialPrice != nil:
		d.OfficialPrice, d.priceOpen = s.OfficialPrice, false
	case s.RateCard != nil || s.ClearOfficialPrice:
		d.OfficialPrice = nil
	}
	return nil
}

// checkSupplierModel refuses a provider model that would merge this supplier
// into another one of the same account.
func checkSupplierModel(c Connection, first Deployment, s supplierSettings) error {
	if s.UpstreamModel == nil || *s.UpstreamModel == first.UpstreamModel {
		return nil
	}
	if slices.ContainsFunc(c.Deployments, func(d Deployment) bool {
		return d.archivedAt == nil && d.PublicModel == first.PublicModel && d.UpstreamModel == *s.UpstreamModel
	}) {
		return badRequestHint("This provider already supplies the model with that provider model ID.")
	}
	return nil
}

// checkBaseModel refuses to link a model that this provider has no price for.
func (g *Gateway) checkBaseModel(c Connection, d Deployment, s supplierSettings) error {
	if s.BaseModel == nil || d.BaseModel == "" {
		return nil
	}
	row, err := c.channel(d)
	if err != nil {
		return err
	}
	// A request finds the price list with the model that it sends.
	catalogID := g.describeDestination(row.BaseURL, d.UpstreamModel).CatalogID
	row.RateCard = nil
	if d.BaseModel == d.UpstreamModel || g.modelPrice(row, d.BaseModel, catalogID) == nil {
		return badRequestHint("This provider has no known price for that model.")
	}
	return nil
}

// supplierChange changes every route that refs name. They belong to one supplier.
type supplierChange struct {
	refs  []routeRef
	apply func(c *Connection, first Deployment, routes []*Deployment) error
}

// changeSuppliers makes all changes, which concern one account, or none, in one
// revisioned and audited write. Changes that alter nothing write nothing.
func (g *Gateway) changeSuppliers(list []supplierChange, action string, actor auditActorContext) error {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	conns := slices.Clone(g.channels.connections)
	ci, model, n := -1, "", 0
	var c Connection
	for _, change := range list {
		at, first, want, err := matchSupplier(conns, change.refs)
		switch {
		case err != nil:
			return err
		case ci < 0:
			ci, c, model = at, conns[at].clone(), first.PublicModel
		case at != ci:
			return badRequestHint("Change the models of one provider at a time.")
		}
		var routes []*Deployment
		for i := range c.Deployments {
			if _, ok := want[c.Deployments[i].ID]; ok {
				routes = append(routes, &c.Deployments[i])
			}
		}
		if err := change.apply(&c, first, routes); err != nil {
			return err
		}
		n += len(routes)
	}
	if ci < 0 {
		return badRequestHint("Select at least one route.")
	}
	previous := conns[ci]
	var changes access.AuditChanges
	var err error
	changed := false
	for i := range c.Deployments {
		before, d := previous.Deployments[i], &c.Deployments[i]
		if deploymentsEqual(before, *d) {
			continue
		}
		changed = true
		if d.Revision, err = nextRevision(d.Revision); err != nil {
			return err
		}
		row, err := c.channel(*d)
		if err != nil {
			return err
		}
		if err := g.validateChannelWrite(row); err != nil {
			return err
		}
		auditDeployment(&changes, d.Name, before, *d)
	}
	if !changed {
		return nil
	}
	if c.Revision, err = nextRevision(c.Revision); err != nil {
		return err
	}
	conns[ci] = c
	name, target := c.Name+" · "+model, "model="+model
	if len(list) > 1 {
		name, target = c.Name, fmt.Sprintf("models=%d", len(list))
	}
	ev := routeAudit(actor, action, "connection", c.ID, name, fmt.Sprintf("%s %s %s (rev=%d, routes=%d)", action, c.ID, target, c.Revision, n), changes)
	return g.commitRoutingWithAudit(conns, g.channels.proxies, &ev)
}

// saveSupplier changes the settings of one supplier. account is the revision of the
// account that the page read; only the choice of an official price needs it.
func (g *Gateway) saveSupplier(account uint64, refs []routeRef, s supplierSettings, actor auditActorContext) error {
	if s.OfficialPrice != nil {
		if err := requireOfferRevision(account); err != nil {
			return err
		}
	}
	return g.changeSuppliers([]supplierChange{{refs, func(c *Connection, first Deployment, routes []*Deployment) error {
		if s.OfficialPrice != nil {
			if err := c.checkOfferRevision(account); err != nil {
				return err
			}
		}
		return g.applySettings(c, first, routes, s)
	}}}, "supplier.update", actor)
}

func (g *Gateway) applySettings(c *Connection, first Deployment, routes []*Deployment, s supplierSettings) error {
	if err := checkSupplierModel(*c, first, s); err != nil {
		return err
	}
	for _, d := range routes {
		if err := s.apply(d); err != nil {
			return err
		}
		if err := g.checkBaseModel(*c, *d, s); err != nil {
			return err
		}
		if err := g.checkOfficialPrice(*c, *d, s); err != nil {
			return err
		}
	}
	if (s.ClearRateCard || s.OfficialPrice != nil) && c.defaultPrice() != nil && c.liveRoutes() == len(routes) {
		// Creating a single route also stored its price as the account default.
		c.rateCardID, c.RateCard = nil, nil
	}
	return nil
}

// switchSupplier turns a whole supplier on or off. A format that was off on
// its own before stays off when the supplier is turned on again.
func (g *Gateway) switchSupplier(refs []routeRef, on bool, actor auditActorContext) error {
	action := "supplier.disable"
	if on {
		action = "supplier.enable"
	}
	return g.changeSuppliers([]supplierChange{{refs, func(_ *Connection, _ Deployment, routes []*Deployment) error {
		if !on {
			for _, d := range routes {
				if d.Enabled {
					d.Enabled, d.offWithSupplier = false, true
				}
			}
			return nil
		}
		if slices.ContainsFunc(routes, func(d *Deployment) bool { return d.Enabled }) {
			return nil
		}
		marked := slices.ContainsFunc(routes, func(d *Deployment) bool { return d.offWithSupplier })
		for _, d := range routes {
			if !marked || d.offWithSupplier {
				d.Enabled, d.offWithSupplier = true, false
			}
		}
		return nil
	}}}, action, actor)
}

// supplierTestRows returns the routes that a test calls, with unsaved settings
// applied to copies only.
func (g *Gateway) supplierTestRows(refs []routeRef, s *supplierSettings) ([]Channel, error) {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	ci, first, want, err := matchSupplier(g.channels.connections, refs)
	if err != nil {
		return nil, err
	}
	c := g.channels.connections[ci].clone()
	var routes []*Deployment
	for i := range c.Deployments {
		if _, ok := want[c.Deployments[i].ID]; ok {
			routes = append(routes, &c.Deployments[i])
		}
	}
	if s != nil {
		if err := g.applySettings(&c, first, routes, *s); err != nil {
			return nil, err
		}
	}
	rows := make([]Channel, 0, len(routes))
	for _, d := range routes {
		row, err := c.channel(*d)
		if err != nil {
			return nil, err
		}
		proxy := g.channels.proxies[row.Proxy]
		row.proxyURL, row.proxyLabel = proxy.url, proxy.Name
		if err := row.validate(); err != nil {
			return nil, badRequestCause("Check the provider model ID and the allowed inputs.", err)
		}
		rows = append(rows, row)
	}
	return testedRoutes(rows), nil
}

// testSupplier sends one bounded request in each API format in use. Every
// request passes the same credential, outbound and spending checks as a test of
// a saved route and leaves its own request record.
func (g *Gateway) testSupplier(ctx context.Context, rows []Channel, draft bool) []supplierResult {
	results := make([]supplierResult, len(rows))
	var wg sync.WaitGroup
	for i, row := range rows {
		wg.Go(func() { results[i] = g.testSupplierRoute(ctx, row, draft) })
	}
	wg.Wait()
	return results
}

func (g *Gateway) testSupplierRoute(ctx context.Context, row Channel, draft bool) supplierResult {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	call := newProbeCall(ctx, row)
	result := supplierResult{RouteID: row.ID, Protocol: row.Protocol, Test: true, At: call.Started.UTC()}
	// Nothing is sent with a missing key or proxy, so there is no record to link.
	if problem := row.configurationProblem(); problem != "" {
		result.Reason = problem
		return result
	}
	result.RequestID = call.RequestID
	if err := g.Bus.Serial(ctx, hooks.QuotaReserve, call); err != nil {
		call.Status, call.Err = "denied", err.Error()
		_ = g.recordDurableCall(ctx, call)
		result.Reason = failureCause(call.Status, call.Err, false)
		return result
	}
	_, code, err := g.runProbe(ctx, row, call, draft)
	if err != nil {
		result.Reason = failureCause(call.Status, err.Error(), false)
		return result
	}
	if n := len(call.Attempts); n > 0 {
		return attemptResult(call.Attempts[n-1], call.RequestID, call.Started)
	}
	result.OK, result.ElapsedMS = code == http.StatusOK, time.Since(call.Started).Milliseconds()
	if !result.OK {
		result.Reason = causeUnknown
	}
	return result
}

type supplierRequest struct {
	Routes   []routeRef        `json:"routes"`
	Settings *supplierSettings `json:"settings,omitempty"`
	Enabled  *bool             `json:"enabled,omitempty"`
	// ConnectionRevision comes with settings.official_price and with nothing else.
	ConnectionRevision uint64 `json:"connection_revision,omitempty"`
}

// readSupplierJSON decodes a write about suppliers, or answers what is wrong.
func readSupplierJSON(w http.ResponseWriter, r *http.Request, limit int64, body any) bool {
	w.Header().Set("Cache-Control", "no-store")
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the request as application/json."}})
		return false
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, limit), body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Invalid supplier JSON or unknown field."}})
		return false
	}
	return true
}

func readSupplierRequest(w http.ResponseWriter, r *http.Request) (supplierRequest, bool) {
	var body supplierRequest
	if !readSupplierJSON(w, r, 64<<10, &body) {
		return supplierRequest{}, false
	}
	if body.Settings != nil && body.Settings.UpstreamModel != nil {
		*body.Settings.UpstreamModel = strings.TrimSpace(*body.Settings.UpstreamModel)
	}
	return body, true
}

// handleSaveSupplier changes the settings of a supplier or turns it on or off.
func (g *Gateway) handleSaveSupplier(w http.ResponseWriter, r *http.Request) {
	body, ok := readSupplierRequest(w, r)
	if !ok {
		return
	}
	var err error
	switch {
	case (body.Settings == nil) == (body.Enabled == nil):
		err = badRequestHint("Send either settings or enabled.")
	case body.ConnectionRevision != 0 && (body.Settings == nil || body.Settings.OfficialPrice == nil):
		err = badRequestHint("Send connection_revision only with settings.official_price.")
	case body.Settings != nil:
		err = g.saveSupplier(body.ConnectionRevision, body.Routes, *body.Settings, g.auditActor(w, r))
	default:
		err = g.switchSupplier(body.Routes, *body.Enabled, g.auditActor(w, r))
	}
	writeChannelSaveResult(w, false, map[string]any{"ok": true}, err)
}

// handleTestSupplier tests the saved supplier, or the settings in the request
// without saving them.
func (g *Gateway) handleTestSupplier(w http.ResponseWriter, r *http.Request) {
	body, ok := readSupplierRequest(w, r)
	if !ok {
		return
	}
	if body.Enabled != nil {
		writeErr(w, badRequestHint("A test cannot turn a supplier on or off."))
		return
	}
	if g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	rows, err := g.supplierTestRows(body.Routes, body.Settings)
	if err != nil {
		writeChannelSaveResult(w, false, nil, err)
		return
	}
	results := g.testSupplier(r.Context(), rows, body.Settings != nil)
	passed := 0
	for _, result := range results {
		if result.OK {
			passed++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"passed": passed == len(results), "works": passed > 0, "results": results})
}
