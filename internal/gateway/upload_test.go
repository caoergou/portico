package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func auditRowOf(t *testing.T, e *env, id string) auditedRow {
	t.Helper()
	w := limitsResponse(e, http.MethodGet, "/admin/api/audit?request_id="+id, "alice", "", "")
	var out struct {
		Rows []auditedRow `json:"rows"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out.Rows) != 1 {
		t.Fatalf("audit of %s: %d %s", id, w.Code, w.Body)
	}
	return out.Rows[0]
}

// A slow upload is counted on its own: the record, the member's row and the log.
func TestSlowUploadIsMeasured(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)

	body, pw := io.Pipe()
	go func() {
		_, _ = io.WriteString(pw, pinChat[:20])
		time.Sleep(120 * time.Millisecond)
		_, _ = io.WriteString(pw, pinChat[20:])
		_ = pw.Close()
	}()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", body)
	r.Header.Set("Authorization", "Bearer kb")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	row := auditRowOf(t, e, w.Header().Get("X-Tollarch-Request-Id"))
	if row.Upload == nil || row.Upload.Bytes != int64(len(pinChat)) || row.Upload.MS < 100 || row.Upload.MS > 10_000 {
		t.Fatalf("upload: %+v", row.Upload)
	}
	if !strings.Contains(log.String(), fmt.Sprintf("body_bytes=%d upload_ms=%d", len(pinChat), row.Upload.MS)) {
		t.Fatalf("log line lacks the upload: %s", log.String())
	}
}

// A body that never arrives completely leaves a record that says so, with no call.
func TestIncompleteUploadIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name, path, header string
		timeout            bool
		want               error
		end                string
	}{
		{"client stops", "/v1/messages", "x-api-key: kb", false, errUploadStopped, ""},
		{"too slow", "/v1/chat/completions", "Authorization: Bearer kb", true, errUploadTimeout, ""},
		{"gemini", "/v1beta/models/pool:generateContent", "x-goog-api-key: kb", true, errUploadTimeout, ""},
		{"embeddings", "/v1/embeddings", "Authorization: Bearer kb", true, errUploadTimeout, ""},
		// The JSON is complete, the announced body is not.
		{"messages, complete JSON", "/v1/messages", "x-api-key: kb", false, errUploadStopped, `"}],"max_tokens":9}`},
		{"chat, complete JSON", "/v1/chat/completions", "Authorization: Bearer kb", false, errUploadStopped, `"}]}`},
		{"chat, complete JSON, too slow", "/v1/chat/completions", "Authorization: Bearer kb", true, errUploadTimeout, `"}]}`},
		{"responses, complete JSON", "/v1/responses", "Authorization: Bearer kb", false, errUploadStopped, `"}],"input":"hi"}`},
		{"gemini, complete JSON", "/v1beta/models/pool:generateContent", "x-goog-api-key: kb", false, errUploadStopped, `"}]}`},
		{"embeddings, complete JSON", "/v1/embeddings", "Authorization: Bearer kb", false, errUploadStopped, `"}],"input":"hi"}`},
		{"rerank, complete JSON", "/v1/rerank", "Authorization: Bearer kb", false, errUploadStopped, `"}],"query":"hi","documents":["a"]}`},
		{"decisions, complete JSON", "/v1/decisions", "Authorization: Bearer kb", false, errUploadStopped, `"}]}`},
		{"speech, complete JSON", "/v1/audio/speech", "Authorization: Bearer kb", false, errUploadStopped, `"}],"input":"hi","voice":"v"}`},
		{"search, complete JSON", "/v1/search", "Authorization: Bearer kb", false, errUploadStopped, `"}],"query":"hi"}`},
		{"images, complete JSON", "/v1/images/generations", "Authorization: Bearer kb", true, errUploadTimeout, `"}],"prompt":"hi"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			west, east := pinPool(t, e, chatAPI)
			e.g.experimentalCapabilityHub.Store(true)
			srv := httptest.NewUnstartedServer(e.requestHandler())
			srv.Config.ReadTimeout = 300 * time.Millisecond
			if !tc.timeout {
				srv.Config.ReadTimeout = 20 * time.Second
			}
			srv.Start()
			defer srv.Close()
			c, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: x\r\n%s\r\nContent-Type: application/json\r\nContent-Length: 5000\r\n\r\n%s", tc.path, tc.header, `{"model":"pool","messages":[{"role":"user","content":"SECRET-WORDS`+tc.end)
			if tc.timeout {
				resp, err := http.ReadResponse(bufio.NewReader(c), nil)
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(resp.Body)
				if resp.StatusCode != http.StatusRequestTimeout || resp.Header.Get("X-Tollarch-Request-Id") == "" {
					t.Fatalf("%d %s", resp.StatusCode, raw)
				}
			} else {
				_ = c.(*net.TCPConn).CloseWrite()
			}
			var rows []meter.Row
			for end := time.Now().Add(5 * time.Second); len(rows) == 0 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				rows = mustLedgerRecent(t, e.g.Ledger, "bob", 5)
			}
			if len(rows) != 1 || rows[0].Error != tc.want.Error() || west.Load()+east.Load() != 0 {
				t.Fatalf("rows %+v", rows)
			}
			row := auditRowOf(t, e, rows[0].RequestID)
			if row.Cause != causeUpload || row.Charge != "not_billed" || row.Observed.Kind != observedNotSent || row.Upload == nil || row.Upload.Bytes == 0 {
				t.Fatalf("record %+v upload %+v", row, row.Upload)
			}
			if raw, _ := json.Marshal(row); strings.Contains(string(raw), "SECRET-WORDS") {
				t.Fatalf("record holds the body: %s", raw)
			}
			if got := memberReasonForRow(rows[0]); got != "upload_incomplete" {
				t.Fatalf("member reason %q", got)
			}
		})
	}
}

// A token count leaves no record, whether it arrives or not.
func TestIncompleteTokenCountIsRefused(t *testing.T) {
	for _, tc := range []struct {
		api                modelAPI
		path, header, body string
	}{
		{messagesAPI, "/v1/messages/count_tokens", "x-api-key", `{"model":"pool","messages":[{"role":"user","content":"hi"}]}`},
		{geminiAPI, "/v1beta/models/pool:countTokens", "x-goog-api-key", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := limitsFixture(t)
			pinPool(t, e, tc.api)
			r := httptest.NewRequest(http.MethodPost, tc.path, io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(io.ErrUnexpectedEOF)))
			r.Header.Set(tc.header, "kb")
			w := httptest.NewRecorder()
			e.g.Handler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			if w.Code != http.StatusRequestTimeout || !strings.Contains(w.Body.String(), "upload_incomplete") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
			if rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5); len(rows) != 0 {
				t.Fatalf("rows %+v", rows)
			}
		})
	}
}

// A trial in the console is a request like any other. A test by an administrator
// uses nothing of its body, and still waits for it.
func TestIncompleteTrialIsNotSent(t *testing.T) {
	const chat = `{"model":"pool","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct {
		path, key, body string
		records         int
	}{
		{"/portal/api/try", "kb", `{"model":"pool","prompt":"hi"}`, 1},
		{"/portal/api/try/chat/completions", "kb", chat, 1},
		{"/portal/api/try/messages", "kb", chat, 1},
		{"/portal/api/try/responses", "kb", `{"model":"pool","input":"hi"}`, 1},
		{"/admin/api/channels/east-deployment/probe", "ka", `{}`, 0},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := limitsFixture(t)
			west, east := pinPool(t, e, chatAPI)
			send := func(body io.Reader) *httptest.ResponseRecorder {
				r := httptest.NewRequest(http.MethodPost, tc.path, body)
				r.Header.Set("Authorization", "Bearer "+tc.key)
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				e.g.Bus.Wait()
				return w
			}
			w := send(io.MultiReader(strings.NewReader(tc.body), iotest.ErrReader(io.ErrUnexpectedEOF)))
			if w.Code != http.StatusRequestTimeout || !strings.Contains(w.Body.String(), "upload_incomplete") || west.Load()+east.Load() != 0 {
				t.Fatalf("%d after %d calls: %s", w.Code, west.Load()+east.Load(), w.Body)
			}
			rows := mustLedgerRecent(t, e.g.Ledger, "", 5)
			if len(rows) != tc.records {
				t.Fatalf("rows %+v", rows)
			}
			if tc.records == 1 {
				if row := auditRowOf(t, e, w.Header().Get("X-Tollarch-Request-Id")); row.Origin != meter.OriginTrial || row.Charge != "not_billed" || row.Observed.Kind != observedNotSent {
					t.Fatalf("record %+v", row)
				}
			}
			if w := send(strings.NewReader(tc.body)); west.Load()+east.Load() == 0 {
				t.Fatalf("a complete request was not sent: %d %s", w.Code, w.Body)
			}
		})
	}
}

// A body that arrived and is malformed or too large is not an upload failure.
func TestMalformedBodyIsNotAnUploadFailure(t *testing.T) {
	e := limitsFixture(t)
	for _, body := range []string{`{"model":`, `nonsense`, ``} {
		if w := pinCall(e, "kb", "/v1/chat/completions", body, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d %s", body, w.Code, w.Body)
		}
	}
	if rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5); len(rows) != 0 {
		t.Fatalf("rows %+v", rows)
	}
}

// Everything after the JSON was sent and is only space: nothing is missing.
func TestSpaceAfterTheBodyIsAccepted(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	for _, end := range []string{"\n", " \r\n\t", strings.Repeat(" ", 64<<10)} {
		if w := pinCall(e, "kb", "/v1/chat/completions", pinChat+end, nil); w.Code != http.StatusOK {
			t.Errorf("%d bytes of space: %d %s", len(end), w.Code, w.Body)
		}
	}
}

// A refusal names a public API field, and never a name the caller made up.
func TestRefusalNamesOnlyKnownFields(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	send := func(tool, top string) auditedRow {
		t.Helper()
		body := `{"model":"pool","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"f","input_schema":{"type":"object"}` + tool + `}]` + top + `}`
		w := pinCall(e, "kb", "/v1/messages", body, map[string]string{"anthropic-version": "2023-06-01"})
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s%s: %d %s", tool, top, w.Code, w.Body)
		}
		return auditRowOf(t, e, w.Header().Get("X-Tollarch-Request-Id"))
	}
	for _, tc := range []struct{ tool, top, want string }{
		{`,"eager_input_streaming":true`, ``, "tool.eager_input_streaming"},
		{``, `,"speed":"fast"`, "speed"},
	} {
		if row := send(tc.tool, tc.top); row.Cause != causeFormat || !strings.Contains(row.Error, tc.want) {
			t.Errorf("%s: cause %q, recorded %q", tc.want, row.Cause, row.Error)
		}
	}
	for _, tc := range [][2]string{{`,"my_private_field":1`, ``}, {``, `,"my_private_field":1`}} {
		if row := send(tc[0], tc[1]); strings.Contains(row.Error, "my_private_field") {
			t.Errorf("recorded a caller's name: %q", row.Error)
		}
	}
}

// The operator reads records by key, member, session and time, in both stores.
func TestOperatorRequests(t *testing.T) {
	run := func(t *testing.T, e *env) {
		pinPool(t, e, chatAPI)
		first := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"User-Agent": "codex/1.0"})
		if w := pinCall(e, "ka", "/v1/chat/completions", pinChat, nil); w.Code != http.StatusOK || first.Code != http.StatusOK {
			t.Fatalf("%d %d", first.Code, w.Code)
		}
		id := first.Header().Get("X-Tollarch-Request-Id")
		path := filepath.Join(t.TempDir(), "op.sock")
		stop, err := e.g.StartOperatorSocket(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		c := operatorTestClient(path)
		list := func(query string) []OperatorRequest {
			t.Helper()
			resp, err := c.Get("http://operator/v1/requests?" + query)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			var out struct {
				Requests []OperatorRequest `json:"requests"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
				t.Fatalf("%s: %d %v", query, resp.StatusCode, err)
			}
			return out.Requests
		}
		if got := list(""); len(got) != 2 || got[0].Time.Before(got[1].Time) {
			t.Fatalf("all: %+v", got)
		}
		got := list("request_id=" + id)
		if len(got) != 1 || got[0].User != "bob" || got[0].Upload == nil || got[0].Upload.Bytes != int64(len(pinChat)) || got[0].HTTPStatus != 200 || got[0].Calls != 1 || got[0].Provider == "" {
			t.Fatalf("one: %+v", got)
		}
		for query, want := range map[string]int{
			"user=bob": 1, "user=nobody": 0, "limit=1": 1, "status=error": 0, "since=1h&until=30m": 0, "since=1h": 2, "session=none": 0,
			"key=" + got[0].Key: 1, "key=" + got[0].KeyID: 1, "key=none": 0,
		} {
			if n := len(list(query)); n != want {
				t.Errorf("%s: %d records, want %d", query, n, want)
			}
		}
		for _, query := range []string{"limit=0", "limit=501", "limit=x", "since=soon", "since=-1h", "until=x"} {
			if status, _ := operatorDo(t, c, "GET", "/v1/requests?"+query, ""); status != http.StatusBadRequest {
				t.Errorf("%s: %d", query, status)
			}
		}
	}
	t.Run("memory", func(t *testing.T) { run(t, setup(t)) })
	t.Run("sqlite", func(t *testing.T) {
		e := setup(t)
		st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.g.Bus.Wait(); _ = st.Close() })
		if err := e.g.Ledger.AttachStore(st); err != nil {
			t.Fatal(err)
		}
		run(t, e)
	})
	t.Run("postgres", func(t *testing.T) { run(t, postgresFixture(t, postgresTestDSN(t))) })
}
