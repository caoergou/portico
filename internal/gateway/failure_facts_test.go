package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &logs
}

// auditRecord reads the request record the way the console does.
func auditRecord(t *testing.T, e *env, id string) (auditedRow, string) {
	t.Helper()
	_, _, raw := e.do("GET", "/admin/api/audit?limit=1&request_id="+id, "ka", nil)
	var got struct {
		Rows []auditedRow `json:"rows"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Rows) != 1 {
		t.Fatalf("record of %s: %v %s", id, err, raw)
	}
	return got.Rows[0], raw
}

func TestFailedTestKeepsWhatHappened(t *testing.T) {
	const key = "test-provider-key-marker"
	reply := func(status int, contentType, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			w.Header().Set("X-Request-Id", "req_upstream_9")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()

	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		url     string
		timeout time.Duration
		cause   string
		kind    string
		reply   string
		want    meter.Attempt
	}{
		"rejected request": {
			handler: reply(400, "application/json", `{"error":{"message":"unknown field max_completion_tokens for `+key+`","type":"invalid_request_error","code":"InvalidParameter","param":"max_completion_tokens"}}`),
			cause:   causeProvider,
			kind:    observedHTTPError,
			reply:   `{"error":{"message":"unknown field max_completion_tokens for ` + model.SecretRemoved + `","type":"invalid_request_error","code":"InvalidParameter","param":"max_completion_tokens"}}`,
			want: meter.Attempt{HTTPStatus: 400, ErrorType: "invalid_request_error", ErrorCode: "InvalidParameter", ErrorParam: "max_completion_tokens",
				ProviderRequestID: "req_upstream_9", ReplyFormat: "json", ProviderMessage: "unknown field max_completion_tokens for [removed]"},
		},
		"invalid key": {
			handler: reply(401, "application/json", `{"error":{"message":"bad key","code":"invalid_api_key"}}`),
			cause:   causeKeyInvalid,
			kind:    observedHTTPError,
			reply:   `{"error":{"message":"bad key","code":"invalid_api_key"}}`,
			want:    meter.Attempt{HTTPStatus: 401, ErrorCode: "invalid_api_key", ProviderRequestID: "req_upstream_9", ReplyFormat: "json", ProviderMessage: "bad key", FailureClass: "key_invalid"},
		},
		"not JSON": {
			handler: reply(502, "text/html", "<html>private gateway page</html>"),
			cause:   causeProvider,
			kind:    observedHTTPError,
			reply:   "<html>private gateway page</html>",
			want:    meter.Attempt{HTTPStatus: 502, ProviderRequestID: "req_upstream_9", ReplyFormat: "other"},
		},
		"empty": {
			handler: reply(400, "application/json", ""),
			cause:   causeProvider,
			kind:    observedHTTPError,
			want:    meter.Attempt{HTTPStatus: 400, ProviderRequestID: "req_upstream_9", ReplyFormat: "empty"},
		},
		"connection refused": {url: refused.URL, cause: causeUnreachable, kind: observedNotConnected, want: meter.Attempt{FailureStage: model.StageConnect}},
		"TLS":                {url: untrusted.URL, cause: causeUnreachable, kind: observedNotConnected, want: meter.Attempt{FailureStage: model.StageTLS}},
		"no reply in time": {
			handler: func(_ http.ResponseWriter, r *http.Request) {
				// The server notices a closed connection only after the body is read.
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			},
			timeout: 50 * time.Millisecond,
			cause:   causeUncertain,
			kind:    observedGatewayTimeout,
			want:    meter.Attempt{FailureStage: model.StageNoReply, TimedOut: true},
		},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", key)
			url := tc.url
			if url == "" {
				up := httptest.NewServer(tc.handler)
				defer up.Close()
				url = up.URL
			}
			if tc.timeout != 0 {
				old := model.SetResponseHeaderTimeout(tc.timeout)
				defer model.SetResponseHeaderTimeout(old)
			}
			e := setup(t)
			c := testChannel(url)
			c.Enabled = false
			if _, err := e.g.saveChannel(c, true); err != nil {
				t.Fatal(err)
			}
			code, obj, raw := e.do("POST", "/admin/api/channels/east/probe", "ka", nil)
			if code == http.StatusOK {
				t.Fatalf("the test passed: %s", raw)
			}
			row, record := auditRecord(t, e, obj["request_id"].(string))
			if row.Cause != tc.cause || row.Observed.Kind != tc.kind || row.DetailsUnrecorded || len(row.Attempts) != 1 {
				t.Fatalf("cause %q, observed %q with %d attempts, want %q, %q: %s", row.Cause, row.Observed.Kind, len(row.Attempts), tc.cause, tc.kind, record)
			}
			got := row.Attempts[0]
			if got.Endpoint != strings.SplitN(url, "://", 2)[1]+"/v1/chat/completions" || got.Protocol != "openai-chat" || got.UpstreamModel != "deployment-v1" || !got.Test {
				t.Errorf("destination = %+v", got)
			}
			facts := meter.Attempt{HTTPStatus: got.HTTPStatus, ErrorType: got.ErrorType, ErrorCode: got.ErrorCode, ErrorParam: got.ErrorParam, ProviderRequestID: got.ProviderRequestID,
				ReplyFormat: got.ReplyFormat, ProviderMessage: got.ProviderMessage, FailureClass: got.FailureClass, FailureStage: got.FailureStage, TimedOut: got.TimedOut}
			if a, b := fmt.Sprintf("%+v", facts), fmt.Sprintf("%+v", tc.want); a != b {
				t.Errorf("facts\n got %s\nwant %s", a, b)
			}
			if strings.Contains(raw+record+logs.String(), key) {
				t.Error("the provider key leaked")
			}
			if strings.Contains(raw+logs.String(), "private gateway page") {
				t.Error("the reply left the record")
			}
			text := row.Exchanges[got.ID]
			if text.Request == nil || !strings.HasPrefix(text.Request.Start, "POST http") || !strings.Contains(text.Request.Body, "Reply with just OK.") ||
				!slices.Contains(text.Request.Headers, "authorization: Bearer "+model.SecretRemoved) {
				t.Errorf("request = %+v", text.Request)
			}
			switch {
			case tc.reply == "" && got.HTTPStatus == 0:
				if text.Reply != nil {
					t.Errorf("reply = %+v, want none", text.Reply)
				}
			case text.Reply == nil || text.Reply.Body != tc.reply || text.Reply.Omitted != "" || text.Reply.Start != fmt.Sprintf("HTTP/1.1 %d %s", got.HTTPStatus, http.StatusText(got.HTTPStatus)):
				t.Errorf("reply = %+v, want %s", text.Reply, tc.reply)
			}
			if !strings.Contains(logs.String(), `msg="model attempt failed" request_id=`+row.RequestID) {
				t.Error("the test left no failed-attempt log line")
			}
		})
	}
}

func TestOldTestRecordsSayDetailsAreMissing(t *testing.T) {
	old := meter.Row{Capability: "channel:probe/east", Status: "error", Error: "Provider returned HTTP 400. Check the channel credential, deployment and provider limits."}
	if cause := rowCause(old); cause != causeProvider || !untracedTest(old) {
		t.Fatalf("cause %q, untraced %v", cause, untracedTest(old))
	}
	refused := meter.Row{Capability: "channel:probe/east", Status: "denied", Error: "budget exhausted"}
	if cause := rowCause(refused); cause != causeLimit || untracedTest(refused) {
		t.Fatalf("cause %q, untraced %v", cause, untracedTest(refused))
	}
}

func TestRouteTestsStayOutOfTrafficStatistics(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadRequest) }))
	defer up.Close()
	e := setup(t)
	c := testChannel(up.URL)
	c.CredentialEnv = ""
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	e.do("POST", "/admin/api/channels/east/probe", "ka", nil)
	now := time.Now()
	attempts, rows := 0, 0
	if err := e.g.Ledger.VisitAttempts(t.Context(), now.Add(-time.Hour), now.Add(time.Hour), func(time.Time, string, []meter.Attempt) { attempts++ }); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.VisitStats(t.Context(), now.Add(-time.Hour), now.Add(time.Hour), func(meter.StatsRow) { rows++ }); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 || rows != 0 {
		t.Fatalf("a route test counted as traffic: %d attempts, %d rows", attempts, rows)
	}
}

func TestCleanProviderMessage(t *testing.T) {
	for in, want := range map[string]string{
		"key s3cr3t-value is wrong, s3cr3t-value": "key [removed] is wrong, [removed]",
		"line one\n\tline two\x00":                "line one line two",
		strings.Repeat("字", 700):                  strings.Repeat("字", 600) + "…",
	} {
		if got := cleanProviderMessage(in, "s3cr3t-value", ""); got != want {
			t.Errorf("got %q", got)
		}
	}
	other := "sk-proj-" + strings.Repeat("aB3dE5fG7h", 5)
	if got := cleanProviderMessage("used " + other + " here"); strings.Contains(got, other) || !strings.HasPrefix(got, "used ") || !strings.HasSuffix(got, " here") {
		t.Errorf("an unknown key stayed in %q", got)
	}
}
