package gateway

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestTaskSessionToolAndSkillSteps(t *testing.T) {
	e := limitsFixture(t)
	group := e.g.Cfg.Groups["eng"]
	group.Allow = append(group.Allow, "tool:image-generation", "skill:skill-demo")
	e.g.Cfg.Groups["eng"] = group
	pricedTool(t, e, "docs", "", func(w http.ResponseWriter, _ *http.Request, req mcp.Request) {
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"found"}]}}`, req.ID)
	})
	e.g.plugin("skill-demo").Meter = []manifest.MeterDim{{Dim: "read", Price: manifest.Price{Currency: "USD", PerUnit: 0.01}}}
	slotRoute(t, e, "private-route", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"private-route","revision":0}`, 200)
	service, key := serviceAccountIn(t, e, "Task runner", "eng")
	const run = "shared-marker-for-two-callers"
	const portal = "/portal/api/sessions"
	const admin = "/admin/api/sessions"
	type summary struct {
		DiagnosticModel  string `json:"diagnostic_model"`
		ID, User, Model  string
		Requests, Denied int
		ServiceAccount   *callerAccount `json:"service_account"`
		Pause            *pauseStatus
		CostMicrodollars map[string]int64 `json:"cost_microdollars"`
		PendingCostRows  int              `json:"pending_cost_rows"`
	}
	type response struct {
		Sessions []summary
		Session  summary
		Steps    []taskStep
		Total    int
	}
	get := func(t *testing.T, path, user, lang string) response {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(issueSessionCookie(t, e.g, user, time.Hour))
		r.Header.Set("Accept-Language", lang)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		var out response
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: HTTP %d %s", path, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), run) {
			t.Fatal("raw task ID")
		}
		if user == "bob" {
			for _, secret := range []string{"private-route", "managed/", "mcp:docs", "skill:skill-demo", "attempts_json", "upstream_model", "principal_kind", "Task runner"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Fatalf("member received %q", secret)
				}
			}
		}
		return out
	}
	var memberID string
	for n, caller := range []struct{ user, key, kind string }{{"bob", "kb", "human"}, {service, key, "service"}} {
		headers := map[string]string{"X-Tollarch-Run-Id": run, "Content-Type": "application/json"}
		post := func(path, body string) meter.LedgerEvent {
			t.Helper()
			w := pinCall(e, caller.key, path, body, headers)
			if w.Code != 200 {
				t.Fatalf("%s: %d %s", path, w.Code, w.Body)
			}
			return limitsLedgerEvent(t, e, w)
		}
		image := post("/v1/images/generations", `{"prompt":"a tree","size":"1K"}`)
		id := image.SessionKeyHash
		if caller.kind == "human" {
			memberID = id
			t.Run("tool alone", func(t *testing.T) {
				limitsRequest(t, e, "POST", portal+"/"+id+"/pause", "bob", "", `{"revision":0,"minutes":5}`, 404)
				out := get(t, portal+"/"+id, "bob", "en")
				if out.Total != 1 || out.Session.Pause != nil || out.Session.Model != "Image generation" {
					t.Fatalf("tool-only session: %+v", out.Session)
				}
			})
		} else {
			if id == memberID {
				t.Fatal("the same marker joined different callers")
			}
			limitsRequest(t, e, "GET", portal+"/"+id, "bob", "", "", 404)
		}
		lookup := post("/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"docs__lookup","arguments":{}}}`)
		model := post("/v1/chat/completions", slotChat)
		r := httptest.NewRequest("GET", "/v1/skills/skill-demo", nil)
		r.Header.Set("Authorization", "Bearer "+caller.key)
		r.Header.Set("X-Tollarch-Run-Id", run)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != 200 {
			t.Fatalf("skill read: %d %s", w.Code, w.Body)
		}
		rows := []meter.LedgerEvent{image, lookup, model, limitsLedgerEvent(t, e, w)}
		costs := map[string]int64{}
		for _, row := range rows {
			if row.RequestID == "" || row.UserID != caller.user || ownerKind(row.PrincipalKind) != caller.kind || row.SessionSource != "header" ||
				id == "" || row.SessionKeyHash != id || derefString(row.RunID) != id ||
				row.Microdollars == nil || *row.Microdollars <= 0 || row.CostPending {
				t.Fatalf("wrong task or missing cost: %+v", row)
			}
			amount := *row.Microdollars
			costs[row.Currency] += amount
			cells, cost := billingExportOf(t, e, "?month="+row.CreatedAt.UTC().Format("2006-01")+"&request_id="+row.RequestID)
			if cells[1] != fmt.Sprintf("%d.%06d", amount/1_000_000, amount%1_000_000) || cells[4] != row.Currency || cells[5] != "false" || cost != fmt.Sprint(amount) {
				t.Fatalf("%s: CSV %q and report %q disagree with %d %s", row.RequestID, cells, cost, amount, row.Currency)
			}
		}
		if caller.kind == "service" {
			for _, path := range []string{portal, portal + "/live"} {
				out := get(t, path, "bob", "en")
				if out.Total != 1 || len(out.Sessions) != 1 || out.Sessions[0].ID != memberID {
					t.Fatalf("%s: service activity visible to member: %+v", path, out)
				}
			}
		}
		for _, view := range []struct{ base, user string }{{admin, "alice"}, {portal, "bob"}} {
			if caller.kind == "service" && view.base == portal {
				continue
			}
			t.Run(caller.kind+view.base, func(t *testing.T) {
				check := func(s summary) {
					t.Helper()
					diagnostic := "tollarch/coding"
					if view.base == admin {
						diagnostic = "private-route"
					}
					if s.DiagnosticModel != diagnostic {
						t.Fatalf("latest model replaced by tool or skill: got %q want %q", s.DiagnosticModel, diagnostic)
					}
					if s.ID != id || s.Model != "tollarch/coding" || s.Requests != len(rows) || s.PendingCostRows != 0 || !maps.Equal(s.CostMicrodollars, costs) || s.Pause == nil {
						t.Fatalf("summary: %+v, want %v", s, costs)
					}
					if view.base == admin && (s.User != caller.user || (s.ServiceAccount != nil) != (caller.kind == "service")) ||
						view.base == portal && (s.User != "" || s.ServiceAccount != nil) {
						t.Fatalf("wrong owner projection: %+v", s)
					}
				}
				for _, path := range []string{view.base, view.base + "/live"} {
					out := get(t, path, view.user, "en")
					if out.Total != n+1 || len(out.Sessions) != out.Total {
						t.Fatalf("%s: unexpected list %+v", path, out)
					}
					check(out.Sessions[0])
				}
				for lang, labels := range map[string][]string{
					"en":    {"Image generation", "MCP tool", "tollarch/coding", "Skill read"},
					"zh-CN": {"图片生成", "MCP 工具", "tollarch/coding", "读取技能"},
				} {
					for _, offset := range []int{0, 2} {
						out := get(t, fmt.Sprintf("%s/%s?limit=2&offset=%d", view.base, id, offset), view.user, lang)
						check(out.Session)
						if out.Total != len(rows) || len(out.Steps) != 2 {
							t.Fatalf("page %d: %+v", offset, out)
						}
						for j, step := range out.Steps {
							i := j + offset
							row := rows[i]
							if step.RequestID != row.RequestID || !step.At.Equal(row.CreatedAt) || step.Model != labels[i] || step.Status != "ok" ||
								step.CostPending || step.Charge != "" || step.Currency != row.Currency || step.Microdollars == nil || *step.Microdollars != *row.Microdollars {
								t.Fatalf("%s step %d: %+v, want %s %s %d %s", lang, i, step, row.RequestID, labels[i], *row.Microdollars, row.Currency)
							}
						}
					}
				}
			})
		}

		if caller.kind == "service" {
			// A pause can outlive the live window. The administrator must
			// still see all the service account's steps and their charges.
			limitsRequest(t, e, "POST", admin+"/"+id+"/pause", "alice", "", `{"revision":0,"minutes":30}`, 200)
			r = httptest.NewRequest("GET", "/v1/skills/skill-demo", nil)
			r.Header.Set("Authorization", "Bearer "+caller.key)
			r.Header.Set("X-Tollarch-Run-Id", run)
			w = httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			readActionable(t, w, http.StatusTooManyRequests, pauseCode)
			denied := limitsLedgerEvent(t, e, w)
			detail := get(t, admin+"/"+id, "alice", "en")
			if len(detail.Steps) != 5 || detail.Session.Denied != 1 || !maps.Equal(detail.Session.CostMicrodollars, costs) {
				t.Fatalf("wrong paused task: %+v", detail)
			}
			if step := detail.Steps[4]; step.RequestID != denied.RequestID || step.Model != "Skill read" || step.Status != "denied" || step.Charge != chargeNotBilled || step.CostPending {
				t.Fatalf("refused skill read: %+v", step)
			}
			now := time.Now().Add(11 * time.Minute)
			e.g.SetRouterClock(func() time.Time { return now })
			live := get(t, admin+"/live", "alice", "en")
			if len(live.Sessions) != 1 {
				t.Fatalf("expected the paused task alone: %+v", live)
			}
			s := live.Sessions[0]
			if s.ID != id || s.Requests != 5 || s.Model != "tollarch/coding" || s.ServiceAccount == nil || s.Pause == nil || s.Pause.PausedUntil == nil || !maps.Equal(s.CostMicrodollars, costs) {
				t.Fatalf("paused service activity: %+v", s)
			}
			if member := get(t, portal+"/live", "bob", "en"); member.Total != 0 {
				t.Fatalf("service activity in portal: %+v", member)
			}
		}
	}
}
