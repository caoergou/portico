package gateway

import (
	"testing"
	"time"
)

func TestMemberUsageCheckBoundary(t *testing.T) {
	e := limitsFixture(t)
	before := time.Now()
	w := limitsRequest(t, e, "GET", "/portal/api/usage?n=20", "bob", "", "", 200)
	at, err := time.Parse(time.RFC3339Nano, w.Header().Get("X-Tollarch-Usage-Started"))
	if err != nil || at.Before(before) || at.After(time.Now()) {
		t.Fatalf("missing or stale start of the usage read: %v %v", at, err)
	}
}
