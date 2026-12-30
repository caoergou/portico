package gateway

import (
	"net/http"
	"strings"
	"testing"
)

// Two replicas still have the subscription binding. One member returns
// with its old pin, the other with a pin issued directly for the new model.
func TestPostgresSlotRemovedPinBeforeFundingRetry(t *testing.T) {
	e := newConsentEnvOn(t, postgresTestDSN(t))
	e.account("plan", "subscription_quota", "alpha", 0)
	e.mustEnable("plan", nil)
	e.account("free", "free_pool", "beta", 0)
	e.mustEnable("free", nil)
	admin := &env{g: e.g}
	e.g.Cfg.PublicURL = "http://tollarch.test"
	statsSession(t, admin)
	limitsRequest(t, admin, "PUT", adminSlotsPath, "admin", "", createCoding, 200)
	e.approve("plan")

	const chat = "/v1/chat/completions"
	proxy, other := &env{g: e.replica().g}, &env{g: e.replica().g}
	initial := pinCall(proxy, consentBob, chat, slotChat, nil)
	direct := pinCall(other, consentCarol, chat, strings.Replace(slotChat, "tollarch/coding", "beta", 1), nil)
	removed, valid := initial.Header().Get(sessionPinHeader), direct.Header().Get(sessionPinHeader)
	if initial.Code != http.StatusOK || direct.Code != http.StatusOK || removed == "" || valid == "" {
		t.Fatalf("expected successful calls and session pins, got %d and %d", initial.Code, direct.Code)
	}
	limitsRequest(t, admin, "PUT", adminSlotsPath, "admin", "", updateCoding, 200)
	for _, stale := range []*env{proxy, other} {
		if cached, ok := stale.g.lookupSlot("tollarch/coding"); !ok || cached.Revision != 1 || cached.PrimaryModel != "alpha" {
			t.Fatal("proxy already refreshed")
		}
	}

	// A usable pin does not grant consent to cross a change of funding.
	w := pinCall(other, consentCarol, chat, slotChat, map[string]string{sessionPinHeader: valid})
	readActionable(t, w, 503, "no_vendor")
	w = pinCall(proxy, consentBob, chat, slotChat, map[string]string{sessionPinHeader: removed})
	readActionable(t, w, 400, "invalid_session_pin")
	if w.Header().Get(retryHeader) != "false" || e.calls("plan") != 1 || e.calls("free") != 1 {
		t.Fatalf("retry=%q, upstream calls plan=%d free=%d", w.Header().Get(retryHeader), e.calls("plan"), e.calls("free"))
	}
	row := limitsLedgerEvent(t, proxy, w)
	if row.UserID != "bob" || row.RequestedModel != "tollarch/coding" || row.SlotRevision != 2 || row.AttemptsJSON != "[]" ||
		row.CostPending || row.Microdollars == nil || *row.Microdollars != 0 {
		t.Fatalf("expected a recorded pin refusal on the refreshed binding, got %+v", row)
	}
}
