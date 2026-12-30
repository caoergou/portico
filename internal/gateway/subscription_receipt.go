package gateway

import (
	"github.com/caoergou/tollarch/internal/access"
	"net/http"
)

func (g *Gateway) handleSubscriptionOperation(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	operation := r.PathValue("operation")
	if !access.ValidOperationID(operation) {
		writeErr(w, errBadRequest)
		return
	}
	receipt, err := access.ReadSubscriptionReceipt(r.Context(), g.configRepo(), r.PathValue("id"), operation)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, receipt)
}
