package gateway

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestTaskPauseBlocksSkillReads(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	group := e.g.Cfg.Groups["eng"]
	group.Allow = append(group.Allow, "skill:skill-demo", "skill:second")
	e.g.Cfg.Groups["eng"] = group
	price := manifest.Price{Currency: "USD", PerUnit: 0.01}
	rates := []manifest.MeterDim{{Dim: "read", Price: price}, {Dim: "pull", Price: price}}
	e.g.plugin("skill-demo").Meter = rates
	// A blocked download must leave one refusal even with two readable skills.
	plugins := e.g.Plugins()
	for _, name := range []string{"second", "restricted"} {
		dir := t.TempDir()
		write(t, dir, "SKILL.md", "---\nname: "+name+"\n---\nMore notes.")
		plugins = append(plugins, &manifest.Manifest{ID: name, Kind: manifest.KindSkill, Path: dir, Meter: rates})
	}
	e.g.SetPlugins(plugins)
	service, serviceKey := serviceAccountIn(t, e, "Reader", "eng")
	for _, user := range []string{"bob", service} {
		if err := e.g.Access.SetPrimaryBillingGroup(t.Context(), user, "eng"); err != nil {
			t.Fatal(err)
		}
	}

	const read = "/v1/skills/skill-demo"
	const archive = "/v1/skills.tar.gz"
	const marker = "run-a"
	send := func(path, key, run string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		if path == "/mcp" {
			r = httptest.NewRequest("POST", path, strings.NewReader(
				`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_skill","arguments":{"name":"demo-skill","file":"notes.md"}}}`))
			r.Header.Set("Content-Type", "application/json")
		}
		if strings.HasPrefix(path, "/portal/") {
			c := httptest.NewRecorder()
			setSession(e.g, c, "bob", time.Hour)
			r.AddCookie(c.Result().Cookies()[0])
		} else {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		if run != "" {
			r.Header.Set("X-Tollarch-Run-Id", run)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		return w
	}
	allowed := func(key, run string) {
		t.Helper()
		w := send(read, key, run)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "See notes.md") {
			t.Fatalf("expected a skill read for %q, got HTTP %d", run, w.Code)
		}
		row := limitsLedgerEvent(t, e, w)
		if row.Status != "ok" || row.Microdollars == nil || *row.Microdollars != 10_000 {
			t.Fatalf("expected a paid read, got %+v", row)
		}
	}

	for _, caller := range []struct{ user, key, kind string }{{"bob", "kb", "human"}, {service, serviceKey, "service"}} {
		// Share a prompt cache key across runs and a run marker across owners.
		start := func(run string) string {
			t.Helper()
			body := strings.Replace(limitsChat, `"messages"`, `"prompt_cache_key":"shared","messages"`, 1)
			w := pinCall(e, caller.key, "/v1/chat/completions", body, map[string]string{"X-Tollarch-Run-Id": run})
			if w.Code != 200 {
				t.Fatalf("start %s: HTTP %d", run, w.Code)
			}
			return limitsLedgerEvent(t, e, w).SessionKeyHash
		}
		id := start(marker)
		if other := start("run-b"); id == "" || other == "" || id == other {
			t.Fatal("expected two distinct marked tasks")
		}
		allowed(caller.key, marker)
		pause := "/admin/api/sessions/" + id + "/pause"
		limitsRequest(t, e, "POST", pause, "alice", "", `{"revision":0,"minutes":1}`, 200)
		paths := []string{read, "/v1/skills/demo-skill/files/notes.md", archive, "/mcp"}
		if caller.kind == "human" {
			paths = append(paths, "/portal/api/skills/skill-demo", "/portal/api/skills/demo-skill/files/notes.md")
			allowed(serviceKey, marker)
		}
		taskRecords := func() int {
			t.Helper()
			rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{SessionKeyHash: id})
			if err != nil {
				t.Fatal(err)
			}
			return len(rows)
		}
		blocked := func(path string) func(*testing.T) {
			return func(t *testing.T) {
				w := send(path, caller.key, marker)
				requestID := w.Header().Get("X-Tollarch-Request-Id")
				if requestID == "" {
					t.Fatal("missing request ID")
				}
				body := w.Body.String()
				if strings.Contains(body, "some notes") || strings.Contains(body, "See notes.md") || strings.HasPrefix(body, "\x1f\x8b") {
					t.Fatalf("paused read returned skill content: HTTP %d", w.Code)
				}
				if path == "/mcp" {
					text := mcpErrorTextAndHasID(t, body, requestID)
					if w.Code != 200 || !strings.Contains(text, errorCatalog[pauseCode]["en"].message) {
						t.Fatalf("MCP pause: HTTP %d, %q", w.Code, text)
					}
				} else {
					readActionable(t, w, http.StatusTooManyRequests, pauseCode)
					if wait := w.Header().Get("Retry-After"); wait != "60" {
						t.Errorf("Retry-After = %q, want 60", wait)
					}
				}
				row := limitsLedgerEvent(t, e, w)
				if row.UserID != caller.user || ownerKind(row.PrincipalKind) != caller.kind || derefString(row.BillingGroupID) != "eng" ||
					row.SessionKeyHash != id || derefString(row.RunID) != id || row.SessionSource != "header" || row.Capability != "skill:skill-demo" ||
					row.Status != "denied" || row.ErrorCode != pauseCode || row.PriceSource != priceNoEgress || row.CostPending || row.Microdollars == nil || *row.Microdollars != 0 {
					t.Fatalf("wrong skill refusal: %+v", row)
				}
				cells, cost := billingExportOf(t, e, "?month="+row.CreatedAt.UTC().Format("2006-01")+"&request_id="+requestID)
				if !slices.Equal(cells, knownZeroCells) || cost != "0" {
					t.Errorf("refusal exported as %v, reported cost %q", cells, cost)
				}
			}
		}
		before := taskRecords()
		for _, path := range paths {
			t.Run(caller.kind+path, blocked(path))
		}
		if got := taskRecords() - before; got != len(paths) {
			t.Errorf("paused reads added %d task records, want %d", got, len(paths))
		}
		if w := send("/v1/skills/restricted", caller.key, marker); w.Code != 404 {
			t.Errorf("unavailable skill: HTTP %d, want 404", w.Code)
		}
		if w := send("/v1/skills", caller.key, marker); w.Code != 200 || !strings.Contains(w.Body.String(), "demo-skill") ||
			!strings.Contains(w.Body.String(), "second") || strings.Contains(w.Body.String(), "restricted") {
			t.Error("pause changed skill discovery")
		}
		allowed(caller.key, "run-b")
		allowed(caller.key, "")
		if caller.kind == "human" {
			// Spending checks must not overwrite a task refusal or its zero cost.
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":0}]}`, 200)
			for _, path := range []string{read, archive, "/mcp"} {
				t.Run("zero-limit"+path, blocked(path))
			}
			if w := send(read, caller.key, "run-b"); w.Code != http.StatusPaymentRequired {
				t.Errorf("unpaused task with zero limit: HTTP %d, want 402", w.Code)
			}
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[]}`, 200)
			// Saving limits does not resume spending. Clear the spending pause
			// separately and check that the task is still paused.
			if setPause(t, e, limitsMember+"bob", 2, false).Paused {
				t.Fatal("spending did not resume")
			}
			t.Run("spending-resumed", blocked(read))
			limitsRequest(t, e, "DELETE", pause, "alice", "", `{"revision":1}`, 200)
		} else {
			e.g.SetRouterClock(func() time.Time { return now.Add(time.Minute) })
		}
		allowed(caller.key, marker)
	}
}

func TestTaskPauseKeepsEmptySkillArchive(t *testing.T) {
	e := limitsFixture(t)
	const run = "no-skills"
	w := pinCall(e, "kb", "/v1/chat/completions", limitsChat, map[string]string{"X-Tollarch-Run-Id": run})
	if w.Code != http.StatusOK {
		t.Fatalf("start: HTTP %d", w.Code)
	}
	id := limitsLedgerEvent(t, e, w).SessionKeyHash
	limitsRequest(t, e, "POST", "/admin/api/sessions/"+id+"/pause", "alice", "", `{"revision":0,"minutes":1}`, 200)
	r := httptest.NewRequest("GET", "/v1/skills.tar.gz", nil)
	r.Header.Set("Authorization", "Bearer kb")
	r.Header.Set("X-Tollarch-Run-Id", run)
	w = httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("empty download: HTTP %d", w.Code)
	}
	gz, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	if header, err := tar.NewReader(gz).Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("expected empty archive, got %v, %v", header, err)
	}
}
