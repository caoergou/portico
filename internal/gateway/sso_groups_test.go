package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestSignInGroupsCountEverywhere(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { signInGroupsCountEverywhere(t, limitsFixture(t)) })
	t.Run("postgres", func(t *testing.T) { signInGroupsCountEverywhere(t, postgresFixture(t, postgresTestDSN(t))) })
}

func signInGroupsCountEverywhere(t *testing.T, e *env) {
	started, release := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 0 && body.Messages[0].Content == "wait" {
			close(started)
			<-release
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer upstream.Close()

	e.g.Cfg.OIDC = &config.OIDC{UserClaim: "preferred_username", GroupsClaim: "groups", GroupMap: map[string]string{"employee": "staff"}}
	e.g.Cfg.Groups["staff"] = config.Group{Budget: map[string]float64{"USD": 5}}
	keys := map[string]string{}
	for _, user := range []string{"erin", "frank"} {
		if ok, err := e.g.Access.SyncOIDCIdentity(context.Background(), user, "", "", nil, []string{"employee"}, "r"); !ok || err != nil {
			t.Fatalf("sign in %s: %v, %v", user, ok, err)
		}
		key, _, err := e.g.Access.CreateKey(user, "laptop")
		if err != nil {
			t.Fatal(err)
		}
		keys[user] = key
	}
	in, out := int64(8_000_000), int64(10_000_000)
	ch := Channel{ID: "dep", Name: "dep", Protocol: string(chatAPI), BaseURL: upstream.URL + "/v1", PublicModel: "pro", UpstreamModel: "up", Enabled: true,
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out}}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create channel: %d %s", code, raw)
	}
	limitsRequest(t, e, "PUT", "/admin/api/model-access/pro", "alice", "", `{"groups":["staff"],"revision":0}`, http.StatusOK)
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/staff", "alice", "", `{"name":"Staff","shared_pool_enabled":true,"shared_pool_daily_micros":1300}`, http.StatusOK)

	call := func(user, prompt string) int {
		return limitsResponse(e, "POST", "/v1/chat/completions", "", keys[user],
			fmt.Sprintf(`{"model":"pro","max_tokens":10,"messages":[{"role":"user","content":%q}]}`, prompt)).Code
	}
	// One small call reserves about 700 of the 1300 the group shares and settles at 180.
	running := make(chan int, 1)
	go func() { running <- call("erin", "wait") }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the first request did not reach the provider")
	}
	held := call("frank", "hi")
	close(release)
	if code := <-running; code != http.StatusOK || held != http.StatusPaymentRequired {
		t.Fatalf("erin = %d; frank while erin's amount is held = %d, want 402", code, held)
	}
	for range 3 {
		if code := call("erin", "hi"); code != http.StatusOK {
			t.Fatalf("erin within the shared limit = %d", code)
		}
	}
	if code := call("frank", "hi"); code != http.StatusPaymentRequired {
		t.Fatalf("frank after erin spent the shared limit = %d, want 402", code)
	}

	e.g.Cfg.Groups["staff"] = config.Group{Budget: map[string]float64{"USD": 0.0008}} // erin spent 0.00072
	var people struct {
		People []struct {
			User          string              `json:"user"`
			Groups        []string            `json:"groups"`
			GroupSources  map[string][]string `json:"group_sources"`
			MonthlyBudget map[string]float64  `json:"monthly_budget"`
		} `json:"people"`
	}
	decode := func(path string, v any) {
		t.Helper()
		w := limitsResponse(e, "GET", path, "alice", "", "")
		if err := json.Unmarshal(w.Body.Bytes(), v); err != nil || w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, %v", path, w.Code, err)
		}
	}
	decode("/admin/api/people", &people)
	seen := 0
	for _, p := range people.People {
		if keys[p.User] == "" {
			continue
		}
		seen++
		if !slices.Equal(p.Groups, []string{"staff"}) || !slices.Equal(p.GroupSources["staff"], []string{access.MembershipSignIn}) || p.MonthlyBudget["USD"] != 0.0008 {
			t.Errorf("member row = %+v", p)
		}
	}
	if seen != 2 {
		t.Errorf("listed %d signed-in members", seen)
	}
	var overview struct {
		ByGroup []struct {
			Group  string `json:"group"`
			People int    `json:"people"`
			Calls  int    `json:"calls"`
		} `json:"by_group"`
		Budget struct {
			Near []struct {
				User string `json:"user"`
			} `json:"near_budget"`
		} `json:"budget"`
	}
	decode("/admin/api/overview", &overview)
	if len(overview.Budget.Near) != 1 || overview.Budget.Near[0].User != "erin" {
		t.Errorf("near budget = %+v", overview.Budget.Near)
	}
	for _, g := range overview.ByGroup {
		if g.Group == "staff" && (g.People != 2 || g.Calls == 0) {
			t.Errorf("staff on the overview = %+v", g)
		}
	}
	limitsRequest(t, e, "PUT", "/admin/api/groups/staff/members", "alice", "", `{"members":["erin","frank","bob"]}`, http.StatusOK)
	limitsRequest(t, e, "PUT", "/admin/api/groups/staff/members", "alice", "", `{"members":["bob"]}`, http.StatusBadRequest)
}

func TestAllMembersMeansEveryMember(t *testing.T) {
	off := time.Now()
	in, out := access.Person{User: "in", Groups: []string{"staff"}}, access.Person{User: "out"}
	for name, tc := range map[string]struct {
		people []access.Person
		want   bool
	}{
		"everyone is in the only group": {[]access.Person{in}, true},
		"someone is outside it":         {[]access.Person{in, out}, false},
		"only a disabled person is out": {[]access.Person{in, {User: "gone", Disabled: &off}}, true},
		"someone's groups are unknown":  {[]access.Person{in, {User: "x", Groups: []string{"staff"}, GroupsUnknown: true}}, false},
		"nobody has joined":             {nil, false},
	} {
		if got := everyMemberIn(tc.people, []string{"staff"}); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
