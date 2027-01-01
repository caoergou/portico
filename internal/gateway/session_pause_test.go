package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func sendTask(e *env, key string, stream bool) *httptest.ResponseRecorder {
	body := slotChat
	if stream {
		body = strings.Replace(body, `"messages"`, `"stream":true,"messages"`, 1)
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("X-Tollarch-Run-Id", "private-run-1024")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	return w
}

func TestSessionPauseInFlight(t *testing.T) {
	e := limitsFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	hits := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		if first.Swap(true) {
			poolReply(chatAPI)(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-release
		fmt.Fprint(w, `data: {"id":"fixture","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7}}`+"\n\ndata: [DONE]\n\n")
	})
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
	done := make(chan *httptest.ResponseRecorder, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		done <- sendTask(e, "kb", true)
	}()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
		<-returned
	}()
	select {
	case <-started:
	case out := <-done:
		t.Fatalf("stream never reached provider %d", out.Code)
	case <-time.After(10 * time.Second):
		t.Fatal("stream did not start")
	}
	const live = "/portal/api/sessions/live"
	var view struct {
		Sessions []struct {
			ID       string
			InFlight int `json:"in_flight"`
			Pause    *struct {
				Revision int64
				Until    string `json:"paused_until"`
			}
		}
	}
	read := func() {
		t.Helper()
		w := limitsRequest(t, e, "GET", live, "bob", "", "", 200)
		if json.Unmarshal(w.Body.Bytes(), &view) != nil || len(view.Sessions) != 1 {
			t.Fatalf("missing task %s", w.Body)
		}
	}
	read()
	id := view.Sessions[0].ID
	if view.Sessions[0].InFlight != 1 {
		t.Fatal("no in-flight request")
	}
	path := "/portal/api/sessions/" + id + "/pause"
	admin := "/admin/api/sessions/" + id + "/pause"
	const pause = `{"revision":0,"minutes":20}`
	limitsRequest(t, e, "POST", path, "", "kb", pause, 403)
	limitsRequest(t, e, "POST", path, "carol", "", pause, 404)
	limitsRequest(t, e, "POST", admin, "bob", "", pause, 403)
	limitsRequest(t, e, "POST", strings.Replace(path, id, strings.Repeat("f", 64), 1), "bob", "", pause, 404)
	for _, body := range []string{`{}`, `{"revision":0,"minutes":0}`, `{"revision":0,"minutes":1441}`, `{"revision":0,"minutes":10,"actor":"alice"}`} {
		limitsRequest(t, e, "POST", path, "bob", "", body, 400)
	}
	limitsRequest(t, e, "POST", path, "bob", "", pause, 200)
	limitsRequest(t, e, "POST", path, "bob", "", pause, 409)
	read()
	if p := view.Sessions[0].Pause; p == nil || p.Revision != 1 || p.Until == "" {
		t.Fatal("missing pause state")
	}
	blocked := sendTask(e, "kb", false)
	row := limitsLedgerEvent(t, e, blocked)
	var response struct {
		Error struct {
			Code   string
			Reason string
			ID     string `json:"request_id"`
			Until  string `json:"resets_at"`
			Next   string `json:"next_step"`
		}
	}
	if json.Unmarshal(blocked.Body.Bytes(), &response) != nil || blocked.Code != 429 || response.Error.Code != "session_paused" || response.Error.ID != row.RequestID || response.Error.Reason != "manual" || response.Error.Until == "" || response.Error.Next == "" || blocked.Header().Get("Retry-After") == "" || strings.Contains(blocked.Body.String(), "private-run") {
		t.Fatalf("pause response: %d %s", blocked.Code, blocked.Body)
	}
	if row.Status != "denied" || row.SessionKeyHash != id || row.SlotRevision != 1 || row.PriceSource != priceNoEgress || row.Microdollars == nil || *row.Microdollars != 0 || row.CostPending || row.AttemptsJSON != "[]" || hits.Load() != 1 {
		t.Fatalf("nonzero pause %+v", row)
	}
	assertPauseReceipt(t, e, row.RequestID)
	for _, api := range []struct{ prefix, user string }{{"portal", "bob"}, {"admin", "alice"}} {
		detail := limitsRequest(t, e, "GET", "/"+api.prefix+"/api/sessions/"+id, api.user, "", "", 200)
		var history struct {
			Steps []struct {
				ID     string `json:"request_id"`
				Reason string
			}
		}
		if json.Unmarshal(detail.Body.Bytes(), &history) != nil || len(history.Steps) != 2 || history.Steps[0].Reason != "" || history.Steps[1].ID != row.RequestID || history.Steps[1].Reason != "session_paused" {
			t.Fatalf("missing historical reason %s", detail.Body)
		}
	}
	if other := sendTask(e, "ka", false); other.Code != 200 || hits.Load() != 2 {
		t.Fatalf("blocked another owner %d", other.Code)
	}
	close(release)
	finished := <-done
	old := limitsLedgerEvent(t, e, finished)
	if finished.Code != 200 || !strings.Contains(finished.Body.String(), "[DONE]") || old.Microdollars == nil || *old.Microdollars != 18 || old.SessionKeyHash != id {
		t.Fatalf("old stream changed %+v", old)
	}
	limitsRequest(t, e, "DELETE", path, "carol", "", `{"revision":1}`, 404)
	limitsRequest(t, e, "DELETE", admin, "alice", "", `{"revision":1}`, 200)
	if w := sendTask(e, "kb", false); w.Code != 200 || hits.Load() != 3 {
		t.Fatalf("did not resume %d", w.Code)
	}
	for action, user := range map[string]string{"session.pause": "bob", "session.resume": "alice"} {
		rows, err := e.g.Access.SQLiteStore().QueryAuditEvents(t.Context(), access.AuditQuery{Action: action, Actor: user})
		if err != nil || len(rows) != 1 || rows[0].RequestID == "" {
			t.Fatalf("audit %s %+v %v", action, rows, err)
		}
	}
}

func TestSessionPauseExpiryAndProtocolScope(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	var advance atomic.Int64
	clock := func() time.Time { return now.Add(time.Duration(advance.Load())) }
	e.g.SetRouterClock(clock)
	hits := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
	first := sendTask(e, "kb", false)
	id := limitsLedgerEvent(t, e, first).SessionKeyHash
	if first.Code != 200 || id == "" {
		t.Fatalf("no task %d", first.Code)
	}
	path := "/admin/api/sessions/" + id + "/pause"
	const body = `{"revision":0,"minutes":1}`
	for _, tc := range []struct {
		origin, mime string
		want         int
	}{
		{"https://other.example", "application/json", 403}, {e.g.Cfg.PublicURL, "text/plain", 415},
	} {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Content-Type", tc.mime)
		session := httptest.NewRecorder()
		setSession(e.g, session, "alice", time.Hour)
		for _, c := range session.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("cookie guard %d want %d", rec.Code, tc.want)
		}
	}
	limitsRequest(t, e, "POST", path, "alice", "", body, 200)

	// A cold admission cache has to recover the exact revision and deadline.
	e.g.pauses = pauseCache{}
	if err := e.g.StartSessionPauses(t.Context()); err != nil {
		t.Fatal(err)
	}
	advance.Store(int64(59 * time.Second))
	blocked := sendTask(e, "kb", false)
	if blocked.Code != 429 || blocked.Header().Get("Retry-After") != "1" || hits.Load() != 1 {
		t.Fatalf("cold pause %d %v", blocked.Code, blocked.Header())
	}
	var counts atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		counts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"totalTokens":19}`)
	}))
	defer up.Close()
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-cnt", "team-gemini", "gemini-2.5-pro-exp", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	count := func() *httptest.ResponseRecorder {
		return doGeminiReq(t, e.requestHandler(), "POST", "/v1beta/models/team-gemini:countTokens",
			map[string]string{"X-Goog-Api-Key": "kb", "X-Tollarch-Run-Id": "private-run-1024"},
			map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "count"}}}}})
	}
	if r := count(); r.Code != 429 || counts.Load() != 0 || !strings.Contains(r.Body.String(), "session_paused") {
		t.Fatalf("count tokens %d %s", r.Code, r.Body)
	}
	msg := doGeminiReq(t, e.requestHandler(), "POST", "/v1/messages", map[string]string{
		"Authorization": "Bearer kb", "X-Tollarch-Run-Id": "private-run-1024", "Anthropic-Version": "2023-06-01"}, slotChat)
	var envelope struct {
		Type  string
		Error struct{ Code, Type string }
	}
	if msg.Code != 429 || json.Unmarshal(msg.Body.Bytes(), &envelope) != nil || envelope.Type != "error" || envelope.Error.Code != "session_paused" || envelope.Error.Type != "rate_limit_error" || hits.Load() != 1 {
		t.Fatalf("messages %d %s", msg.Code, msg.Body)
	}
	advance.Store(int64(time.Minute))
	if r := count(); r.Code != 200 || counts.Load() != 1 {
		t.Fatalf("did not expire %d %s", r.Code, r.Body)
	}
	if r := sendTask(e, "kb", false); r.Code != 200 || hits.Load() != 2 {
		t.Fatalf("chat did not recover %d", r.Code)
	}
	limitsRequest(t, e, "DELETE", path, "alice", "", `{"revision":1}`, 409)
	rows, err := e.g.Access.SQLiteStore().QueryAuditEvents(t.Context(), access.AuditQuery{Action: "session.expire"})
	if err != nil || len(rows) != 1 || rows[0].TargetID != id {
		t.Fatalf("expiry audit %v %v", rows, err)
	}
}

func TestSessionPauseCountTokensBillingGroup(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	generationHits := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("refused count reached Gemini upstream: %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer up.Close()
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-cnt", "team-gemini", "gemini-2.5-pro", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	const assignment = "/admin/api/billing-groups/bob"
	current := svcJSON[access.BillingGroup](t, limitsRequest(t, e, "GET", assignment, "alice", "", "", 200))
	limitsRequest(t, e, "PUT", assignment, "alice", "", fmt.Sprintf(`{"primary_billing_group_id":"eng","revision":%q}`, current.Revision), 200)

	start := sendTask(e, "kb", false)
	if start.Code != http.StatusOK {
		t.Fatalf("could not start task: %d %s", start.Code, start.Body)
	}
	first := limitsLedgerEvent(t, e, start)
	run := derefString(first.RunID)
	if run == "" || run != first.SessionKeyHash || first.Microdollars == nil || *first.Microdollars <= 0 {
		t.Fatalf("expected a settled model request with a task ID, got %+v", first)
	}
	limitsRequest(t, e, "POST", "/admin/api/sessions/"+run+"/pause", "alice", "", `{"revision":0,"minutes":1}`, 200)

	query := "?from=" + now.AddDate(0, 0, -1).Format(time.DateOnly) +
		"&to=" + now.AddDate(0, 0, 1).Format(time.DateOnly) + "&run_id=" + run
	type billingReport struct {
		Totals  billingTotals            `json:"totals"`
		ByGroup map[string]billingTotals `json:"by_group"`
		Count   int                      `json:"count"`
	}
	report := func(t *testing.T, filter string) billingReport {
		t.Helper()
		return svcJSON[billingReport](t, limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query+filter, "alice", "", "", 200))
	}

	for _, mode := range []struct {
		name, group string
	}{
		{"assignment available", "eng"},
		{"assignment unavailable", ""},
	} {
		t.Run(mode.name, func(t *testing.T) {
			if mode.group == "" {
				// Fail just the assignment read, with authentication, pauses and the ledger intact.
				if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
					"ALTER TABLE principals RENAME COLUMN primary_billing_group_id TO unavailable_billing_group"); err != nil {
					t.Fatal(err)
				}
			}
			for _, route := range []struct{ name, path, body string }{
				{"Gemini", "/v1beta/models/team-gemini:countTokens", `{"contents":[{"role":"user","parts":[{"text":"count"}]}]}`},
				{"Anthropic", "/v1/messages/count_tokens", slotChat},
			} {
				for _, refusal := range []struct {
					code   string
					status int
					pin    string
				}{
					{"session_paused", http.StatusTooManyRequests, ""},
					{"invalid_session_pin", http.StatusBadRequest, "invalid-pin"},
				} {
					t.Run(route.name+"/"+refusal.code, func(t *testing.T) {
						w := doGeminiReq(t, e.requestHandler(), "POST", route.path, map[string]string{
							"Authorization": "Bearer kb", "X-Tollarch-Run-Id": "private-run-1024",
							"X-Tollarch-Channel": refusal.pin,
						}, route.body)
						e.g.Bus.Wait()
						reply := readActionable(t, w, refusal.status, refusal.code)
						if refusal.code == "session_paused" && (reply["type"] != "rate_limit_error" ||
							reply["reason"] != "manual" || reply["resets_at"] != now.Add(time.Minute).Format(time.RFC3339Nano) ||
							w.Header().Get("Retry-After") != "60" || w.Header().Get(retryHeader) != "true") {
							t.Errorf("wrong pause response: %v %s", w.Header(), w.Body)
						}
						row := limitsLedgerEvent(t, e, w)
						if group, task := derefString(row.BillingGroupID), derefString(row.RunID); group != mode.group || task != run {
							t.Errorf("ledger billing_group_id = %q, run_id = %q; want %q, %q", group, task, mode.group, run)
						}

						export := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query+"&request_id="+row.RequestID, "alice", "", "", 200)
						rows, err := csv.NewReader(export.Body).ReadAll()
						if err != nil || len(rows) != 2 {
							t.Fatalf("CSV has %d records, want header and one row, error = %v", len(rows), err)
						}
						cols := indexCSVColumns(rows[0])
						group, task := rows[1][cols["x_tollarch_billing_group_id"]], rows[1][cols["x_tollarch_run_id"]]
						if group != mode.group || task != run || rows[1][cols["x_tollarch_request_id"]] != row.RequestID {
							t.Errorf("CSV billing_group_id = %q, run_id = %q; want %q, %q for %s", group, task, mode.group, run, row.RequestID)
						}
					})
				}
			}
			all := report(t, "")
			eng := report(t, "&billing_group_id=eng")
			wantCount, wantGroups := 5, 1
			if mode.group == "" {
				wantCount, wantGroups = 9, 2
			}
			if all.Count != wantCount || len(all.ByGroup) != wantGroups ||
				all.ByGroup[mode.group].Requests[chargeNotBilled] < 2 ||
				all.Totals.SettledMicros["USD"] != *first.Microdollars ||
				eng.Count != 5 || eng.ByGroup["eng"].Requests[chargeNotBilled] < 2 {
				t.Errorf("task report = %+v, filtered to eng = %+v; want %d requests in %d billing groups and 5 requests in eng", all, eng, wantCount, wantGroups)
			}
		})
	}
	if got := generationHits.Load(); got != 1 {
		t.Errorf("generation upstream got %d requests, want only the task's initial request", got)
	}
}

func assertPauseReceipt(t *testing.T, e *env, id string) {
	t.Helper()
	member := limitsResponse(e, "GET", "/portal/api/usage", "bob", "", "")
	var usage struct{ Recent []memberUsageRow }
	if member.Code != 200 || json.Unmarshal(member.Body.Bytes(), &usage) != nil || strings.Contains(member.Body.String(), "alpha") || strings.Contains(member.Body.String(), "private-run") {
		t.Fatalf("unsafe member receipt %s", member.Body)
	}
	found := false
	for _, row := range usage.Recent {
		if row.RequestID == id {
			found = row.IsSlot && row.RequestedModel == "tollarch/coding" && row.Status == "denied" && row.Reason == "session_paused" && !row.CostPending
		}
	}
	if !found {
		t.Fatalf("missing member refusal %s", member.Body)
	}
	admin := limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "")
	var audit struct {
		Rows    []meter.Row
		Matched int
	}
	if admin.Code != 200 || json.Unmarshal(admin.Body.Bytes(), &audit) != nil || audit.Matched != 1 || len(audit.Rows) != 1 {
		t.Fatalf("admin receipt %s", admin.Body)
	}
	row := audit.Rows[0]
	if row.RequestID != id || row.Error != "session_paused" || row.SlotRevision != 1 || row.PriceSource != "no_egress" || row.Microdollars == nil || *row.Microdollars != 0 || row.CostPending || len(row.Attempts) != 0 {
		t.Fatalf("wrong trace %+v", row)
	}
}

func TestSessionPausePreservesStaticAccessDenial(t *testing.T) {
	e := limitsFixture(t)
	denied := func() meter.LedgerEvent {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(limitsChat))
		r.Header.Set("Authorization", "Bearer kc")
		r.Header.Set("X-Tollarch-Run-Id", "refused-static")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != 403 || w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), "session_paused") {
			t.Fatalf("disclosed pause %d %s", w.Code, w.Body)
		}
		row := limitsLedgerEvent(t, e, w)
		if row.Status != "denied" || row.PriceSource != "no_egress" || row.Capability != "model:mock/echo" || row.Microdollars == nil || *row.Microdollars != 0 || row.AttemptsJSON != "[]" || row.SessionKeyHash == "" {
			t.Fatalf("access receipt %+v", row)
		}
		return row
	}
	before := denied()
	limitsRequest(t, e, "POST", "/portal/api/sessions/"+before.SessionKeyHash+"/pause", "carol", "", `{"revision":0,"minutes":15}`, 200)
	after := denied()
	if after.SessionKeyHash != before.SessionKeyHash || after.RequestID == before.RequestID || after.ErrorCode != before.ErrorCode {
		t.Fatalf("access changed %+v vs %+v", before, after)
	}
}

type pauseRevocationBody struct {
	*strings.Reader
	beforeRead func()
}

func (b *pauseRevocationBody) Read(p []byte) (int, error) {
	if b.beforeRead != nil {
		b.beforeRead()
		b.beforeRead = nil
	}
	return b.Reader.Read(p)
}

func TestSessionPauseRevocationDuringDecode(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("paused_%t", paused), func(t *testing.T) {
			e := limitsFixture(t)
			hits := slotRoute(t, e, "alpha", 1000000, poolReply(chatAPI))
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
			id := limitsLedgerEvent(t, e, sendTask(e, "kb", false)).SessionKeyHash
			if paused {
				limitsRequest(t, e, "POST", "/portal/api/sessions/"+id+"/pause", "bob", "", `{"revision":0,"minutes":15}`, 200)
			}
			body := &pauseRevocationBody{Reader: strings.NewReader(slotChat), beforeRead: func() {
				if _, _, err := e.g.Access.Offboard(t.Context(), "bob", access.AuditEvent{}); err != nil {
					t.Fatal(err)
				}
			}}
			r := httptest.NewRequest("POST", "/v1/chat/completions", body)
			r.Header.Set("Authorization", "Bearer kb")
			r.Header.Set("X-Tollarch-Run-Id", "private-run-1024")
			rec := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(rec, r)
			e.g.Bus.Wait()
			reqID := rec.Header().Get("X-Tollarch-Request-Id")
			rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: reqID})
			if rec.Code != 401 || reqID == "" || hits.Load() != 1 || rec.Header().Get("Retry-After") != "" || strings.Contains(rec.Body.String(), "session_paused") {
				t.Fatalf("failure %s", rec.Body)
			}
			if err != nil || len(rows) != 1 || rows[0].Status != "denied" || rows[0].SessionKeyHash != id || rows[0].SlotRevision != 1 {
				t.Fatalf("missing revocation refusal for originally authenticated principal: %+v", rows)
			}
		})
	}
}

// Runs share a cache key on purpose. A pause stops the one that it names, and the
// costs of each are its own.
func TestSharedCacheKeyDoesNotJoinRuns(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
		var account access.ServiceAccount
		var agent struct{ Key string }
		read := func(w *httptest.ResponseRecorder, to any) {
			t.Helper()
			if err := json.Unmarshal(w.Body.Bytes(), to); err != nil {
				t.Fatalf("%v: %s", err, w.Body)
			}
		}
		read(limitsRequest(t, e, "POST", svcPath, "alice", "", `{"revision":0,"name":"agent","owner":"alice","groups":["eng"]}`, 201), &account)
		read(limitsRequest(t, e, "POST", svcPath+"/"+account.ID+"/keys", "alice", "", fmt.Sprintf(`{"revision":%d,"name":"ci"}`, account.Revision), 201), &agent)

		body := strings.Replace(slotChat, `"messages"`, `"prompt_cache_key":"shared-cache-7","messages"`, 1)
		send := func(key, header, value string, want int) meter.LedgerEvent {
			t.Helper()
			r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+key)
			if header != "" {
				r.Header.Set(header, value)
			}
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			if w.Code != want {
				t.Fatalf("%s %q: %d, want %d: %s", header, value, w.Code, want, w.Body)
			}
			return limitsLedgerEvent(t, e, w)
		}
		pause := func(id string) {
			t.Helper()
			limitsRequest(t, e, "POST", "/admin/api/sessions/"+id+"/pause", "alice", "", `{"revision":0,"minutes":20}`, 200)
		}
		for _, key := range []string{"kb", agent.Key} { // the second starts while the same runs of the first are paused
			for _, header := range []string{"X-Tollarch-Run-Id", "Session-Id"} {
				a, b, unmarked := send(key, header, "run-a", 200), send(key, header, "run-b", 200), send(key, "", "", 200)
				if a.SessionKeyHash == "" || b.SessionKeyHash == "" || a.SessionKeyHash == b.SessionKeyHash || unmarked.SessionKeyHash != "" {
					t.Fatalf("%s: runs %q and %q, unmarked %q", header, a.SessionKeyHash, b.SessionKeyHash, unmarked.SessionKeyHash)
				}
				var detail struct{ Session struct{ Requests int } }
				read(limitsRequest(t, e, "GET", "/admin/api/sessions/"+a.SessionKeyHash, "alice", "", "", 200), &detail)
				if detail.Session.Requests != 1 {
					t.Errorf("%s: %d requests in the first run", header, detail.Session.Requests)
				}
				pause(a.SessionKeyHash)
				send(key, header, "run-a", 429)
				send(key, header, "run-b", 200)
				send(key, "", "", 200)
			}
		}

		// An earlier version took the cache key for a session. Its pause stops nobody now.
		old := e.g.traceKey.task(&access.Principal{User: "bob"}, "client_native", "prompt_cache_key", "shared-cache-7")
		row := send("kb", "", "", 200)
		if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE ledger_events SET session_key_hash = ?, session_source = ? WHERE request_id = ?`), old.hash, old.source, row.RequestID); err != nil {
			t.Fatal(err)
		}
		pause(old.hash)
		send("kb", "", "", 200)
		send("kb", "X-Tollarch-Run-Id", "run-c", 200)
	})
}
