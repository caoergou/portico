package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

func TestDemoTourWindow(t *testing.T) {
	for day := 1; day <= 8; day++ {
		for _, hour := range []int{0, 12, 23} {
			h := demoRows(t, time.Date(2027, 1, day, hour, 59, 0, 0, time.UTC))
			for offset := -8; offset <= 14; offset++ {
				for _, elapsed := range []int{0, 12, 24} {
					visit := h.now.Add(time.Duration(elapsed) * time.Hour).In(time.FixedZone("", offset*3600))
					from := time.Date(visit.Year(), visit.Month(), visit.Day()-6, 0, 0, 0, 0, visit.Location())
					var refused, switched bool
					for _, r := range h.rows {
						if r.Time.Before(from) {
							continue
						}
						refused = refused || r.User == reportID && r.Status == "denied"
						switched = switched || r.User == "alex" && r.RequestedModel == "demo-qwen4-max" && len(r.Attempts) == 2 && r.Attempts[0].HTTPStatus == 401 && r.Attempts[1].HTTPStatus == 200
					}
					if !refused || !switched {
						t.Errorf("start %v visit %v: refused=%t switched=%t", h.now, visit, refused, switched)
					}
				}
			}
		}
	}
}

func TestDemoFirstRoute(t *testing.T) {
	ctx := t.Context()
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	store, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", demoStarts["working day"])
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := store.ListChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := store.QueryAuditEvents(ctx, access.AuditQuery{Action: "supplier.disable"})
	if err != nil || len(disabled) != 1 {
		t.Fatalf("route changes %v: %v", disabled, err)
	}
	groups := map[string][]string{}
	for _, m := range demoModels {
		var raw string
		if err := store.DB().QueryRowContext(ctx, "SELECT groups_json FROM model_group_policies WHERE capability=?", "model:managed/"+m.public).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var allowed []string
		if err := json.Unmarshal([]byte(raw), &allowed); err != nil {
			t.Fatal(err)
		}
		groups[m.public] = allowed
	}
	for _, r := range h.rows {
		if len(r.Attempts) == 0 {
			continue
		}
		first := r.Attempts[0]
		if r.Capability == access.WebSearch {
			if first.Plugin != demoSearch().ID || first.ConnectionID != "" || first.DeploymentID != "" || demoPerson(r.User).team() != "data" {
				t.Fatal(r)
			}
			continue
		}
		model := demoModelNamed(r.RequestedModel)
		if !slices.Contains(groups[model.public], demoPerson(r.User).team()) {
			t.Fatalf("%s cannot use %s", r.User, model.public)
		}
		best, chosen := -1, -1
		for _, account := range accounts {
			for _, m := range account.Deployments {
				wasOn := account.ID == disabled[0].TargetID && r.Time.Before(disabled[0].CreatedAt)
				if m.PublicModel != model.public || !m.Enabled && !wasOn || m.CreatedAt.After(r.Time) {
					continue
				}
				priority := int(m.Priority)
				best = max(best, priority)
				if m.ID == first.DeploymentID && account.ID == first.ConnectionID {
					chosen = priority
				}
			}
		}
		if chosen < 0 || chosen != best {
			t.Errorf("%s: %s priority %d, best %d", r.RequestID, first.ConnectionID, chosen, best)
		}
	}
}

func TestDemoGuardrailMarks(t *testing.T) {
	for _, r := range demoRows(t, demoStarts["working day"]).rows {
		for _, a := range r.Attempts {
			if r.Capability == access.WebSearch {
				if len(a.Warnings) > 0 {
					t.Fatal(a.Warnings)
				}
				continue
			}
			if len(a.Warnings) != 1 || (a.Warnings[0] != "guardrail:redact_restore:0" && a.Warnings[0] != "guardrail:redact_restore:1:GITHUB_TOKEN=1") {
				t.Fatal(r.RequestID, a.Warnings)
			}
		}
	}
}

func TestDemoMatchesHandlers(t *testing.T) {
	base, login := startDemo(t)
	alice, bob, carol := login("alice"), login("bob"), login("carol")
	send := func(c *http.Client, method, path, body string, into any) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", base)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s: %s", path, resp.Status)
		}
		if into != nil {
			if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
				t.Fatal(err)
			}
		}
	}
	admin := func(method, path, body string) { t.Helper(); send(alice, method, "/admin/api/"+path, body, nil) }
	events := func() []access.AuditEvent {
		var out struct{ Events []access.AuditEvent }
		getJSON(t, alice, base+"/admin/api/audit?kind=config&limit=100", &out)
		return out.Events
	}
	seed := events()
	var account access.ServiceAccount
	send(alice, "POST", "/admin/api/service-accounts", `{"revision":0,"name":"Weekly report","owner":"alice","groups":["data"]}`, &account)
	admin("POST", "service-accounts/"+account.ID+"/keys", `{"revision":1,"name":"report-job"}`)
	var pool struct {
		Revision int64
		Monthly  int64 `json:"shared_pool_monthly_micros"`
	}
	getJSON(t, alice, base+"/admin/api/budget-pools/data", &pool)
	amount := pool.Monthly
	getJSON(t, alice, base+"/admin/api/budget-pools/product", &pool)
	admin("PUT", "budget-pools/product", fmt.Sprintf(`{"revision":%d,"shared_pool_enabled":true,"shared_pool_monthly_micros":%d}`, pool.Revision, amount))
	admin("PUT", "limits/members/yuki/pause", `{"revision":0,"paused":true}`)
	var limits struct{ Limits json.RawMessage }
	getJSON(t, alice, base+"/admin/api/limits/members/carol", &limits)
	admin("PUT", "limits/members/lena", fmt.Sprintf(`{"revision":0,"limits":%s}`, limits.Limits))
	admin("PUT", "limits/groups/data", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":50000000}]}`)
	admin("PUT", "limits/groups/admins", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":30000000}]}`)
	admin("POST", "people/yuki/keys/key-demo-yuki/revoke", "{}")
	admin("POST", "people/yuki/offboard", "{}")
	send(bob, "POST", "/portal/api/keys", `{"name":"workshop-copy","sub_budget_micros":10000000}`, nil)
	admin("PUT", "suppliers", `{"routes":[{"id":"dep-reserve","revision":1}],"enabled":true}`)
	admin("PUT", "suppliers", `{"routes":[{"id":"dep-reserve","revision":2}],"enabled":false}`)
	var requests struct{ Requests []access.Request }
	getJSON(t, alice, base+"/admin/api/requests", &requests)
	for _, r := range requests.Requests {
		if r.Status == "pending" {
			admin("POST", "requests/"+r.ID, `{"approve":false,"note":"Use the smaller model for summaries."}`)
		}
	}
	var request access.Request
	send(carol, "POST", "/portal/api/requests", `{"capability":"model:managed/demo-gpt-6-2-sol","reason":"Compare models"}`, &request)
	admin("POST", "requests/"+request.ID, `{"approve":true}`)
	var list struct{ Rows []meter.Row }
	getJSON(t, alice, base+"/admin/api/audit?user=bob&limit=100&from="+time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly), &list)
	for _, r := range list.Rows {
		if r.Status == "aborted" {
			admin("POST", "sessions/"+r.SessionKeyHash+"/pause", `{"minutes":1440,"revision":0}`)
			break
		}
	}
	live := events()
	if len(live)-len(seed) != 15 {
		t.Fatalf("handler events: %d", len(live)-len(seed))
	}
	live = live[:len(live)-len(seed)]
	// A personal key is always created by its owner. Compare that role
	// across users, and the exact actor for all administrator actions.
	match := func(e, w access.AuditEvent) bool {
		if e.Action != w.Action || e.TargetKind != w.TargetKind || e.AuthMethod != w.AuthMethod || !slices.Equal(e.ChangedFields, w.ChangedFields) {
			return false
		}
		if e.Action == "person.key.create" {
			if e.Actor != e.TargetID || w.Actor != w.TargetID {
				return false
			}
		} else if e.Actor != w.Actor {
			return false
		}
		if e.Action == "supplier.disable" && e.TargetID != w.TargetID {
			return false
		}
		if strings.HasPrefix(e.Action, "person.key.") || e.Action == "service_account.key.issue" {
			if len(e.Changes) != 1 || len(w.Changes) != 1 {
				return false
			}
			a, b := e.Changes[0], w.Changes[0]
			// Names and generated prefixes differ for the two sets of keys.
			name, prefix := e.TargetID+"-laptop", "tla_demo_"+e.TargetID+"_"
			if slices.Contains([]string{"alice", "bob", "carol"}, e.TargetID) {
				prefix = "pk-" + e.TargetID
			}
			switch e.Summary {
			case "key_id=key-demo-workshop":
				name, prefix = "workshop", "tla_demo_workshop_"
			case "key_id=key-demo-terminal":
				name, prefix = "terminal", "tla_demo_bob_"
			}
			if e.Action == "service_account.key.issue" {
				name, prefix = "report-job", "tla_demo_weekly_"
			}
			if !strings.HasPrefix(a.To, name+" ("+prefix) || !strings.HasSuffix(a.To, "…)") || !strings.HasSuffix(b.To, "…)") {
				return false
			}
			a.To = b.To
			return a == b
		}
		return reflect.DeepEqual(e.Changes, w.Changes)
	}
	for _, e := range seed {
		if !slices.ContainsFunc(live, func(w access.AuditEvent) bool { return match(e, w) }) {
			t.Errorf("unexpected demo event %s %s %v %v", e.Action, e.Actor, e.ChangedFields, e.Changes)
		}
	}
	for _, w := range live {
		if w.Action == "supplier.enable" {
			continue
		}
		if !slices.ContainsFunc(seed, func(e access.AuditEvent) bool {
			if w.Action == "person.key.create" && e.Summary != "key_id=key-demo-workshop" {
				return false
			}
			return match(e, w)
		}) {
			t.Errorf("missing %s %s %v %v", w.Action, w.TargetKind, w.ChangedFields, w.Changes)
		}
	}
	send(bob, "POST", "/portal/api/try/chat/completions", demoTrialBody, nil)
	admin("POST", "suppliers/test", `{"routes":[{"id":"dep-demo-gpt-6-luna","revision":1}]}`)
	for _, origin := range []string{"trial", "test"} {
		var records struct{ Rows []map[string]any }
		getJSON(t, alice, base+"/admin/api/audit?origin="+origin+"&from="+time.Now().UTC().AddDate(0, 0, -5).Format(time.DateOnly), &records)
		if len(records.Rows) != 2 {
			t.Fatalf("%s rows: %d", origin, len(records.Rows))
		}
		// Keep the presence of timings and IDs, but compare their shape, not the clock.
		for _, row := range records.Rows {
			normalize := func(obj map[string]any, keys ...string) {
				for _, k := range keys {
					if _, ok := obj[k]; ok {
						obj[k] = true
					}
				}
			}
			normalize(row, "time", "request_id", "latency_ms")
			normalize(row["observed"].(map[string]any), "after_ms")
			if upload, ok := row["upload"].(map[string]any); ok {
				normalize(upload, "ms")
			}
			for _, a := range row["attempts"].([]any) {
				normalize(a.(map[string]any), "attempt_id", "latency_ms", "first_byte_ms", "connected_ms", "replied_ms", "sent_ms")
			}
		}
		if !reflect.DeepEqual(records.Rows[0], records.Rows[1]) {
			t.Errorf("%s: live %v, seeded %v", origin, records.Rows[0], records.Rows[1])
		}
	}
	// Compare the seeded job with a search through the portal and the mock provider.
	var searches struct{ Rows []meter.Row }
	readSearch := func(user string) meter.Row {
		searches.Rows = nil
		getJSON(t, alice, base+"/admin/api/audit?origin=all&from="+time.Now().UTC().AddDate(0, 0, -8).Format(time.DateOnly)+"&capability=tool:web-search&user="+user+"&limit=10", &searches)
		if len(searches.Rows) != 1 {
			t.Fatalf("searches for %s: %v", user, searches.Rows)
		}
		return searches.Rows[0]
	}
	job := readSearch(reportID)
	send(alice, "POST", "/portal/api/try/search", `{"query":"test"}`, nil)
	trial := readSearch("alice")
	if job.User != reportID || job.SessionKeyHash == "" || job.Microdollars == nil || trial.Microdollars == nil || *job.Microdollars != *trial.Microdollars || job.PriceSource != trial.PriceSource || !reflect.DeepEqual(job.Dims, trial.Dims) || len(job.Attempts) != 1 || len(trial.Attempts) != 1 || job.Attempts[0].HTTPStatus != trial.Attempts[0].HTTPStatus {
		t.Fatalf("job %+v trial %+v", job, trial)
	}
	var own struct{ Recent []meter.Row }
	getJSON(t, bob, base+"/portal/api/usage?request_id="+job.RequestID, &own)
	if own.Recent == nil || len(own.Recent) != 0 {
		t.Fatal("service request must stay out of Bob's usage", own)
	}
}
