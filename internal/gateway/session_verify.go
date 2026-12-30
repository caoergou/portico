package gateway

import (
	"net/http"

	"github.com/caoergou/tollarch/internal/access"
)

// sessionVerifyResponse holds only the allowlisted identity and admin verdict
// fields needed for browser focus rechecks (INV-11), without reading the usage
// ledger, enumerating capabilities, or loading quota/budget settings.
type sessionVerifyResponse struct {
	Principal     *access.Principal `json:"principal"`
	CanAdminister bool              `json:"can_administer"`
}

// handleSessionVerify serves GET /portal/api/session behind the same auth gate
// as /portal/api/me, returning only the current principal and admin verdict so
// tab switches do not trigger ledger scans or capability enumeration.
func (g *Gateway) handleSessionVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p := principalFrom(r.Context())
	if p == nil {
		writeErr(w, access.ErrUnauthenticated)
		return
	}
	writeJSON(w, http.StatusOK, sessionVerifyResponse{
		Principal:     p,
		CanAdminister: p.CanAdminister(),
	})
}
