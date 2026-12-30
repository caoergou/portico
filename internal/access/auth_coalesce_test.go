package access

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func TestCoalescedAuthAndCapability(t *testing.T) {
	ctx := context.Background()
	const cfgKey = "FAKE-TEST-MARKER-COALESCE-CFG-KEY"
	cfg := &config.Config{
		OIDC: &config.OIDC{
			UserClaim:    "sub",
			GroupsClaim:  "groups",
			GroupMap:     map[string]string{"eng-claim": "eng", "admin-claim": "staff"},
			AdminGroups:  []string{"admin-claim"},
			AdminSubject: "sub-admin",
		},
		Groups: map[string]config.Group{
			"eng":   {Allow: []string{"model:managed/cfg-model"}},
			"staff": {},
		},
		Users: map[string]config.User{
			"cfgonly":   {Name: "Config Only", Email: "cfg@example.invalid", Groups: []string{"staff"}},
			"sub-admin": {Name: "Sub Admin", Groups: []string{"staff"}},
			"cfgbill":   {Name: "Config Bill", Email: "bill@example.invalid", Groups: []string{"eng"}},
			"offuser":   {Name: "Off User", Groups: []string{"eng"}},
		},
		Keys: []config.Key{
			{Key: cfgKey, User: "cfgonly", Name: "cfg-key"},
		},
	}
	s := New(cfg)
	dbPath := filepath.Join(t.TempDir(), "coalesce.db")
	if err := s.UseStore(dbPath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// Register persisted-only groups.
	for _, gid := range []string{"portal_only", "personal_only"} {
		if err := s.UpsertGroupSharedPool(ctx, GroupSharedPool{GroupID: gid, Name: gid}); err != nil {
			t.Fatalf("UpsertGroupSharedPool(%s): %v", gid, err)
		}
	}
	if _, err := s.SetModelGroups("model:managed/portal-model", 0, []string{"portal_only"}); err != nil {
		t.Fatalf("SetModelGroups: %v", err)
	}

	// Provisioned human with persisted-only group, billing group, exact grant, and wildcard grant.
	if ok, err := s.EnsureUser("hana", "Hana", "hana@example.invalid", []string{"portal_only"}); err != nil || !ok {
		t.Fatalf("EnsureUser(hana): ok=%v err=%v", ok, err)
	}
	if err := s.SetPrimaryBillingGroup(ctx, "hana", "portal_only"); err != nil {
		t.Fatalf("SetPrimaryBillingGroup(hana): %v", err)
	}
	for _, capID := range []string{"model:managed/exact-model", "model:managed/wild-*"} {
		req, err := s.RequestAccess("hana", capID, "test")
		if err != nil {
			t.Fatalf("RequestAccess(%s): %v", capID, err)
		}
		if _, err := s.DecideWithAudit(ctx, req.ID, true, "admin", "ok", func(r Request, name string) AuditEvent {
			return AuditEvent{Actor: "admin", Action: "access_request.approve", TargetKind: "person", TargetID: r.User, TargetName: name}
		}); err != nil {
			t.Fatalf("DecideWithAudit(%s): %v", capID, err)
		}
	}
	hanaKey, _, err := s.CreateKey("hana", "hana-key")
	if err != nil {
		t.Fatalf("CreateKey(hana): %v", err)
	}
	expiredAt := time.Now().Add(-time.Hour)
	expiredKey, _, err := s.CreateScopedKey(ctx, "hana", "expired", ScopedKeyOptions{ExpiresAt: &expiredAt})
	if err != nil {
		t.Fatalf("CreateScopedKey(expired): %v", err)
	}
	revokedKey, revokedMeta, err := s.CreateKey("hana", "revoked")
	if err != nil {
		t.Fatalf("CreateKey(revoked): %v", err)
	}
	if ok, err := s.RevokeKey("hana", revokedMeta.ID); !ok || err != nil {
		t.Fatalf("RevokeKey: %v %v", ok, err)
	}
	ipKey, _, err := s.CreateScopedKey(ctx, "hana", "ip-scoped", ScopedKeyOptions{IPAllowlistCIDR: "192.0.2.0/24"})
	if err != nil {
		t.Fatalf("CreateScopedKey(ip): %v", err)
	}

	// Config-only user with NO principals row, given a personal grant and OIDC admin claim.
	reqCfg, err := s.RequestAccess("cfgonly", "model:managed/cfg-grant", "need")
	if err != nil {
		t.Fatalf("RequestAccess(cfgonly): %v", err)
	}
	if _, err := s.DecideWithAudit(ctx, reqCfg.ID, true, "admin", "ok", func(r Request, name string) AuditEvent {
		return AuditEvent{Actor: "admin", Action: "access_request.approve", TargetKind: "person", TargetID: r.User, TargetName: name}
	}); err != nil {
		t.Fatalf("DecideWithAudit(cfgonly): %v", err)
	}
	if ok, err := s.SyncOIDCIdentity(ctx, "cfgonly", "", "", nil, []string{"eng-claim", "admin-claim"}, "req-oidc"); !ok || err != nil {
		t.Fatalf("SyncOIDCIdentity(cfgonly): %v %v", ok, err)
	}

	// Config user with provisioned=0 row storing only primary_billing_group_id.
	if err := s.SetPrimaryBillingGroup(ctx, "cfgbill", "personal_only"); err != nil {
		t.Fatalf("SetPrimaryBillingGroup(cfgbill): %v", err)
	}

	// Offboarded config user.
	if _, _, err := s.Offboard(ctx, "offuser", AuditEvent{Actor: "admin", Action: "member.disable", TargetKind: "person", TargetID: "offuser"}); err != nil {
		t.Fatalf("Offboard(offuser): %v", err)
	}

	// Service account with portal_only group and billing group; direct capability_grants row must be ignored.
	svc, err := s.SaveServiceAccount(ctx, "", ServiceAccountChange{
		Revision: new(uint64), Name: "ci-bot", Owner: "sub-admin", Groups: []string{"portal_only"},
	}, AuditEvent{Actor: "sub-admin"})
	if err != nil {
		t.Fatalf("SaveServiceAccount: %v", err)
	}
	if err := s.SetPrimaryBillingGroup(ctx, svc.ID, "portal_only"); err != nil {
		t.Fatalf("SetPrimaryBillingGroup(svc): %v", err)
	}
	if _, err := s.SQLiteStore().DB().Exec(
		`INSERT INTO capability_grants(user_id, capability, granted_by, granted_at, request_id) VALUES (?, ?, 'admin', ?, '')`,
		svc.ID, "model:managed/svc-personal-denied", formatTimeRFC3339Nano(time.Now().UTC()),
	); err != nil {
		t.Fatalf("seed forbidden service grant: %v", err)
	}
	_, _, svcKey, err := s.IssueServiceKey(ctx, svc.ID, ServiceAccountChange{Revision: &svc.Revision, Name: "ci-bot"}, AuditEvent{Actor: "sub-admin"})
	if err != nil {
		t.Fatalf("IssueServiceKey: %v", err)
	}

	makeReq := func(key, remote string) *http.Request {
		r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		if remote != "" {
			r.RemoteAddr = remote
		}
		return r
	}

	// 1. Provisioned human with billing group.
	p, err := s.AuthenticateRequestWithBilling(makeReq(hanaKey, ""))
	if err != nil {
		t.Fatalf("AuthenticateRequestWithBilling(hana): %v", err)
	}
	if bg, ok := p.CachedPrimaryBillingGroup(); !ok || bg != "portal_only" {
		t.Fatalf("hana billing group=(%q, %v), want (portal_only, true)", bg, ok)
	}

	// 2. RevalidateRequestForCapability across portal group, exact grant, wildcard grant, and ungranted.
	for _, tc := range []struct {
		cap  string
		want bool
	}{
		{"model:managed/portal-model", true},
		{"model:managed/exact-model", true},
		{"model:managed/wild-123", true},
		{"model:managed/denied-model", false},
	} {
		rp, allowed, err := s.RevalidateRequestForCapability(makeReq(hanaKey, ""), tc.cap)
		if err != nil || rp == nil || allowed != tc.want {
			t.Errorf("RevalidateRequestForCapability(hana, %s)=(%v, %v, %v), want allowed=%v", tc.cap, rp != nil, allowed, err, tc.want)
		}
		// Standalone BaseEntitled UNION ALL path must match exactly.
		if got := s.BaseEntitled(p, tc.cap); got != tc.want {
			t.Errorf("BaseEntitled(hana, %s)=%v, want %v", tc.cap, got, tc.want)
		}
	}

	// 3. Expired, revoked, and IP-denied keys fail closed.
	for _, bad := range []struct {
		name, key, remote string
	}{
		{"expired", expiredKey, ""},
		{"revoked", revokedKey, ""},
		{"ip_denied", ipKey, "198.51.100.5:1234"},
	} {
		if _, _, err := s.RevalidateRequestForCapability(makeReq(bad.key, bad.remote), "model:managed/portal-model"); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%s key: got %v, want ErrUnauthenticated", bad.name, err)
		}
	}

	// 4. Config-only user with OIDC claims + personal grant (key does NOT elevate p.Admin, session DOES).
	cfgP, allowed, err := s.RevalidateRequestForCapability(makeReq(cfgKey, ""), "model:managed/cfg-grant")
	if err != nil || !allowed {
		t.Fatalf("cfgonly key grant: allowed=%v err=%v", allowed, err)
	}
	if cfgP.Admin {
		t.Fatalf("cfgonly key must not inherit session admin from OIDC AdminGroups")
	}
	if !cfgP.oidcAdminChecked || !cfgP.oidcAdmin {
		t.Fatalf("expected OIDC admin cache set on cfgonly principal")
	}
	if !slices.Contains(cfgP.Groups, "eng") {
		t.Fatalf("expected OIDC mapped group eng in %v", cfgP.Groups)
	}
	_, allowedManaged, err := s.RevalidateRequestForCapability(makeReq(cfgKey, ""), "model:managed/anything")
	if err != nil || !allowedManaged {
		t.Fatalf("cfgonly OIDC admin group should allow model:managed/*: allowed=%v err=%v", allowedManaged, err)
	}
	sessP, sessAllowed, err := s.PrincipalForCapability("cfgonly", "model:managed/cfg-grant")
	if err != nil || !sessAllowed || !sessP.Admin {
		t.Fatalf("cfgonly session: admin=%v allowed=%v err=%v", sessP != nil && sessP.Admin, sessAllowed, err)
	}

	// 5. OIDC AdminSubject session gets model:managed/* before capability check.
	subP, subAllowed, err := s.PrincipalForCapability("sub-admin", "model:managed/admin-only")
	if err != nil || !subAllowed || !subP.Admin {
		t.Fatalf("sub-admin session: admin=%v allowed=%v err=%v", subP != nil && subP.Admin, subAllowed, err)
	}

	// 6. Config user with provisioned=0 billing-group row retains config groups and cached billing group.
	billP, err := s.PrincipalForWithBilling("cfgbill")
	if err != nil {
		t.Fatalf("PrincipalForWithBilling(cfgbill): %v", err)
	}
	if !slices.Equal(billP.Groups, []string{"eng"}) || billP.Email != "bill@example.invalid" {
		t.Fatalf("cfgbill lost config fields: %+v", billP)
	}
	if bg, ok := billP.CachedPrimaryBillingGroup(); !ok || bg != "personal_only" {
		t.Fatalf("cfgbill billing group=(%q, %v), want (personal_only, true)", bg, ok)
	}

	// 7. Offboarded config user fails closed.
	if _, err := s.PrincipalForWithBilling("offuser"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("offuser PrincipalForWithBilling: got %v, want ErrUnauthenticated", err)
	}
	if _, _, err := s.PrincipalForCapability("offuser", "model:managed/cfg-model"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("offuser PrincipalForCapability: got %v, want ErrUnauthenticated", err)
	}

	// 8. Service account: loads billing group, honors portal_only grant, rejects personal grant.
	svcP, err := s.AuthenticateRequestWithBilling(makeReq(svcKey, ""))
	if err != nil {
		t.Fatalf("AuthenticateRequestWithBilling(svc): %v", err)
	}
	if bg, ok := svcP.CachedPrimaryBillingGroup(); !ok || bg != "portal_only" {
		t.Fatalf("svc billing group=(%q, %v), want (portal_only, true)", bg, ok)
	}
	if _, allowed, err := s.RevalidateRequestForCapability(makeReq(svcKey, ""), "model:managed/portal-model"); err != nil || !allowed {
		t.Fatalf("svc portal grant: allowed=%v err=%v", allowed, err)
	}
	if _, allowed, err := s.RevalidateRequestForCapability(makeReq(svcKey, ""), "model:managed/svc-personal-denied"); err != nil || allowed {
		t.Fatalf("svc must not honor capability_grants: allowed=%v err=%v", allowed, err)
	}

	// 9. Missing primary_billing_group_id falls back cleanly with billingLoaded=false.
	if _, err := s.SQLiteStore().DB().Exec(`ALTER TABLE principals RENAME COLUMN primary_billing_group_id TO unavailable_billing_group`); err != nil {
		t.Fatalf("rename billing col: %v", err)
	}
	fbHuman, err := s.AuthenticateRequestWithBilling(makeReq(hanaKey, ""))
	if err != nil {
		t.Fatalf("stored key fallback failed: %v", err)
	}
	if _, ok := fbHuman.CachedPrimaryBillingGroup(); ok {
		t.Fatalf("expected billingLoaded=false on missing column for stored key")
	}
	fbCfg, err := s.AuthenticateRequestWithBilling(makeReq(cfgKey, ""))
	if err != nil {
		t.Fatalf("config key fallback failed: %v", err)
	}
	if _, ok := fbCfg.CachedPrimaryBillingGroup(); ok {
		t.Fatalf("expected billingLoaded=false on missing column for config key")
	}
	fbSess, err := s.PrincipalForWithBilling("hana")
	if err != nil {
		t.Fatalf("session fallback failed: %v", err)
	}
	if _, ok := fbSess.CachedPrimaryBillingGroup(); ok {
		t.Fatalf("expected billingLoaded=false on missing column for session")
	}
	noOIDC := New(&config.Config{
		Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
		Users:  map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}},
		Keys:   []config.Key{{Key: cfgKey, User: "bob", Name: "kb"}},
	})
	if err := noOIDC.UseStore(filepath.Join(t.TempDir(), "no_oidc.db")); err != nil {
		t.Fatalf("noOIDC.UseStore: %v", err)
	}
	t.Cleanup(func() { _ = noOIDC.Close() })
	if _, err := noOIDC.SQLiteStore().DB().Exec(`ALTER TABLE principals RENAME COLUMN primary_billing_group_id TO unavailable_billing_group`); err != nil {
		t.Fatalf("noOIDC rename billing col: %v", err)
	}
	fbNoRow, err := noOIDC.AuthenticateRequestWithBilling(makeReq(cfgKey, ""))
	if err != nil {
		t.Fatalf("config-only no-row fallback failed: %v", err)
	}
	if _, ok := fbNoRow.CachedPrimaryBillingGroup(); ok {
		t.Fatalf("expected billingLoaded=false on missing column for config-only user without principals row")
	}
	if _, err := s.SQLiteStore().DB().Exec(`ALTER TABLE principals RENAME COLUMN unavailable_billing_group TO primary_billing_group_id`); err != nil {
		t.Fatalf("restore billing col: %v", err)
	}
}

func TestReadSpendingBoundariesBatchAndChunking(t *testing.T) {
	ctx := context.Background()
	s := New(&config.Config{})
	if err := s.UseStore(filepath.Join(t.TempDir(), "boundaries.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	db := s.SQLiteStore().DB()
	insert := func(target, raw string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO quota_settings(kind, target, revision, value) VALUES (?, ?, 1, ?)`, subscriptionOnlyKind, target, raw); err != nil {
			t.Fatalf("insert %s: %v", target, err)
		}
	}
	b1, _ := json.Marshal(SpendingBoundary{Owner: "conn-1"})
	b2, _ := json.Marshal(SpendingBoundary{Owner: "conn-2", QualifiedModel: "gpt-x"})
	insert("m-0", string(b1))
	insert("m-205", string(b2))

	names := make([]string, 0, 212)
	for i := 0; i < 210; i++ {
		names = append(names, fmt.Sprintf("m-%d", i))
	}
	names = append(names, "m-0", "") // duplicate and empty
	got, err := ReadSpendingBoundaries(ctx, s.ConfigRepo(), names...)
	if err != nil {
		t.Fatalf("ReadSpendingBoundaries: %v", err)
	}
	if len(got) != 2 || got["m-0"].Owner != "conn-1" || got["m-205"].Owner != "conn-2" || got["m-205"].QualifiedModel != "gpt-x" {
		t.Fatalf("unexpected boundaries: %+v", got)
	}

	// Empty owner must fail closed with ErrStoreUnreadable.
	insert("m-empty-owner", `{}`)
	if _, err := ReadSpendingBoundaries(ctx, s.ConfigRepo(), "m-empty-owner"); !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("empty owner got %v, want ErrStoreUnreadable", err)
	}

	// Corrupt JSON must fail closed.
	insert("m-corrupt", `{not-json`)
	if _, err := ReadSpendingBoundaries(ctx, s.ConfigRepo(), "m-corrupt"); err == nil {
		t.Fatalf("corrupt boundary returned nil error")
	}

	// Closed store must fail closed.
	repo := s.ConfigRepo()
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := ReadSpendingBoundaries(ctx, repo, "m-0"); !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("closed store got %v, want ErrStoreUnreadable", err)
	}
}

func TestStoredAccountSpendingBoundariesAndEdgeCases(t *testing.T) {
	// Direct decode tests for (*StoredAccount).SpendingBoundaries (PostgreSQL path).
	var nilAcct *StoredAccount
	if d, a, err := nilAcct.SpendingBoundaries("m", "slot/a"); err != nil || d.Owner != "" || a.Owner != "" {
		t.Fatalf("nil account: (%+v, %+v, %v)", d, a, err)
	}
	acct := &StoredAccount{
		directRev: 1, directDoc: `{"owner":"conn-d"}`,
		aliasRev: 1, aliasDoc: `{bad`,
	}
	// When asked == publicModel (or empty), aliasDoc must NOT be decoded.
	if d, a, err := acct.SpendingBoundaries("m", "m"); err != nil || d.Owner != "conn-d" || a.Owner != "" {
		t.Fatalf("same model name: (%+v, %+v, %v)", d, a, err)
	}
	if d, a, err := acct.SpendingBoundaries("m", ""); err != nil || d.Owner != "conn-d" || a.Owner != "" {
		t.Fatalf("empty asked: (%+v, %+v, %v)", d, a, err)
	}
	// When asked != publicModel, corrupt aliasDoc must fail closed.
	if _, _, err := acct.SpendingBoundaries("m", "slot/a"); err == nil {
		t.Fatalf("expected error on corrupt aliasDoc")
	}
	// Empty owner must fail closed with ErrStoreUnreadable.
	emptyOwner := &StoredAccount{directRev: 1, directDoc: `{}`}
	if _, _, err := emptyOwner.SpendingBoundaries("m", "m"); !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("empty owner got %v, want ErrStoreUnreadable", err)
	}

	// Corrupt oidc_group_claims JSON must return ErrStoreUnreadable (not ErrUnauthenticated).
	ctx := context.Background()
	s := New(&config.Config{
		OIDC:   &config.OIDC{GroupsClaim: "groups", GroupMap: map[string]string{"g": "eng"}},
		Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
		Users:  map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}},
	})
	if err := s.UseStore(filepath.Join(t.TempDir(), "edge.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if _, err := s.SQLiteStore().DB().Exec(`INSERT INTO oidc_group_claims(user_id, claims_json) VALUES ('bob', '[]')`); err != nil {
		t.Fatalf("seed oidc claims: %v", err)
	}
	if _, err := s.SQLiteStore().DB().Exec(`UPDATE oidc_group_claims SET claims_json = 'not-json' WHERE user_id = 'bob'`); err != nil {
		// SQLite CHECK(json_type(claims_json)='array') may reject invalid JSON; ignore if enforced by schema.
		t.Logf("schema rejected corrupt oidc_group_claims as expected: %v", err)
	} else {
		_, err := s.PrincipalFor("bob")
		if !errors.Is(err, ErrStoreUnreadable) || errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("corrupt oidc_group_claims got %v, want ErrStoreUnreadable", err)
		}
	}

	// >200 non-config groups must fall back cleanly in storedGrantApplies and chunk in hasAnyPersistedGroup.
	if err := s.UpsertGroupSharedPool(ctx, GroupSharedPool{GroupID: "pg-205", Name: "pg-205"}); err != nil {
		t.Fatalf("UpsertGroupSharedPool: %v", err)
	}
	if _, err := s.SetModelGroups("model:managed/many-groups", 0, []string{"pg-205"}); err != nil {
		t.Fatalf("SetModelGroups: %v", err)
	}
	many := make([]string, 0, 210)
	for i := 0; i < 210; i++ {
		many = append(many, fmt.Sprintf("pg-%d", i))
	}
	p := &Principal{User: "u-many", Groups: many}
	if !s.BaseEntitled(p, "model:managed/many-groups") {
		t.Fatalf("BaseEntitled failed with >200 non-config groups")
	}
	if !s.hasAnyPersistedGroup(many) {
		t.Fatalf("hasAnyPersistedGroup failed chunked lookup at index 205")
	}
}
