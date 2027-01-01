package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func assignTestBillingGroup(t *testing.T, e *env, user, group string) {
	t.Helper()
	current := limitsRequest(t, e, http.MethodGet, "/admin/api/billing-groups/"+user, "alice", "", "", http.StatusOK)
	var bg access.BillingGroup
	if err := json.Unmarshal(current.Body.Bytes(), &bg); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{
		"primary_billing_group_id": group,
		"revision":                 bg.Revision,
	})
	if err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, http.MethodPut, "/admin/api/billing-groups/"+user, "alice", "", string(body), http.StatusOK)
}

func sendBrokenUpload(e *env, path, authHeader, authValue, contentType, prefix string, extraHeaders http.Header) *httptest.ResponseRecorder {
	body := io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(io.ErrUnexpectedEOF))
	r := httptest.NewRequest(http.MethodPost, path, body)
	r.Header.Set(authHeader, authValue)
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for k, vals := range extraHeaders {
		for _, v := range vals {
			r.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	return w
}

// Every request path that records a failed upload must capture the task header
// and billing group before reading the body, matching a successful request.
func TestFailedUploadRecordsTaskIDAndBillingGroup(t *testing.T) {
	const (
		taskMarker = "upload-task"
		wantGroup  = "eng"
		multipart  = "--tollarch-boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\npool"
	)
	type pathCase struct {
		name        string
		path        string
		authHeader  string
		authValue   string
		contentType string
		prefix      string
	}
	cases := []pathCase{
		{"chat completions", "/v1/chat/completions", "Authorization", "Bearer kb", "application/json", `{"model":"pool","messages":[{"role":"user","content":"hi`},
		{"responses", "/v1/responses", "Authorization", "Bearer kb", "application/json", `{"model":"pool","input":"hi`},
		{"messages", "/v1/messages", "x-api-key", "kb", "application/json", `{"model":"pool","max_tokens":9,"messages":[{"role":"user","content":"hi`},
		{"gemini generateContent", "/v1beta/models/pool:generateContent", "x-goog-api-key", "kb", "application/json", `{"contents":[{"role":"user","parts":[{"text":"hi`},
		{"gemini streamGenerateContent", "/v1beta/models/pool:streamGenerateContent?alt=sse", "x-goog-api-key", "kb", "application/json", `{"contents":[{"role":"user","parts":[{"text":"hi`},
		{"decisions", "/v1/decisions", "Authorization", "Bearer kb", "application/json", `{"model":"pool","mode":"boolean","input":"hi`},
		{"embeddings", "/v1/embeddings", "Authorization", "Bearer kb", "application/json", `{"model":"pool","input":"hi`},
		{"rerank", "/v1/rerank", "Authorization", "Bearer kb", "application/json", `{"model":"pool","query":"hi","documents":["a`},
		{"audio transcriptions", "/v1/audio/transcriptions", "Authorization", "Bearer kb", "multipart/form-data; boundary=tollarch-boundary", multipart},
		{"audio translations", "/v1/audio/translations", "Authorization", "Bearer kb", "multipart/form-data; boundary=tollarch-boundary", multipart},
		{"audio speech", "/v1/audio/speech", "Authorization", "Bearer kb", "application/json", `{"model":"pool","input":"hi","voice":"alloy`},
		{"search", "/v1/search", "Authorization", "Bearer kb", "application/json", `{"query":"hi`},
		{"images", "/v1/images/generations", "Authorization", "Bearer kb", "application/json", `{"prompt":"hi`},
		{"portal try", "/portal/api/try", "Authorization", "Bearer kb", "application/json", `{"model":"pool","prompt":"hi`},
		{"portal try chat", "/portal/api/try/chat/completions", "Authorization", "Bearer kb", "application/json", `{"model":"pool","messages":[{"role":"user","content":"hi`},
		{"portal try responses", "/portal/api/try/responses", "Authorization", "Bearer kb", "application/json", `{"model":"pool","input":"hi`},
		{"portal try messages", "/portal/api/try/messages", "Authorization", "Bearer kb", "application/json", `{"model":"pool","max_tokens":9,"messages":[{"role":"user","content":"hi`},
		{"portal try decisions", "/portal/api/try/decisions", "Authorization", "Bearer kb", "application/json", `{"model":"pool","mode":"boolean","input":"hi`},
		{"portal try search", "/portal/api/try/search", "Authorization", "Bearer kb", "application/json", `{"query":"hi`},
		{"portal try images", "/portal/api/try/images/generations", "Authorization", "Bearer kb", "application/json", `{"prompt":"hi`},
	}

	e := limitsFixture(t)
	west, east := pinPool(t, e, chatAPI)
	e.g.experimentalCapabilityHub.Store(true)
	assignTestBillingGroup(t, e, "bob", wantGroup)

	// Reference successful requests establish the stored run_id hash for both headers.
	okRun := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Run-Id": taskMarker})
	if okRun.Code != http.StatusOK {
		t.Fatalf("reference X-Tollarch-Run-Id call failed: %d %s", okRun.Code, okRun.Body)
	}
	okRunEv := limitsLedgerEvent(t, e, okRun)
	wantRunID := derefString(okRunEv.RunID)
	if wantRunID == "" || derefString(okRunEv.BillingGroupID) != wantGroup {
		t.Fatalf("reference call missing attribution: run_id=%q billing_group_id=%q", wantRunID, derefString(okRunEv.BillingGroupID))
	}
	okSess := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Session-Id": taskMarker})
	if okSess.Code != http.StatusOK {
		t.Fatalf("reference X-Tollarch-Session-Id call failed: %d %s", okSess.Code, okSess.Body)
	}
	if got := derefString(limitsLedgerEvent(t, e, okSess).RunID); got != wantRunID {
		t.Fatalf("X-Tollarch-Session-Id hash %q != X-Tollarch-Run-Id hash %q", got, wantRunID)
	}
	hitsBefore := west.Load() + east.Load()

	for _, hdr := range []string{"X-Tollarch-Run-Id", "X-Tollarch-Session-Id"} {
		for _, tc := range cases {
			t.Run(hdr+"/"+tc.name, func(t *testing.T) {
				h := http.Header{}
				h.Set(hdr, taskMarker)
				w := sendBrokenUpload(e, tc.path, tc.authHeader, tc.authValue, tc.contentType, tc.prefix, h)
				if w.Code != http.StatusRequestTimeout {
					t.Fatalf("%s (%s): status = %d, want %d; body = %s", tc.path, hdr, w.Code, http.StatusRequestTimeout, w.Body)
				}
				reqID := w.Header().Get("X-Tollarch-Request-Id")
				if reqID == "" {
					t.Fatalf("%s (%s): missing X-Tollarch-Request-Id", tc.path, hdr)
				}
				ev := limitsLedgerEvent(t, e, w)
				if ev.Status != "error" {
					t.Errorf("%s (%s): ledger status = %q, want %q", tc.path, hdr, ev.Status, "error")
				}
				row := auditRowOf(t, e, reqID)
				if row.Cause != causeUpload {
					t.Errorf("%s (%s): cause = %q, want %q", tc.path, hdr, row.Cause, causeUpload)
				}
				if row.Charge != "not_billed" || row.Observed.Kind != observedNotSent {
					t.Errorf("%s (%s): charge=%q observed=%q, want not_billed/not_sent", tc.path, hdr, row.Charge, row.Observed.Kind)
				}
				if got := derefString(ev.RunID); got != wantRunID {
					t.Errorf("%s (%s): run_id = %q, want %q", tc.path, hdr, got, wantRunID)
				}
				if ev.SessionKeyHash != wantRunID || ev.SessionSource != "header" {
					t.Errorf("%s (%s): session=(%q, %q), want (%q, %q)", tc.path, hdr, ev.SessionKeyHash, ev.SessionSource, wantRunID, "header")
				}
				if got := derefString(ev.BillingGroupID); got != wantGroup {
					t.Errorf("%s (%s): billing_group_id = %q, want %q", tc.path, hdr, got, wantGroup)
				}
			})
		}
	}
	if got := west.Load() + east.Load(); got != hitsBefore {
		t.Fatalf("failed uploads reached upstream: %d extra calls", got-hitsBefore)
	}
}

// Service accounts follow the same pre-body task and billing-group capture,
// with a task hash isolated from human callers sending the same marker.
func TestFailedUploadRecordsTaskIDForServiceAccount(t *testing.T) {
	const (
		taskMarker = "svc-upload-task"
		wantGroup  = "design"
	)
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)

	created := svcJSON[struct {
		ID       string `json:"id"`
		Revision uint64 `json:"revision"`
	}](t, limitsRequest(t, e, http.MethodPost, "/admin/api/service-accounts", "alice", "",
		`{"revision":0,"name":"upload-runner","owner":"alice","groups":["eng"]}`, http.StatusCreated))
	agent := created.ID
	issued := svcJSON[struct {
		Key string `json:"key"`
	}](t, limitsRequest(t, e, http.MethodPost, "/admin/api/service-accounts/"+agent+"/keys", "alice", "",
		fmt.Sprintf(`{"name":"runner","revision":%d}`, created.Revision), http.StatusCreated))
	assignTestBillingGroup(t, e, agent, wantGroup)

	ok := pinCall(e, issued.Key, "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Run-Id": taskMarker})
	if ok.Code != http.StatusOK {
		t.Fatalf("reference service-account call failed: %d %s", ok.Code, ok.Body)
	}
	wantRunID := derefString(limitsLedgerEvent(t, e, ok).RunID)
	if wantRunID == "" {
		t.Fatal("reference service-account call missing run_id")
	}
	person := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Run-Id": taskMarker})
	if person.Code != http.StatusOK {
		t.Fatalf("reference member call failed: %d %s", person.Code, person.Body)
	}
	if got := derefString(limitsLedgerEvent(t, e, person).RunID); got == "" || got == wantRunID {
		t.Fatalf("member and service-account tasks must be distinct: %q, %q", got, wantRunID)
	}

	w := sendBrokenUpload(e, "/v1/chat/completions", "Authorization", "Bearer "+issued.Key, "application/json",
		`{"model":"pool","messages":[{"role":"user","content":"hi`, http.Header{"X-Tollarch-Run-Id": {taskMarker}})
	if w.Code != http.StatusRequestTimeout {
		t.Fatalf("service-account failed upload: status = %d, want 408; body = %s", w.Code, w.Body)
	}
	ev := limitsLedgerEvent(t, e, w)
	if ev.Status != "error" || auditRowOf(t, e, ev.RequestID).Cause != causeUpload {
		t.Fatalf("unexpected ledger status=%q", ev.Status)
	}
	if derefString(ev.RunID) != wantRunID || ev.SessionKeyHash != wantRunID || ev.SessionSource != "header" {
		t.Errorf("service-account run_id=%q session=(%q,%q), want %q/header", derefString(ev.RunID), ev.SessionKeyHash, ev.SessionSource, wantRunID)
	}
	if derefString(ev.BillingGroupID) != wantGroup {
		t.Errorf("service-account billing_group_id=%q, want %q", derefString(ev.BillingGroupID), wantGroup)
	}
}

// The billing report filtered by run_id and the matching CSV export both
// include failed uploads with their run_id, billing group, and known zero cost.
func TestFailedUploadAppearsInBillingReportAndCSVByRunID(t *testing.T) {
	const (
		taskMarker = "billing-upload"
		wantGroup  = "eng"
	)
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	assignTestBillingGroup(t, e, "bob", wantGroup)

	start := time.Now().UTC().Add(-time.Second)
	ok := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Run-Id": taskMarker})
	if ok.Code != http.StatusOK {
		t.Fatalf("reference call failed: %d %s", ok.Code, ok.Body)
	}
	wantRunID := derefString(limitsLedgerEvent(t, e, ok).RunID)
	if wantRunID == "" {
		t.Fatal("reference call missing run_id")
	}

	h := http.Header{"X-Tollarch-Run-Id": {taskMarker}}
	failedIDs := make([]string, 0, 4)
	for _, tc := range []struct {
		path, authHeader, authValue, prefix string
	}{
		{"/v1/chat/completions", "Authorization", "Bearer kb", `{"model":"pool","messages":[{"role":"user","content":"hi`},
		{"/v1beta/models/pool:generateContent", "x-goog-api-key", "kb", `{"contents":[{"role":"user","parts":[{"text":"hi`},
		{"/v1/decisions", "Authorization", "Bearer kb", `{"model":"pool","mode":"boolean","input":"hi`},
		{"/portal/api/try", "Authorization", "Bearer kb", `{"model":"pool","prompt":"hi`},
	} {
		w := sendBrokenUpload(e, tc.path, tc.authHeader, tc.authValue, "application/json", tc.prefix, h)
		if w.Code != http.StatusRequestTimeout {
			t.Fatalf("%s: status = %d, want 408", tc.path, w.Code)
		}
		failedIDs = append(failedIDs, w.Header().Get("X-Tollarch-Request-Id"))
	}
	end := time.Now().UTC().Add(time.Second)

	query := "?from=" + url.QueryEscape(start.Format(time.RFC3339Nano)) +
		"&to=" + url.QueryEscape(end.Format(time.RFC3339Nano)) +
		"&run_id=" + url.QueryEscape(wantRunID)

	var report struct {
		Count    int `json:"count"`
		Requests []struct {
			RequestID      string `json:"request_id"`
			BillingGroupID string `json:"billing_group_id"`
			RunID          string `json:"run_id"`
			CostMicros     *int64 `json:"cost_micros"`
			State          string `json:"state"`
		} `json:"requests"`
	}
	wReport := limitsRequest(t, e, http.MethodGet, "/admin/api/usage/billing"+query, "alice", "", "", http.StatusOK)
	if err := json.Unmarshal(wReport.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Count != 1+len(failedIDs) {
		t.Fatalf("billing report count = %d, want %d; body = %s", report.Count, 1+len(failedIDs), wReport.Body)
	}
	seenReport := map[string]bool{}
	for _, req := range report.Requests {
		seenReport[req.RequestID] = true
		if req.RunID != wantRunID || req.BillingGroupID != wantGroup {
			t.Errorf("billing report entry %s: run_id=%q billing_group_id=%q, want %q/%q", req.RequestID, req.RunID, req.BillingGroupID, wantRunID, wantGroup)
		}
	}
	for _, id := range failedIDs {
		if !seenReport[id] {
			t.Errorf("billing report missing failed upload %s", id)
		}
		for _, req := range report.Requests {
			if req.RequestID == id {
				if req.State != chargeNotBilled || req.CostMicros == nil || *req.CostMicros != 0 {
					t.Errorf("billing report failed upload %s: state=%q cost_micros=%v, want not_billed/0", id, req.State, req.CostMicros)
				}
			}
		}
	}

	wCSV := limitsRequest(t, e, http.MethodGet, "/admin/api/usage/export.csv"+query, "alice", "", "", http.StatusOK)
	records, err := csv.NewReader(strings.NewReader(wCSV.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1+1+len(failedIDs) {
		t.Fatalf("CSV rows = %d, want %d", len(records), 2+len(failedIDs))
	}
	cols := indexCSVColumns(records[0])
	byID := map[string][]string{}
	for _, rec := range records[1:] {
		byID[rec[cols["x_tollarch_request_id"]]] = rec
	}
	for _, id := range failedIDs {
		rec := byID[id]
		if rec == nil {
			t.Errorf("CSV missing failed upload %s", id)
			continue
		}
		if rec[cols["x_tollarch_run_id"]] != wantRunID {
			t.Errorf("CSV %s x_tollarch_run_id = %q, want %q", id, rec[cols["x_tollarch_run_id"]], wantRunID)
		}
		if rec[cols["x_tollarch_billing_group_id"]] != wantGroup {
			t.Errorf("CSV %s x_tollarch_billing_group_id = %q, want %q", id, rec[cols["x_tollarch_billing_group_id"]], wantGroup)
		}
		if rec[cols["BilledCost"]] != "0.000000" || rec[cols["x_tollarch_cost_pending"]] != "false" || rec[cols["x_tollarch_charge"]] != chargeNotBilled {
			t.Errorf("CSV %s cost cells = (%q, pending=%q, charge=%q), want (0.000000, false, not_billed)",
				id, rec[cols["BilledCost"]], rec[cols["x_tollarch_cost_pending"]], rec[cols["x_tollarch_charge"]])
		}
	}
}

// A failed upload without any task header is still recorded without a run_id.
func TestFailedUploadWithoutTaskHeaderHasNoRunID(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	assignTestBillingGroup(t, e, "bob", "eng")

	for _, tc := range []struct {
		path, authHeader, authValue, prefix string
	}{
		{"/v1/chat/completions", "Authorization", "Bearer kb", `{"model":"pool","messages":[{"role":"user","content":"hi`},
		{"/v1beta/models/pool:generateContent", "x-goog-api-key", "kb", `{"contents":[{"role":"user","parts":[{"text":"hi`},
		{"/v1/decisions", "Authorization", "Bearer kb", `{"model":"pool","mode":"boolean","input":"hi`},
		{"/portal/api/try", "Authorization", "Bearer kb", `{"model":"pool","prompt":"hi`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := sendBrokenUpload(e, tc.path, tc.authHeader, tc.authValue, "application/json", tc.prefix, nil)
			if w.Code != http.StatusRequestTimeout {
				t.Fatalf("%s: status = %d, want 408", tc.path, w.Code)
			}
			ev := limitsLedgerEvent(t, e, w)
			if ev.Status != "error" || auditRowOf(t, e, ev.RequestID).Cause != causeUpload {
				t.Fatalf("%s: unexpected status=%q", tc.path, ev.Status)
			}
			if ev.RunID != nil || ev.SessionKeyHash != "" || ev.SessionSource != "" {
				t.Errorf("%s: got run_id=%v session=(%q,%q), want none", tc.path, ev.RunID, ev.SessionKeyHash, ev.SessionSource)
			}
			if derefString(ev.BillingGroupID) != "eng" {
				t.Errorf("%s: billing_group_id = %q, want eng", tc.path, derefString(ev.BillingGroupID))
			}
		})
	}
}

// Invalid explicit task headers leave the upload failure answered 408 and
// recorded with no run_id and session_source="ambiguous".
func TestFailedUploadWithInvalidTaskHeaderIsAmbiguous(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	assignTestBillingGroup(t, e, "bob", "eng")

	invalidHeaders := []struct {
		name string
		hdr  http.Header
	}{
		{"both headers", http.Header{"X-Tollarch-Run-Id": {"a"}, "X-Tollarch-Session-Id": {"a"}}},
		{"repeated header", http.Header{"X-Tollarch-Run-Id": {"a", "b"}}},
		{"comma", http.Header{"X-Tollarch-Run-Id": {"a,b"}}},
		{"space", http.Header{"X-Tollarch-Run-Id": {"has space"}}},
		{"control char", http.Header{"X-Tollarch-Run-Id": {"bad\tval"}}},
		{"over 4096 bytes", http.Header{"X-Tollarch-Run-Id": {strings.Repeat("x", 4097)}}},
	}
	for _, path := range []string{"/v1/chat/completions", "/v1/embeddings"} {
		for _, tc := range invalidHeaders {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				w := sendBrokenUpload(e, path, "Authorization", "Bearer kb", "application/json", `{"model":"pool","input":"hi`, tc.hdr)
				if w.Code != http.StatusRequestTimeout {
					t.Fatalf("%s (%s): status = %d, want 408; body = %s", path, tc.name, w.Code, w.Body)
				}
				ev := limitsLedgerEvent(t, e, w)
				if ev.Status != "error" || auditRowOf(t, e, ev.RequestID).Cause != causeUpload {
					t.Fatalf("%s (%s): unexpected status=%q", path, tc.name, ev.Status)
				}
				if ev.RunID != nil || ev.SessionKeyHash != "" {
					t.Errorf("%s (%s): got run_id=%v hash=%q, want empty", path, tc.name, ev.RunID, ev.SessionKeyHash)
				}
				if ev.SessionSource != "ambiguous" {
					t.Errorf("%s (%s): session_source = %q, want ambiguous", path, tc.name, ev.SessionSource)
				}
				if derefString(ev.BillingGroupID) != "eng" {
					t.Errorf("%s (%s): billing_group_id = %q, want eng", path, tc.name, derefString(ev.BillingGroupID))
				}
			})
		}
	}
}

// Even a complete JSON object cannot contribute a marker until the upload
// finishes. After a complete upload, conflicting native markers cancel out.
func TestHeaderTaskClearedWhenBodyMarkerConflicts(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	body := `{"model":"pool","messages":[{"role":"user","content":"hi"}],"metadata":{"user_id":"{\"session_id\":\"beta\"}"}}`
	const path = "/v1/chat/completions"
	header := map[string]string{"X-Claude-Code-Session-Id": "alpha"}
	ok := pinCall(e, "kb", path, pinChat, header)
	if ok.Code != http.StatusOK {
		t.Fatalf("reference call failed: %d %s", ok.Code, ok.Body)
	}
	want := derefString(limitsLedgerEvent(t, e, ok).RunID)
	for _, withHeader := range []bool{false, true} {
		h := http.Header{}
		if withHeader {
			h.Set("X-Claude-Code-Session-Id", "alpha")
		}
		failed := sendBrokenUpload(e, path, "Authorization", "Bearer kb", "application/json", body, h)
		if failed.Code != http.StatusRequestTimeout {
			t.Fatalf("incomplete upload: %d %s", failed.Code, failed.Body)
		}
		ev := limitsLedgerEvent(t, e, failed)
		if withHeader {
			if want == "" || derefString(ev.RunID) != want || ev.SessionKeyHash != want || ev.SessionSource != "client_native" {
				t.Fatalf("lost client header on incomplete upload: %q/%q", ev.SessionKeyHash, ev.SessionSource)
			}
		} else if ev.RunID != nil || ev.SessionKeyHash != "" || ev.SessionSource != "" {
			t.Fatalf("incomplete upload used a body marker: %q/%q", ev.SessionKeyHash, ev.SessionSource)
		}
	}
	w := pinCall(e, "kb", path, body, header)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body)
	}
	ev := limitsLedgerEvent(t, e, w)
	if ev.RunID != nil || ev.SessionKeyHash != "" || ev.SessionSource != "" {
		t.Fatalf("conflicting header/body markers kept task: run_id=%v session=(%q,%q)", ev.RunID, ev.SessionKeyHash, ev.SessionSource)
	}
}

// Paths that intentionally do not record failed uploads remain unchanged even
// when a valid X-Tollarch-Run-Id is sent.
func TestUnrecordedFailedUploadsStayUnrecorded(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	e.g.experimentalCapabilityHub.Store(true)
	assignTestBillingGroup(t, e, "bob", "eng")

	for _, tc := range []struct {
		path, authHeader, authValue, prefix string
	}{
		{"/v1/messages/count_tokens", "x-api-key", "kb", `{"model":"pool","messages":[{"role":"user","content":"hi`},
		{"/v1beta/models/pool:countTokens", "x-goog-api-key", "kb", `{"contents":[{"role":"user","parts":[{"text":"hi`},
		{"/mcp", "Authorization", "Bearer kb", `{"jsonrpc":"2.0","id":1,"method":"tools/call"`},
		{"/admin/api/channels/east-deployment/probe", "Authorization", "Bearer ka", `{`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			w := sendBrokenUpload(e, tc.path, tc.authHeader, tc.authValue, "application/json", tc.prefix, http.Header{"X-Tollarch-Run-Id": {"unrecorded"}})
			if w.Code != http.StatusRequestTimeout {
				t.Fatalf("%s: status = %d, want 408; body = %s", tc.path, w.Code, w.Body)
			}
			rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 0 {
				t.Fatalf("%s: wrote %d ledger rows, want 0", tc.path, len(rows))
			}
		})
	}
}

// Failed model uploads record capability "model:" with the task hash; they must
// not make an existing task unpausable or unresumable, and a task with only
// failed uploads answers 404 to pause.
func TestFailedUploadDoesNotBreakSessionPauseOrResume(t *testing.T) {
	t.Run("completed then failed chat upload then pause", func(t *testing.T) {
		e := limitsFixture(t)
		west, east := pinPool(t, e, chatAPI)
		const marker = "pause-after-chat-upload"
		h := map[string]string{"X-Tollarch-Run-Id": marker}

		ok := pinCall(e, "kb", "/v1/chat/completions", pinChat, h)
		if ok.Code != http.StatusOK {
			t.Fatalf("initial call: %d %s", ok.Code, ok.Body)
		}
		taskID := derefString(limitsLedgerEvent(t, e, ok).RunID)
		if taskID == "" {
			t.Fatal("initial call missing run_id")
		}

		fail := sendBrokenUpload(e, "/v1/chat/completions", "Authorization", "Bearer kb", "application/json",
			`{"model":"pool","messages":[{"role":"user","content":"hi`, http.Header{"X-Tollarch-Run-Id": {marker}})
		if fail.Code != http.StatusRequestTimeout {
			t.Fatalf("failed chat upload: %d %s", fail.Code, fail.Body)
		}
		for path, user := range map[string]string{"/admin/api/sessions/": "alice", "/portal/api/sessions/": "bob"} {
			w := limitsRequest(t, e, http.MethodGet, path+taskID, user, "", "", http.StatusOK)
			var detail struct {
				Total int
				Steps []taskStep
			}
			if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || detail.Total != 1 ||
				len(detail.Steps) != 1 || detail.Steps[0].RequestID != ok.Header().Get("X-Tollarch-Request-Id") {
				t.Fatalf("unexpected session after upload failure: %v %s", err, w.Body)
			}
		}

		limitsRequest(t, e, http.MethodPost, "/admin/api/sessions/"+taskID+"/pause", "alice", "", `{"revision":0,"minutes":20}`, http.StatusOK)

		hitsBefore := west.Load() + east.Load()
		blocked := pinCall(e, "kb", "/v1/chat/completions", pinChat, h)
		if blocked.Code != http.StatusTooManyRequests || !strings.Contains(blocked.Body.String(), pauseCode) {
			t.Fatalf("paused call: %d %s", blocked.Code, blocked.Body)
		}
		if got := west.Load() + east.Load(); got != hitsBefore {
			t.Fatalf("paused call reached upstream: %d extra calls", got-hitsBefore)
		}
	})

	t.Run("completed then failed embeddings upload then pause", func(t *testing.T) {
		e := limitsFixture(t)
		west, east := pinPool(t, e, chatAPI)
		const marker = "pause-after-embeddings-upload"
		h := map[string]string{"X-Tollarch-Run-Id": marker}

		ok := pinCall(e, "kb", "/v1/chat/completions", pinChat, h)
		if ok.Code != http.StatusOK {
			t.Fatalf("initial call: %d %s", ok.Code, ok.Body)
		}
		taskID := derefString(limitsLedgerEvent(t, e, ok).RunID)

		fail := sendBrokenUpload(e, "/v1/embeddings", "Authorization", "Bearer kb", "application/json",
			`{"model":"pool","input":"hi`, http.Header{"X-Tollarch-Run-Id": {marker}})
		if fail.Code != http.StatusRequestTimeout {
			t.Fatalf("failed embeddings upload: %d %s", fail.Code, fail.Body)
		}

		limitsRequest(t, e, http.MethodPost, "/admin/api/sessions/"+taskID+"/pause", "alice", "", `{"revision":0,"minutes":20}`, http.StatusOK)

		hitsBefore := west.Load() + east.Load()
		blocked := pinCall(e, "kb", "/v1/chat/completions", pinChat, h)
		if blocked.Code != http.StatusTooManyRequests || !strings.Contains(blocked.Body.String(), pauseCode) {
			t.Fatalf("paused call after embeddings upload failure: %d %s", blocked.Code, blocked.Body)
		}
		if got := west.Load() + east.Load(); got != hitsBefore {
			t.Fatalf("paused call reached upstream: %d extra calls", got-hitsBefore)
		}
	})

	t.Run("paused then failed upload then resume", func(t *testing.T) {
		e := limitsFixture(t)
		pinPool(t, e, chatAPI)
		const marker = "resume-after-upload"
		h := map[string]string{"X-Tollarch-Run-Id": marker}

		ok := pinCall(e, "kb", "/v1/chat/completions", pinChat, h)
		if ok.Code != http.StatusOK {
			t.Fatalf("initial call: %d %s", ok.Code, ok.Body)
		}
		taskID := derefString(limitsLedgerEvent(t, e, ok).RunID)

		limitsRequest(t, e, http.MethodPost, "/admin/api/sessions/"+taskID+"/pause", "alice", "", `{"revision":0,"minutes":20}`, http.StatusOK)

		fail := sendBrokenUpload(e, "/v1/chat/completions", "Authorization", "Bearer kb", "application/json",
			`{"model":"pool","messages":[{"role":"user","content":"hi`, http.Header{"X-Tollarch-Run-Id": {marker}})
		if fail.Code != http.StatusRequestTimeout {
			t.Fatalf("failed upload while paused: %d %s", fail.Code, fail.Body)
		}

		limitsRequest(t, e, http.MethodDelete, "/admin/api/sessions/"+taskID+"/pause", "alice", "", `{"revision":1}`, http.StatusOK)

		resumed := pinCall(e, "kb", "/v1/chat/completions", pinChat, h)
		if resumed.Code != http.StatusOK {
			t.Fatalf("call after resume: %d %s", resumed.Code, resumed.Body)
		}
	})

	t.Run("task with only failed uploads answers 404 to pause", func(t *testing.T) {
		e := limitsFixture(t)
		pinPool(t, e, chatAPI)
		const marker = "only-failed-uploads"

		fail := sendBrokenUpload(e, "/v1/chat/completions", "Authorization", "Bearer kb", "application/json",
			`{"model":"pool","messages":[{"role":"user","content":"hi`, http.Header{"X-Tollarch-Run-Id": {marker}})
		if fail.Code != http.StatusRequestTimeout {
			t.Fatalf("failed upload: %d %s", fail.Code, fail.Body)
		}
		taskID := derefString(limitsLedgerEvent(t, e, fail).RunID)
		if taskID == "" {
			t.Fatal("failed upload missing run_id")
		}

		limitsRequest(t, e, http.MethodGet, "/admin/api/sessions/"+taskID, "alice", "", "", http.StatusNotFound)
		limitsRequest(t, e, http.MethodGet, "/portal/api/sessions/"+taskID, "bob", "", "", http.StatusNotFound)
		limitsRequest(t, e, http.MethodPost, "/admin/api/sessions/"+taskID+"/pause", "alice", "", `{"revision":0,"minutes":20}`, http.StatusNotFound)
		limitsRequest(t, e, http.MethodPost, "/portal/api/sessions/"+taskID+"/pause", "bob", "", `{"revision":0,"minutes":20}`, http.StatusNotFound)
	})
}
