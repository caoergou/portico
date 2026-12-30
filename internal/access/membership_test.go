package access

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func groupMembers(t *testing.T, s *Service, group string) []string {
	t.Helper()
	for _, g := range s.GroupList() {
		if g.Name == group {
			return g.Members
		}
	}
	t.Fatalf("group %s is not listed", group)
	return nil
}

func sharedLimitMembers(s *Service, group string) (members []string, err error) {
	err = s.QuotaRepo().WithQuotaTx(context.Background(), func(tx QuotaTx) error {
		members, err = tx.ResolveGroupMemberIDs(context.Background(), group, "")
		return err
	})
	return members, err
}

// Requests, the member list, group counts and shared limits must name the same people.
func TestGroupMembershipHasOneAnswer(t *testing.T) {
	cfg := identitySyncConfig()
	s := openIdentityTestStore(t, cfg, filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := context.Background()
	sync := func(user string, claims ...string) {
		t.Helper()
		if ok, err := s.SyncOIDCIdentity(ctx, user, "", "", nil, append([]string{}, claims...), "test-request"); !ok || err != nil {
			t.Fatalf("sync %s = %v, %v", user, ok, err)
		}
	}
	check := func(step, group string, want ...string) {
		t.Helper()
		want = append([]string{}, want...)
		if got := groupMembers(t, s, group); !slices.Equal(got, want) {
			t.Errorf("%s: %s lists %v, want %v", step, group, got, want)
		}
		if got, err := sharedLimitMembers(s, group); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: the shared limit of %s counts %v (%v), want %v", step, group, got, err, want)
		}
		for _, p := range s.People() {
			in := slices.Contains(want, p.User)
			request, err := s.keyPrincipal(p.User, "")
			if err != nil {
				t.Fatalf("%s: %s: %v", step, p.User, err)
			}
			if slices.Contains(p.Groups, group) != in || slices.Contains(request.Groups, group) != in {
				t.Errorf("%s: %s has groups %v in the list and %v in requests", step, p.User, p.Groups, request.Groups)
			}
		}
	}

	sync("erin", "employee")
	sync("manual-user", "project") // already in pilot through the configuration file
	check("sign-in", "staff", "erin")
	check("both sources", "pilot", "manual-user")
	for _, p := range s.People() {
		want := map[string][]string{"staff": {MembershipSignIn}}
		if p.User == "manual-user" {
			want = map[string][]string{"pilot": {MembershipSignIn, MembershipManual}}
		}
		for group, sources := range want {
			if !slices.Equal(p.GroupSources[group], sources) {
				t.Errorf("%s joins %s by %v, want %v", p.User, group, p.GroupSources[group], sources)
			}
		}
	}

	cfg.OIDC.GroupMap["employee"] = "members"
	check("mapping changed", "staff")
	check("mapping changed", "members", "erin")
	cfg.OIDC.GroupMap["employee"] = "staff"

	sync("manual-user")
	check("claim removed", "pilot", "manual-user")
	sync("erin", "project")
	check("claim replaced", "staff")
}

func TestGroupEditKeepsSignInMembershipsOutOfManualOnes(t *testing.T) {
	cfg := identitySyncConfig()
	s := openIdentityTestStore(t, cfg, filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := context.Background()
	if _, err := s.SyncOIDCIdentity(ctx, "erin", "", "", nil, []string{"employee"}, "r"); err != nil {
		t.Fatal(err)
	}
	// The console sends the complete list when it adds one person.
	if err := s.SetGroupMembersBatch(ctx, "staff", []string{"erin", "manual-user"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGroupMembersBatch(ctx, "staff", []string{"manual-user"}); !errors.Is(err, ErrSignInMembership) {
		t.Fatalf("removing a sign-in member = %v", err)
	}
	if got := groupMembers(t, s, "staff"); !slices.Equal(got, []string{"erin", "manual-user"}) {
		t.Fatalf("members = %v", got)
	}
	if _, err := s.SyncOIDCIdentity(ctx, "erin", "", "", nil, []string{}, "r"); err != nil {
		t.Fatal(err)
	}
	if got := groupMembers(t, s, "staff"); !slices.Equal(got, []string{"manual-user"}) {
		t.Fatalf("the identity provider removed erin, members = %v", got)
	}
}

func TestUnreadableClaimsAreReported(t *testing.T) {
	s := openIdentityTestStore(t, identitySyncConfig(), filepath.Join(t.TempDir(), "tollarch.db"))
	ctx := context.Background()
	if _, err := s.SyncOIDCIdentity(ctx, "erin", "", "", nil, []string{"employee"}, "r"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SQLiteStore().DB().Exec(`UPDATE oidc_group_claims SET claims_json = '[1]' WHERE user_id = 'erin'`); err != nil {
		t.Fatal(err)
	}
	for _, p := range s.People() {
		if p.GroupsUnknown != (p.User == "erin") {
			t.Errorf("%s: groups unknown = %v", p.User, p.GroupsUnknown)
		}
	}
	for _, g := range s.GroupList() {
		if g.MembersUnknown != 1 {
			t.Errorf("%s: unknown members = %d", g.Name, g.MembersUnknown)
		}
	}
	if members, err := sharedLimitMembers(s, "staff"); err == nil {
		t.Fatalf("the shared limit counted %v as complete", members)
	}
}

func TestGroupListNamesHowPeopleJoin(t *testing.T) {
	cfg := identitySyncConfig()
	cfg.OIDC.GroupMap["contractor"] = "staff"
	for _, g := range New(cfg).GroupList() {
		want := map[string][]string{"staff": {"contractor", "employee"}, "pilot": {"project"}, "members": {"default-team"}}[g.Name]
		if g.Source != "config" || !slices.Equal(g.JoinedBy, want) {
			t.Errorf("%s: source %q, joined by %v, want %v", g.Name, g.Source, g.JoinedBy, want)
		}
	}
	cfg.OIDC = &config.OIDC{GroupMap: cfg.OIDC.GroupMap}
	for _, g := range New(cfg).GroupList() {
		if len(g.JoinedBy) != 0 {
			t.Errorf("%s joins by %v with group sync off", g.Name, g.JoinedBy)
		}
	}
}
