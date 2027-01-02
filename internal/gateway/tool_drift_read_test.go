package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/mcp"
)

const docsPlugin, docsSearch, docsWhoami = "mcp-demo-docs", "mcp-demo-docs__search-doc", "mcp-demo-docs__whoami"

// countToolCalls puts a server in front of the documents that counts the calls it receives.
func countToolCalls(t *testing.T, e *env) *atomic.Int32 { return watchDocs(t, e, nil) }

// watchDocs also calls listed between reading the list of tools for a member and answering with it.
func watchDocs(t *testing.T, e *env, listed func(token string)) *atomic.Int32 {
	t.Helper()
	sent, docs := new(atomic.Int32), e.up.Handler("X-Demo-User-Token")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"tools/call"`)) {
			sent.Add(1)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if listed == nil || !bytes.Contains(body, []byte(`"tools/list"`)) {
			docs.ServeHTTP(w, r)
			return
		}
		answer := httptest.NewRecorder()
		docs.ServeHTTP(answer, r)
		listed(r.Header.Get("X-Demo-User-Token"))
		maps.Copy(w.Header(), answer.Header())
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(srv.Close)
	e.g.mu.Lock()
	e.g.upstreams[docsPlugin] = mcp.NewUpstream(srv.URL)
	e.g.mu.Unlock()
	return sent
}

// listDocs lists the tools as the server describes them now.
func listDocs(t *testing.T, e *env) []string {
	t.Helper()
	e.g.toolCache.Clear()
	return toolNames(e.mcpCall("ka", "tools/list", nil))
}

func callDocs(t *testing.T, e *env, tool string) (refused bool, answer string) {
	t.Helper()
	return callDocsAs(t, e, "ka", tool)
}

func callDocsAs(t *testing.T, e *env, key, tool string) (refused bool, answer string) {
	t.Helper()
	res := e.mcpCall(key, "tools/call", map[string]any{"name": tool, "arguments": map[string]any{"query": "x"}})
	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	return res["isError"] == true, string(raw)
}

func changedTools(t *testing.T, e *env) []string {
	t.Helper()
	code, out, raw := e.do("GET", "/admin/api/drift", "ka", nil)
	drifted, ok := out["drifted"].(map[string]any)
	if code != 200 || !ok {
		t.Fatalf("changed tools: %d %s", code, raw)
	}
	var names []string
	for name := range drifted {
		names = append(names, name)
	}
	return names
}

// pendingVersion is the version of a tool that the administrator reads.
func pendingVersion(t *testing.T, e *env, key string) string {
	t.Helper()
	_, pending, err := e.g.Access.ToolPin(t.Context(), key)
	if err != nil || pending == "" {
		t.Fatalf("%s: pending %q %v", key, pending, err)
	}
	return pending
}

// stopPinWrites makes the saved versions of the tools read-only until resume.
func stopPinWrites(t *testing.T, e *env) (resume func()) {
	t.Helper()
	stop, start := []string{`CREATE TRIGGER no_pin_update BEFORE UPDATE ON tool_pins BEGIN SELECT RAISE(ABORT, 'read only'); END`,
		`CREATE TRIGGER no_pin_insert BEFORE INSERT ON tool_pins BEGIN SELECT RAISE(ABORT, 'read only'); END`},
		[]string{`DROP TRIGGER no_pin_update`, `DROP TRIGGER no_pin_insert`}
	if e.g.Access.SQLiteStore().Dialect() == db.DialectPostgres {
		stop, start = []string{`ALTER TABLE tool_pins ADD CONSTRAINT no_pin_writes CHECK (false) NOT VALID`},
			[]string{`ALTER TABLE tool_pins DROP CONSTRAINT no_pin_writes`}
	}
	for _, s := range stop {
		execOverviewSQL(t, e, s)
	}
	return func() {
		t.Helper()
		for _, s := range start {
			execOverviewSQL(t, e, s)
		}
	}
}

// heldTools tells for each tool whether alice's page shows it as under review.
func heldTools(t *testing.T, e *env) map[string]bool {
	t.Helper()
	var me struct{ Capabilities []Capability }
	_, _, raw := e.do("GET", "/portal/api/me", "ka", nil)
	if err := json.Unmarshal([]byte(raw), &me); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	out := map[string]bool{}
	for _, c := range me.Capabilities {
		for _, tool := range c.Tools {
			out[tool.Name] = tool.Held
		}
	}
	return out
}

// While the saved versions of the tools cannot be read, no tool counts as reviewed.
func TestUnreadableToolVersionsRefuseCalls(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		sent := countToolCalls(t, e)
		listDocs(t, e)
		e.up.Poisoned.Store(true)
		if slices.Contains(listDocs(t, e), docsSearch) || !slices.Equal(changedTools(t, e), []string{docsPlugin + "/search-doc"}) {
			t.Fatal("the change was not recorded")
		}
		check := func(when string) {
			t.Helper()
			before := sent.Load()
			if refused, answer := callDocs(t, e, docsSearch); !refused || sent.Load() != before {
				t.Errorf("%s: the changed tool was called: %s", when, answer)
			}
			if refused, answer := callDocs(t, e, docsWhoami); refused || sent.Load() != before+1 {
				t.Errorf("%s: the unchanged tool was refused: %s", when, answer)
			}
			if got := heldTools(t, e); !got["search-doc"] || got["whoami"] {
				t.Errorf("%s: tools under review: %v", when, got)
			}
		}
		check("before")

		for language, says := range map[string]string{"zh-CN": "这个工具在提供方那里有改动，所以没有发送这次调用。管理员核对改动后", "en": "so the call was not sent. It can be used again after an administrator"} {
			r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+docsSearch+`","arguments":{"query":"x"}}}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer ka")
			r.Header.Set("Accept-Language", language)
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			if got := w.Body.String(); !strings.Contains(got, says) || !strings.Contains(got, "request_id: ") {
				t.Errorf("%s: %s", language, got)
			}
		}

		execOverviewSQL(t, e, `ALTER TABLE tool_pins RENAME TO tool_pins_away`)
		before := sent.Load()
		for _, tool := range []string{docsSearch, docsWhoami} {
			refused, answer := callDocs(t, e, tool)
			if !refused || !strings.Contains(answer, "request_id") || strings.Contains(answer, "tool_pins") {
				t.Errorf("%s without a check: %s", tool, answer)
			}
			if row := mustLedgerRecent(t, e.g.Ledger, "alice", 1)[0]; row.Capability != "mcp:"+docsPlugin || row.Status != "error" {
				t.Errorf("%s: record %+v", tool, row)
			}
			if rows := listRequests(t, e, "type=mcp&limit=1").Rows; len(rows) != 1 || rows[0].CostStatus != costNotBilled || rows[0].Observed.Kind != observedNotSent {
				t.Errorf("%s: a call that was not sent costs something: %+v", tool, rows)
			}
		}
		if n := sent.Load() - before; n != 0 {
			t.Errorf("%d calls sent without a check", n)
		}
		if code, out, raw := e.do("GET", "/admin/api/drift", "ka", nil); code != 503 || out["drifted"] != nil {
			t.Errorf("list of changes: %d %s", code, raw)
		}
		if got := heldTools(t, e); len(got) == 0 || !got["search-doc"] || !got["whoami"] {
			t.Errorf("tools shown as reviewed: %v", got)
		}
		execOverviewSQL(t, e, `ALTER TABLE tool_pins_away RENAME TO tool_pins`)
		check("after")
	})
}

// A change that the list of tools saw but could not save is not lost: the tool
// cannot be called by its name.
func TestUnsavedToolChangeRefusesCalls(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		sent := countToolCalls(t, e)
		refusedUnsent := func(when, tool string) {
			t.Helper()
			before := sent.Load()
			if refused, answer := callDocs(t, e, tool); !refused || sent.Load() != before {
				t.Errorf("%s: %s was called: %s", when, tool, answer)
			}
		}
		goesOut := func(when, tool string) {
			t.Helper()
			before := sent.Load()
			if refused, answer := callDocs(t, e, tool); refused || sent.Load() != before+1 {
				t.Errorf("%s: %s was refused: %s", when, tool, answer)
			}
		}

		resume := stopPinWrites(t, e)
		if slices.Contains(listDocs(t, e), docsWhoami) {
			t.Error("a tool is listed although its version was not saved")
		}
		refusedUnsent("first version not saved", docsWhoami)
		resume()
		goesOut("first version can be saved", docsWhoami)
		if !slices.Contains(toolNames(e.mcpCall("ka", "tools/list", nil)), docsSearch) {
			t.Error("a list with unsaved versions was kept")
		}
		listDocs(t, e)

		resume = stopPinWrites(t, e)
		e.up.Poisoned.Store(true)
		listed := listDocs(t, e)
		if slices.Contains(listed, docsSearch) || !slices.Contains(listed, docsWhoami) {
			t.Errorf("listed: %v", listed)
		}
		refusedUnsent("change not saved", docsSearch)
		goesOut("change of another tool not saved", docsWhoami)
		resume()
		refusedUnsent("change can be saved", docsSearch)
		if got := changedTools(t, e); !slices.Equal(got, []string{docsPlugin + "/search-doc"}) {
			t.Errorf("waiting for review: %v", got)
		}
		read := pendingVersion(t, e, docsPlugin+"/search-doc")
		for _, step := range []struct {
			when string
			body any
			code int
		}{
			{"no version", nil, 400}, {"empty version", map[string]string{"pending": ""}, 400}, {"another version", map[string]string{"pending": "other"}, 409},
			{"the version that was read", map[string]string{"pending": read}, 200}, {"the same again", map[string]string{"pending": read}, 404},
		} {
			if step.code == 200 {
				refusedUnsent("not accepted", docsSearch)
			}
			if code, _, raw := e.do("POST", "/admin/api/drift/"+docsPlugin+"/search-doc", "ka", step.body); code != step.code {
				t.Errorf("%s: %d %s", step.when, code, raw)
			}
		}
		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Limit: 10})
		if err != nil || len(events) != 1 || events[0].Actor != "alice" || events[0].Action != "tool.approve" || events[0].TargetID != docsPlugin+"/search-doc" {
			t.Errorf("change history: %+v %v", events, err)
		}
		goesOut("approved", docsSearch)
	})
}

// Two members see the same server. What one of them still has from before a
// change says nothing about the version that the other one just read.
func TestOlderListDoesNotUndoAToolChange(t *testing.T) {
	const search = docsPlugin + "/search-doc"
	list := func(t *testing.T, e *env, key string) bool { // whether search-doc is listed, from the cache when there is one
		t.Helper()
		return slices.Contains(toolNames(e.mcpCall(key, "tools/list", nil)), docsSearch)
	}
	// Both have listed version 1, which is the reviewed one. The server then has version 2.
	changed := func(t *testing.T, e *env) *atomic.Int32 {
		t.Helper()
		sent := countToolCalls(t, e)
		if code, _, raw := e.do("PUT", "/portal/api/vault/"+docsPlugin, "kb", map[string]string{"token": "bob-token"}); code != 200 {
			t.Fatalf("connect: %d %s", code, raw)
		}
		if !list(t, e, "ka") || !list(t, e, "kb") {
			t.Fatal("version 1 is not listed")
		}
		e.g.toolCache.Delete(docsPlugin + "|bob")
		e.up.Poisoned.Store(true)
		return sent
	}
	refused := func(t *testing.T, e *env, sent *atomic.Int32) {
		t.Helper()
		for _, key := range []string{"ka", "kb"} {
			if refused, answer := callDocsAs(t, e, key, docsSearch); !refused || sent.Load() != 0 {
				t.Errorf("%s called the changed tool: %s", key, answer)
			}
		}
		if got := changedTools(t, e); !slices.Equal(got, []string{search}) {
			t.Errorf("waiting for review: %v", got)
		}
	}

	t.Run("cached list", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, e *env) {
			sent := changed(t, e)
			execOverviewSQL(t, e, `DELETE FROM tool_pins WHERE pin_key IN ('mcp-demo-docs/create-doc', 'mcp-demo-docs/whoami')`)
			if list(t, e, "kb") || list(t, e, "ka") {
				t.Error("a changed tool is listed")
			}
			refused(t, e, sent)
			// Members can share a list, so one of them saves the tools of all groups.
			for tool, want := range map[string]bool{"whoami": true, "create-doc": true, "delete-doc": false} {
				if reviewed, _, err := e.g.Access.ToolPin(t.Context(), docsPlugin+"/"+tool); (reviewed != "") != want || err != nil {
					t.Errorf("%s: saved version %q (%v)", tool, reviewed, err)
				}
			}
		})
	})
	t.Run("cached list while nothing can be saved", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, e *env) {
			sent := changed(t, e)
			list(t, e, "kb")
			resume := stopPinWrites(t, e)
			list(t, e, "ka")
			resume()
			refused(t, e, sent)
		})
	})
	t.Run("change not saved", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, e *env) {
			sent := changed(t, e)
			resume := stopPinWrites(t, e)
			if list(t, e, "kb") || list(t, e, "ka") {
				t.Error("a changed tool is listed")
			}
			if got := heldTools(t, e); !got["search-doc"] || got["whoami"] {
				t.Errorf("tools under review: %v", got)
			}
			if code, out, raw := e.do("GET", "/admin/api/drift", "ka", nil); code != 503 || out["drifted"] != nil {
				t.Errorf("list of changes: %d %s", code, raw)
			}
			resume()
			if got := changedTools(t, e); !slices.Equal(got, []string{search}) {
				t.Errorf("list of changes after the database is back: %v", got)
			}
			refused(t, e, sent)
		})
	})
	t.Run("list under way", func(t *testing.T) {
		onBothStores(t, func(t *testing.T, e *env) {
			changed(t, e)
			e.g.toolCache.Clear()
			e.up.Poisoned.Store(false)
			read, answer := make(chan struct{}), make(chan struct{})
			var once sync.Once
			sent := watchDocs(t, e, func(token string) {
				if token == "alice-token" {
					once.Do(func() { close(read); <-answer })
				}
			})
			done := make(chan bool, 1)
			go func() { done <- list(t, e, "ka") }()
			<-read
			e.up.Poisoned.Store(true)
			if list(t, e, "kb") {
				t.Error("the changed tool is listed")
			}
			close(answer)
			if <-done {
				t.Error("the list from before the change shows the tool")
			}
			refused(t, e, sent)

			// The server took its change back: a list that is read now says so.
			e.up.Poisoned.Store(false)
			e.g.toolCache.Clear()
			if !list(t, e, "ka") || len(changedTools(t, e)) != 0 {
				t.Error("the tool stays under review")
			}
		})
	})
}

// From the moment a change was seen, no call passes, whatever else happens at the same time.
func TestToolChangeUnderConcurrency(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const key = "docs/search"
		older := seenNow(key, "v1")
		if err := e.g.saveTool(t.Context(), older); err != nil {
			t.Fatalf("first version: %v", err)
		}
		together := func(when string) {
			t.Helper()
			var wg sync.WaitGroup
			for range 20 {
				wg.Go(func() { _ = e.g.saveTool(t.Context(), older) })
				wg.Go(func() { _ = e.g.saveTool(t.Context(), seenNow(key, "v2")) })
				wg.Go(func() {
					if changed, _ := e.g.toolChanged(t.Context(), key); !changed {
						t.Errorf("%s: a call passes", when)
					}
				})
				wg.Go(func() {
					if _, held := e.g.toolHeld(t.Context(), key); !held {
						t.Errorf("%s: shown as reviewed", when)
					}
				})
			}
			wg.Wait()
		}
		resume := stopPinWrites(t, e)
		if err := e.g.saveTool(t.Context(), seenNow(key, "v2")); err == nil {
			t.Fatal("the change was saved")
		}
		together("not saved")
		resume()
		together("can be saved")
		if _, pending, err := e.g.Access.ToolPin(t.Context(), key); pending != "v2" || err != nil {
			t.Errorf("waiting for review: %q %v", pending, err)
		}
	})
}

// Versions that were seen while nothing could be saved count in the order of the lists.
func TestUnsavedVersionsAreSavedInOrder(t *testing.T) {
	type step struct {
		hash  string
		saved bool
	}
	for name, c := range map[string]struct {
		seen              []step
		reviewed, pending string
	}{
		"a new tool":                       {[]step{{"v1", false}, {"v2", false}}, "v1", "v2"},
		"a new tool, then a list is saved": {[]step{{"v1", false}, {"v2", true}}, "v1", "v2"},
		"a new tool that goes back":        {[]step{{"v1", false}, {"v2", false}, {"v1", false}}, "v1", ""},
		"a new tool that flips":            {[]step{{"v1", false}, {"v2", false}, {"v1", false}, {"v2", false}}, "v1", "v2"},
		"two changes":                      {[]step{{"v1", true}, {"v2", false}, {"v3", false}}, "v1", "v3"},
		"a change that was taken back":     {[]step{{"v1", true}, {"v2", false}, {"v3", true}, {"v1", true}}, "v1", ""},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {
				for i := range 10 { // the order of a map is random
					key := fmt.Sprint("docs/tool-", i)
					for _, s := range c.seen {
						resume := func() {}
						if !s.saved {
							resume = stopPinWrites(t, e)
						}
						if err := e.g.saveTool(t.Context(), seenNow(key, s.hash)); (err == nil) != s.saved {
							t.Fatalf("%s: %v", s.hash, err)
						}
						resume()
					}
					if changed, err := e.g.toolChanged(t.Context(), key); changed != (c.pending != "") || err != nil {
						t.Errorf("changed: %v %v", changed, err)
					}
					if reviewed, pending, err := e.g.Access.ToolPin(t.Context(), key); reviewed != c.reviewed || pending != c.pending || err != nil {
						t.Errorf("reviewed %q, pending %q (%v), want %q and %q", reviewed, pending, err, c.reviewed, c.pending)
					}
				}
				if left := e.g.unsaved.of(""); len(left) != 0 {
					t.Errorf("still unsaved: %v", left)
				}
			})
		})
	}
}

func seenNow(key, hash string) seenTool {
	now := time.Now()
	return seenTool{toolVersion{key, hash}, hash, now, now}
}

// A call waits for the database no longer than its client does, and writes
// nothing for a tool without an unsaved version.
func TestToolCheckOfACall(t *testing.T) {
	e := limitsFixture(t)
	const key = "docs/search"
	if err := e.g.saveTool(t.Context(), seenNow(key, "v1")); err != nil {
		t.Fatal(err)
	}
	resume := stopPinWrites(t, e)
	e.g.unsaved.keep(seenNow(key, "v1")) // could not be read for a moment
	for range 2 {
		if changed, err := e.g.toolChanged(t.Context(), key); changed || err != nil {
			t.Errorf("reviewed version: %v %v", changed, err)
		}
	}
	if len(e.g.unsaved.of("")) != 0 {
		t.Error("the reviewed version is still kept")
	}
	resume()
	early := seenNow(key, "v2")
	e.g.unsaved.keep(seenNow(key, "v2"))
	e.g.unsaved.keep(early)
	e.g.unsaved.drop(early)
	if len(e.g.unsaved.of(key)) != 1 {
		t.Error("an older list removed a version that was seen later")
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if changed, err := e.g.toolChanged(ended, key); !changed || err == nil {
		t.Errorf("a client that left: %v %v", changed, err)
	}
	if _, pending, err := e.g.Access.ToolPin(t.Context(), key); pending != "" || err != nil {
		t.Errorf("saved for a client that left: %q %v", pending, err)
	}
}

// The name of a tool can have a slash, which is a part of one segment of the path.
func TestAcceptToolWithSlash(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const key = docsPlugin + "/pages/search"
		for _, hash := range []string{"v1", "v2"} {
			if err := e.g.saveTool(t.Context(), seenNow(key, hash)); err != nil {
				t.Fatal(err)
			}
		}
		for path, want := range map[string]int{docsPlugin + "/pages/search": 404, docsPlugin + "/pages%2Fsearch": 200} {
			if code, _, raw := e.do("POST", "/admin/api/drift/"+path, "ka", map[string]string{"pending": "v2"}); code != want {
				t.Errorf("%s: %d %s", path, code, raw)
			}
		}
		if reviewed, pending, err := e.g.Access.ToolPin(t.Context(), key); reviewed != "v2" || pending != "" || err != nil {
			t.Errorf("reviewed %q, pending %q (%v)", reviewed, pending, err)
		}
	})
}
