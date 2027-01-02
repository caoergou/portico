package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

func TestBillingGroupHEADIsReadOnly(t *testing.T) {
	e := limitsFixture(t)
	const path = "/admin/api/billing-groups/bob"
	current := limitsRequest(t, e, http.MethodGet, path, "alice", "", "", http.StatusOK)
	before := svcJSON[access.BillingGroup](t, current)
	update := fmt.Sprintf(`{"primary_billing_group_id":"design","revision":%q}`, before.Revision)

	session := httptest.NewRecorder()
	setSession(e.g, session, "alice", time.Hour)
	audit := func() []access.AuditEvent {
		t.Helper()
		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{
			Action: "billing_group.update", TargetID: "bob",
		})
		if err != nil {
			t.Fatal(err)
		}
		return events
	}
	auditBefore := len(audit())
	for _, body := range []string{update, ""} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, e.srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for _, cookie := range session.Result().Cookies() {
			req.AddCookie(cookie)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", e.g.Cfg.PublicURL)
		resp, err := e.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || len(raw) != 0 || resp.Header.Get("X-Tollarch-Request-Id") == "" {
			t.Errorf("HEAD (body=%t) = HTTP %d with %d body bytes, headers %v", body != "", resp.StatusCode, len(raw), resp.Header)
		}
		for _, name := range []string{"Content-Type", "Cache-Control"} {
			if got, want := resp.Header.Get(name), current.Header().Get(name); got != want {
				t.Errorf("HEAD %s = %q, want GET's %q", name, got, want)
			}
		}
	}
	after := limitsRequest(t, e, http.MethodGet, path, "alice", "", "", http.StatusOK)
	if got := svcJSON[access.BillingGroup](t, after); got != before {
		t.Errorf("HEAD changed billing group or revision: got %+v, want %+v", got, before)
	}
	if got := len(audit()); got != auditBefore {
		t.Errorf("HEAD wrote %d billing group audit records, want zero", got-auditBefore)
	}
	if t.Failed() {
		return
	}

	put := limitsRequest(t, e, http.MethodPut, path, "alice", "", update, http.StatusOK)
	saved := svcJSON[access.BillingGroup](t, put)
	if saved.GroupID != "design" || saved.Revision == before.Revision {
		t.Errorf("PUT saved %+v, want design and a new revision", saved)
	}
	if got := svcJSON[access.BillingGroup](t, limitsRequest(t, e, http.MethodGet, path, "alice", "", "", http.StatusOK)); got != saved {
		t.Errorf("GET returned %+v after PUT, want %+v", got, saved)
	}
	events := audit()
	if len(events) != auditBefore+1 || events[0].RequestID != put.Header().Get("X-Tollarch-Request-Id") {
		t.Errorf("PUT billing group audit records = %+v, want one new record for the PUT", events)
	}
}

// The console offers every listed group without a pattern in its name. The write
// must accept exactly these, the built-in group of local administrators included.
func TestBillingGroupAcceptsTheListedGroupsWithoutPatterns(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Groups[access.LocalAdminGroup] = config.Group{Admin: true}
	e.g.Cfg.Groups["team-*"] = config.Group{}
	listed := svcJSON[struct {
		Groups []struct {
			Name string `json:"name"`
		} `json:"groups"`
	}](t, limitsResponse(e, http.MethodGet, "/admin/api/entitlements", "alice", "", ""))
	seen := map[string]bool{}
	const path = "/admin/api/billing-groups/bob"
	for _, group := range listed.Groups {
		seen[group.Name] = true
		want := http.StatusOK
		if strings.ContainsAny(group.Name, "*?[]") {
			want = http.StatusBadRequest
		}
		current := svcJSON[access.BillingGroup](t, limitsRequest(t, e, http.MethodGet, path, "alice", "", "", http.StatusOK))
		limitsRequest(t, e, http.MethodPut, path, "alice", "",
			fmt.Sprintf(`{"primary_billing_group_id":%q,"revision":%q}`, group.Name, current.Revision), want)
	}
	for _, name := range []string{access.LocalAdminGroup, "team-*", "design"} {
		if !seen[name] {
			t.Errorf("group %q is not in the list", name)
		}
	}
}
