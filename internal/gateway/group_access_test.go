package gateway

import (
	"encoding/json"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

const entitlementsPath = "/admin/api/entitlements"

type entitlementsAnswer struct {
	Groups           []groupView       `json:"groups"`
	ConfiguredModels []configuredModel `json:"configured_models"`
}

func entitlements(t *testing.T, e *env) entitlementsAnswer {
	t.Helper()
	status, _, raw := e.do("GET", entitlementsPath, "ka", nil)
	var out entitlementsAnswer
	if err := json.Unmarshal([]byte(raw), &out); status != 200 || err != nil {
		t.Fatalf("entitlements: %d %v %s", status, err, raw)
	}
	return out
}

func TestGroupAccess(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "test-upstream-only")
	e := setup(t)
	for _, name := range []string{"team-code", "team-chat"} {
		c := testChannel("http://127.0.0.1:1")
		c.ID, c.PublicModel = name, name
		if _, err := e.g.saveChannel(c, true); err != nil {
			t.Fatal(err)
		}
	}
	managed := []string{"managed/team-chat", "managed/team-code"}
	configured := []string{"mock/echo", "mockb/echo"}
	all := append(slices.Clone(managed), configured...)
	for name, tc := range map[string]struct {
		admin     bool
		allow     []string
		grant     []string // issued in the portal
		all       bool
		providers []string
		models    []string
		patterns  []string
		other     []string
	}{
		"everything":        {allow: []string{"*"}, all: true, providers: []string{"managed", "mock", "mockb"}, models: all, other: []string{"*"}},
		"all models":        {allow: []string{"model:*"}, all: true, providers: []string{"managed", "mock", "mockb"}, models: all},
		"no such provider":  {allow: []string{"model:upstream/*"}, patterns: []string{"upstream/*"}},
		"managed":           {allow: []string{"model:managed/*"}, providers: []string{"managed"}, models: managed},
		"named provider":    {allow: []string{"model:mock/*"}, providers: []string{"mock"}, models: []string{"mock/echo"}},
		"one configured":    {allow: []string{"model:mock/echo"}, models: []string{"mock/echo"}},
		"one managed":       {grant: []string{"team-code"}, models: []string{"managed/team-code"}},
		"part of a name":    {allow: []string{"model:managed/*-chat"}, patterns: []string{"managed/*-chat"}, models: []string{"managed/team-chat"}},
		"one of each":       {allow: []string{"model:mock/*", "model:managed/team-chat", "tool:web-search", "mcp:*"}, grant: []string{"team-code"}, providers: []string{"mock"}, models: append(slices.Clone(managed), "mock/echo"), other: []string{"tool:web-search", "mcp:*"}},
		"later models only": {allow: []string{"model:managed/gpt-*", "model:managed/gpt-*"}, patterns: []string{"managed/gpt-*"}},
		"covered pattern":   {allow: []string{"model:mock/*", "model:mock/e*"}, providers: []string{"mock"}, models: []string{"mock/echo"}},
		"none":              {},
		"removed model":     {allow: []string{"model:mock/gone"}, grant: []string{"gone"}},
		"granted twice":     {allow: []string{"model:managed/team-chat"}, grant: []string{"team-chat"}, models: []string{"managed/team-chat"}},
		"administrator":     {admin: true, providers: []string{"managed"}, models: managed},
	} {
		t.Run(name, func(t *testing.T) {
			e.g.Cfg.Groups["case"] = config.Group{Admin: tc.admin, Allow: tc.allow}
			for _, model := range tc.grant {
				if _, err := e.g.Access.SetModelGroups("model:managed/"+model, e.g.Access.ModelGroups("model:managed/"+model).Revision, []string{"case"}); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if _, err := e.g.Access.SetModelGroups("model:managed/"+model, e.g.Access.ModelGroups("model:managed/"+model).Revision, nil); err != nil {
						t.Fatal(err)
					}
				}()
			}
			groups := entitlements(t, e).Groups
			got := groups[slices.IndexFunc(groups, func(g groupView) bool { return g.Name == "case" })].Access
			providers := []string{}
			for _, p := range got.Providers {
				providers = append(providers, p.ID)
			}
			slices.Sort(providers)
			slices.Sort(got.Models)
			slices.Sort(tc.models)
			if got.AllModels != tc.all || !slices.Equal(providers, tc.providers) || !slices.Equal(got.Models, tc.models) || !slices.Equal(got.Other, tc.other) || !slices.Equal(got.Patterns, tc.patterns) {
				t.Fatalf("got %+v", got)
			}
			for _, id := range all {
				byFile := false
				for _, pattern := range tc.allow {
					ok, _ := path.Match(strings.TrimPrefix(pattern, "model:"), id)
					byFile = byFile || ok || pattern == "*" || pattern == "model:*"
				}
				if slices.Contains(got.Configured, id) != byFile {
					t.Errorf("%s: from the configuration file %v, answer %v", id, byFile, got.Configured)
				}
			}
			// A request goes through this check, so the answer must say the same for every model.
			member := &access.Principal{User: "someone", Groups: []string{"case"}}
			for _, id := range all {
				if enforced := e.g.Access.BaseEntitled(member, "model:"+id); enforced != slices.Contains(got.Models, id) {
					t.Errorf("%s: enforcement says %v", id, enforced)
				}
			}
			for _, p := range []string{"managed", "mock", "mockb"} {
				if enforced := e.g.Access.BaseEntitled(member, "model:"+p+"/added-later"); enforced != slices.Contains(providers, p) {
					t.Errorf("a later model of %s: enforcement says %v", p, enforced)
				}
			}
		})
	}
}

func TestConfiguredModels(t *testing.T) {
	out := entitlements(t, setup(t)).ConfiguredModels
	if len(out) != 2 || out[0].PublicModel != "mock/echo" && out[1].PublicModel != "mock/echo" {
		t.Fatalf("got %+v", out)
	}
	for _, m := range out {
		if m.PublicModel == "mockb/echo" {
			if m.Price != nil {
				t.Errorf("a model without a price has %+v", m.Price)
			}
		} else if m.Price == nil || m.Price.Currency != "USD" || *m.Price.Input != 1 || *m.Price.Output != 2 || m.Price.CacheRead != nil {
			t.Errorf("price: %+v", m.Price)
		}
	}
}

// What a member of only one group has, period by period.
func TestGroupMemberLimits(t *testing.T) {
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":30000000},{"period":"weekly","currency":"USD","amount":10000000}]}`, 200)
	limitsRequest(t, e, "PUT", limitsGroup+"design", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)
	_, body, raw := e.do("GET", entitlementsPath, "ka", nil)
	got := map[string]any{}
	for _, g := range body["groups"].([]any) {
		got[g.(map[string]any)["name"].(string)] = g.(map[string]any)["member_limits"]
	}
	limit := func(layer, period string, amount float64) any {
		return map[string]any{"layer": layer, "period": period, "currency": "USD", "amount": amount}
	}
	for group, want := range map[string][]any{
		"design": {limit("group", "monthly", 50e6), limit("everyone", "weekly", 10e6)},
		"eng":    {limit("everyone", "monthly", 30e6), limit("everyone", "weekly", 10e6)},
	} {
		if !reflect.DeepEqual(got[group], want) {
			t.Errorf("%s: got %v in %s", group, got[group], raw)
		}
	}
}

func TestGroupAccessUnreadIsAnError(t *testing.T) {
	e := setup(t)
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`ALTER TABLE model_group_policies RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	if status, _, raw := e.do("GET", entitlementsPath, "ka", nil); status < 500 {
		t.Fatalf("unread grants answered %d %s", status, raw)
	}
}
