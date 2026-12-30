package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/quota"
)

const poolMessages = `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`

// A route without a price is skipped under a spend limit like any route that
// cannot take the request, so the Messages client is served by the priced Chat
// route instead of being refused because its native route came first.
func TestUnpricedRouteIsSkippedUnderSpendLimit(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	_, unpriced := addPoolDeployment(t, e, "a", messagesAPI, 20, poolReply(messagesAPI))
	priced := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)

	for _, path := range []string{"/v1/messages", "/v1/chat/completions"} {
		w := limitsRequest(t, e, "POST", path, "", "kb", poolMessages, 200)
		row := limitsLedgerEvent(t, e, w)
		if row.Status != "ok" || row.CostPending {
			t.Fatalf("%s: priced route did not serve the request: %+v", path, row)
		}
	}
	if unpriced.Load() != 0 || priced.Load() != 2 {
		t.Fatalf("unpriced route reached %d times, priced route %d times", unpriced.Load(), priced.Load())
	}
}

func TestUnpricedRefusalIsExplainedToTheMember(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	_, unpriced := addPoolDeployment(t, e, "a", messagesAPI, 20, poolReply(messagesAPI))
	_, other := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)

	ids := map[string]bool{}
	for _, path := range []string{"/v1/messages", "/v1/chat/completions"} {
		w := limitsResponse(e, "POST", path, "", "kb", poolMessages)
		if w.Code != 503 || !strings.Contains(w.Body.String(), "unpriced_model") {
			t.Fatalf("%s: want 503 unpriced_model for every protocol, got %d %s", path, w.Code, w.Body)
		}
		row := limitsLedgerEvent(t, e, w)
		var skipped []map[string]any
		if err := json.Unmarshal([]byte(row.SkippedJSON), &skipped); err != nil || row.Status != "denied" || len(skipped) != 2 {
			t.Fatalf("%s: refusal must list both unpriced routes as skipped: %+v", path, row)
		}
		ids[w.Header().Get("X-Tollarch-Request-Id")] = true
	}
	if unpriced.Load() != 0 || other.Load() != 0 {
		t.Fatalf("unpriced routes were called: %d/%d", unpriced.Load(), other.Load())
	}

	var usage struct {
		Recent []map[string]any `json:"recent"`
	}
	if w := limitsResponse(e, "GET", "/portal/api/usage", "bob", "", ""); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &usage) != nil {
		t.Fatalf("member usage: %d %s", w.Code, w.Body)
	}
	found := 0
	for _, row := range usage.Recent {
		if ids[row["request_id"].(string)] {
			found++
			if row["reason"] != "unpriced_model" {
				t.Fatalf("member row lacks the unpriced reason: %v", row)
			}
			if _, leaked := row["error"]; leaked {
				t.Fatalf("member row exposed the internal error: %v", row)
			}
		}
	}
	if found != 2 {
		t.Fatalf("found %d of 2 refused requests in member usage: %+v", found, usage.Recent)
	}
	if memberRefusalReason("denied", quota.ErrNoBound.Error()) != "" || memberRefusalReason("error", quota.ErrUnpriced.Error()) != "" {
		t.Fatal("only a refused unpriced request carries the unpriced reason")
	}
}

func listsPool(t *testing.T, raw []byte, field string) bool {
	t.Helper()
	var body map[string]json.RawMessage
	var models []map[string]any
	if err := json.Unmarshal(raw, &body); err != nil || json.Unmarshal(body[field], &models) != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	for _, m := range models {
		if id, _ := m["id"].(string); id == "pool" || strings.HasSuffix(id, "/pool") {
			return true
		}
		// Gemini lists name a model as "models/<public name>".
		if name, _ := m["name"].(string); name == "models/pool" {
			return true
		}
	}
	return false
}

// Member lists show a model only when the gateway would not refuse it as unpriced.
func TestMemberModelListsHideUnpricedRefusals(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	check := func(step string, want bool) {
		t.Helper()
		portal := limitsResponse(e, "GET", "/portal/api/models", "bob", "", "")
		if portal.Code != 200 {
			t.Fatalf("portal models: %d %s", portal.Code, portal.Body)
		}
		v1 := limitsResponse(e, "GET", "/v1/models", "", "kb", "")
		if v1.Code != 200 {
			t.Fatalf("v1 models: %d %s", v1.Code, v1.Body)
		}
		if got := listsPool(t, portal.Body.Bytes(), "models"); got != want {
			t.Fatalf("%s: /portal/api/models lists pool=%t, want %t: %s", step, got, want, portal.Body)
		}
		if got := listsPool(t, v1.Body.Bytes(), "data"); got != want {
			t.Fatalf("%s: /v1/models lists pool=%t, want %t: %s", step, got, want, v1.Body)
		}
		gemini := limitsResponse(e, "GET", "/v1beta/models", "", "kb", "")
		if gemini.Code != 200 {
			t.Fatalf("gemini models: %d %s", gemini.Code, gemini.Body)
		}
		if got := listsPool(t, gemini.Body.Bytes(), "models"); got != want {
			t.Fatalf("%s: /v1beta/models lists pool=%t, want %t: %s", step, got, want, gemini.Body)
		}
	}
	check("no spend limit: unpriced calls are allowed and stay pending", true)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	check("spend limit and no price", false)
	limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", poolMessages)
	modelPath := "/admin/api/limits/models/managed/pool"
	limitsRequest(t, e, "PUT", modelPath, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	check("model exempt from limits", true)
	limitsRequest(t, e, "PUT", modelPath, "alice", "", `{"revision":1,"quota_exempt":false}`, 200)
	check("exemption removed", false)
	pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	check("one priced route", true)
}

// Every kind of spend limit needs a price, not only the limits of a member. A
// list hides an unpriced model exactly when a call would be refused for it.
func TestUnpricedModelsAreListedExactlyWhenTheyCanBeCalled(t *testing.T) {
	t.Parallel()
	shared := func(enabled bool, currency string) string {
		return fmt.Sprintf(`{"shared_pool_enabled":%t,"shared_pool_monthly_micros":300000000,"shared_pool_currency":%q}`, enabled, currency)
	}
	for _, tc := range []struct {
		name, pool, key string
		hidden          bool
	}{
		{name: "no limit"},
		{name: "a shared amount", pool: shared(true, "USD"), hidden: true},
		{name: "a shared amount that is off", pool: shared(false, "USD")},
		{name: "a key with an amount", key: `{"name":"capped","sub_budget_micros":300000000}`, hidden: true},
		{name: "a key without an amount", key: `{"name":"free"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
			limitsRequest(t, e, "PUT", "/admin/api/slots", "alice", "", `{"name":"team/fixed","primary_model":"pool","revision":0}`, 200)
			key := "kb"
			if tc.pool != "" {
				limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", tc.pool, 200)
			}
			if tc.key != "" {
				var issued struct{ Key string }
				w := limitsRequest(t, e, "POST", "/portal/api/keys", "bob", "", tc.key, 201)
				if err := json.Unmarshal(w.Body.Bytes(), &issued); err != nil || issued.Key == "" {
					t.Fatalf("create a key: %v %s", err, w.Body)
				}
				key = issued.Key
			}
			call := limitsResponse(e, "POST", "/v1/chat/completions", "", key, poolMessages)
			if refused := call.Code == 503 && strings.Contains(call.Body.String(), "unpriced_model"); refused != tc.hidden {
				t.Fatalf("the call: %d %s", call.Code, call.Body)
			}
			check := func(path, field, user, key string) {
				t.Helper()
				w := limitsResponse(e, "GET", path, user, key, "")
				if w.Code != 200 {
					t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
				}
				if model, fixed := listsPool(t, w.Body.Bytes(), field), strings.Contains(w.Body.String(), "team/fixed"); model == tc.hidden || fixed == tc.hidden {
					t.Errorf("%s lists the model=%t and its fixed name=%t, want %t: %s", path, model, fixed, !tc.hidden, w.Body)
				}
			}
			check("/v1/models", "data", "", key)
			if tc.key == "" { // the console shows what the member can call, not one key
				check("/portal/api/models", "models", "bob", "")
			}
		})
	}
}
