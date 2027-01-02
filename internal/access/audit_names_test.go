package access

import (
	"context"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestPrincipalNamePrefersAStoredName(t *testing.T) {
	cfg := &config.Config{Users: map[string]config.User{"alice": {Name: "Alice in the file"}, "carol": {Email: "carol@demo.invalid"}, "dave": {}}}
	s := openIdentityTestStore(t, cfg, t.TempDir()+"/access.db")
	for _, row := range [][3]string{{"alice", "Alice Demo", "alice@demo.invalid"}, {"bob", " ", "bob@demo.invalid"}} {
		if _, err := s.activeStore().sql.DB().Exec(`INSERT INTO principals(id,name,email,created_at,updated_at) VALUES(?,?,?,'','')
			ON CONFLICT(id) DO UPDATE SET name=excluded.name, email=excluded.email`, row[0], row[1], row[2]); err != nil {
			t.Fatal(err)
		}
	}
	for user, want := range map[string]string{"alice": "Alice Demo", "bob": "bob@demo.invalid", "carol": "carol@demo.invalid", "nobody": ""} {
		if got, err := s.PrincipalName(t.Context(), user); err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", user, got, err, want)
		}
	}
	// The list of members and a signed-in member have the same names, and the ID without one.
	listed := map[string]string{}
	for _, p := range s.People() {
		listed[p.User] = p.Name
	}
	for user, want := range map[string]string{"alice": "Alice Demo", "bob": "bob@demo.invalid", "carol": "carol@demo.invalid", "dave": "dave"} {
		p, err := s.PrincipalFor(user)
		if err != nil {
			t.Fatal(err)
		}
		if listed[user] != want || p.Name != want {
			t.Errorf("%s: listed as %q, signed in as %q, want %q", user, listed[user], p.Name, want)
		}
	}
	names, err := s.PeopleNames(t.Context())
	if err != nil || len(names) != len(listed) {
		t.Fatalf("PeopleNames = %v, %v, want the %d people of People", names, err, len(listed))
	}
	for _, p := range names {
		if listed[p.User] != p.Name {
			t.Errorf("%s: PeopleNames has %q, People has %q", p.User, p.Name, listed[p.User])
		}
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.PrincipalName(gone, "alice"); err == nil {
		t.Error("a failed lookup is reported as a missing name")
	}
}
