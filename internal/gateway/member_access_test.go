package gateway

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

func modelsOf(t *testing.T, e *env, user string) memberModels {
	t.Helper()
	var out memberModels
	if err := json.Unmarshal(limitsRequest(t, e, "GET", "/admin/api/people/"+user+"/models", "alice", "", "", 200).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMemberModels(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "test-upstream-only")
	onBothStores(t, func(t *testing.T, e *env) {
		for _, name := range []string{"team-chat", "team-code"} {
			c := testChannel("http://127.0.0.1:1")
			c.ID, c.PublicModel = name, name
			if _, err := e.g.saveChannel(c, true); err != nil {
				t.Fatal(err)
			}
		}
		const chat, code = "managed/team-chat", "managed/team-code"
		all := []string{chat, code, "mock/echo", "mockb/echo"}
		e.g.Cfg.Groups["one"] = config.Group{Allow: []string{"model:mock/*"}}
		e.g.Cfg.Groups["two"] = config.Group{Allow: []string{"model:mock/echo"}}
		if _, err := e.g.Access.SetModelGroups("model:"+chat, 0, []string{"one", "two"}); err != nil {
			t.Fatal(err)
		}
		grant := func(user, capability string) {
			t.Helper()
			r, err := e.g.Access.RequestAccess(user, capability, "work")
			if err == nil {
				_, err = decideAccess(e, r.ID, true, "alice", "")
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		exec := func(query string) {
			t.Helper()
			if _, err := e.g.Access.SQLiteStore().DB().Exec(query); err != nil {
				t.Fatal(err)
			}
		}
		groups := func(names ...string) access.Reach { return access.Reach{Groups: append([]string{}, names...)} }
		personal := access.Reach{Groups: []string{}, Grant: true}
		for _, tc := range []struct {
			user    string
			groups  []string
			grants  []string
			prepare func()
			want    map[string]access.Reach
		}{
			{user: "in-one", groups: []string{"one"}, want: map[string]access.Reach{chat: groups("one"), "mock/echo": groups("one")}},
			{user: "in-both", groups: []string{"one", "two"}, want: map[string]access.Reach{chat: groups("one", "two"), "mock/echo": groups("one", "two")}},
			{user: "granted", grants: []string{"model:" + code}, want: map[string]access.Reach{code: personal}},
			{user: "granted-twice", groups: []string{"two"}, grants: []string{"model:" + chat}, want: map[string]access.Reach{chat: {Groups: []string{"two"}, Grant: true}, "mock/echo": groups("two")}},
			{user: "nothing", want: map[string]access.Reach{}},
			{user: "boss", groups: []string{"admins"}, want: map[string]access.Reach{chat: groups("admins"), code: groups("admins"), "mock/echo": groups("admins"), "mockb/echo": groups("admins")}},
			// Named by the sign-in settings, without an administrators group.
			{user: "subject", groups: []string{"two"}, prepare: func() { e.g.Cfg.OIDC = &config.OIDC{UserClaim: "sub", AdminSubject: "subject"} },
				want: map[string]access.Reach{chat: {Groups: []string{"two"}, Administrator: true}, code: {Groups: []string{}, Administrator: true}, "mock/echo": groups("two")}},
		} {
			t.Run(tc.user, func(t *testing.T) {
				// A person is added with a group, and can lose it later.
				start := tc.groups
				if len(start) == 0 {
					start = []string{"two"}
				}
				if ok, err := e.g.Access.EnsureUser(tc.user, "", "", start); !ok || err != nil {
					t.Fatal(ok, err)
				}
				if len(tc.groups) == 0 {
					exec(`UPDATE principals SET groups_json='[]' WHERE id='` + tc.user + `'`)
				}
				for _, capability := range tc.grants {
					grant(tc.user, capability)
				}
				if tc.prepare != nil {
					before := e.g.Cfg.OIDC
					tc.prepare()
					defer func() { e.g.Cfg.OIDC = before }()
				}
				answer := modelsOf(t, e, tc.user)
				got := map[string]access.Reach{}
				for _, m := range answer.Models {
					got[m.ID] = m.Reach
				}
				if answer.Disabled || answer.GroupsUnknown || !maps.EqualFunc(got, tc.want, func(a, b access.Reach) bool {
					return slices.Equal(a.Groups, b.Groups) && a.Grant == b.Grant && a.Administrator == b.Administrator
				}) {
					t.Fatalf("got %+v", answer)
				}
				// A request goes through this check, so the answer must say the same for every model.
				key, _, err := e.g.Access.CreateKey(tc.user, "check")
				if err != nil {
					t.Fatal(err)
				}
				p, err := e.g.Access.Authenticate(key)
				if err != nil {
					t.Fatal(err)
				}
				for _, id := range all {
					if _, listed := got[id]; listed != e.g.Access.BaseEntitled(p, "model:"+id) {
						t.Errorf("%s: listed %v, enforcement says otherwise", id, listed)
					}
				}
			})
		}

		t.Run("disabled", func(t *testing.T) {
			if _, _, err := e.g.Access.Offboard(t.Context(), "in-one", access.AuditEvent{}); err != nil {
				t.Fatal(err)
			}
			if got := modelsOf(t, e, "in-one"); !got.Disabled || got.Models == nil || len(got.Models) != 0 {
				t.Fatalf("got %+v", got)
			}
		})
		t.Run("groups unknown", func(t *testing.T) {
			grant("in-both", "model:"+code)
			exec(`UPDATE principals SET groups_json='{' WHERE id='in-both'`)
			if got := modelsOf(t, e, "in-both"); !got.GroupsUnknown || len(got.Models) != 1 || got.Models[0].ID != code || !got.Models[0].Grant {
				t.Fatalf("got %+v", got)
			}
		})
		t.Run("refusals", func(t *testing.T) {
			limitsRequest(t, e, "GET", "/admin/api/people/nobody/models", "alice", "", "", 404)
			limitsRequest(t, e, "GET", "/admin/api/people/bob/models", "bob", "", "", 403)
			limitsRequest(t, e, "GET", "/admin/api/people/bob/models", "", "ka", "", 403)
			limitsRequest(t, e, "GET", "/admin/api/people/bob/models", "", "", "", 401)
		})
		for _, table := range []string{"capability_grants", "model_group_policies"} {
			t.Run(table+" unreadable", func(t *testing.T) {
				exec(`ALTER TABLE ` + table + ` RENAME TO away`)
				defer exec(`ALTER TABLE away RENAME TO ` + table)
				limitsRequest(t, e, "GET", "/admin/api/people/granted/models", "alice", "", "", 503)
			})
		}
	})
}
