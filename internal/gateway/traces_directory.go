package gateway

import (
	"log/slog"
	"net/http"

	"github.com/caoergou/tollarch/internal/access"
)

// handleDirectoryNames returns compact user and service-account display names
// directly from Access without reading the ledger or quota stores.
func (g *Gateway) handleDirectoryNames(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	var people []access.PersonName
	if g.Access != nil {
		var err error
		if people, err = g.Access.PeopleNames(r.Context()); err != nil {
			// A list with people missing would look complete (INV-03).
			slog.Error("could not read the names of people", "error", err)
			setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read the names of people.")
			return
		}
	}
	resp := map[string]any{"people": nonNil(people)}
	// Omit service_accounts when unreadable so callers do not treat an error as an empty list (INV-03).
	if g.Access != nil {
		if accounts, err := g.Access.ServiceAccounts(r.Context()); err == nil {
			services := make([]namedID, 0, len(accounts))
			for _, a := range accounts {
				services = append(services, namedID{ID: a.ID, Name: a.Name})
			}
			resp["service_accounts"] = services
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
