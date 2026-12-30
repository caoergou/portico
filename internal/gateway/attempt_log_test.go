package gateway

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A failed upstream attempt leaves one log line an operator can join to the
// request ID, without the upstream error body or the request content.
func TestFailedAttemptLogsStatusWithoutContent(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := setup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-Id", "req_upstream_1")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"echoed: private-prompt-text"}}`)
	}))
	t.Cleanup(upstream.Close)
	if _, err := e.g.saveChannel(Channel{ID: "failing", Name: "Failing", Protocol: "openai-chat",
		BaseURL: upstream.URL + "/v1", PublicModel: "pool", UpstreamModel: "m", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"pool","messages":[{"role":"user","content":"private-prompt-text"}]}`, nil)
	id := w.Header().Get("X-Tollarch-Request-Id")
	if w.Code == http.StatusOK || id == "" {
		t.Fatalf("want a failed request with an ID: %d %q", w.Code, id)
	}
	var attempt, access string
	for _, line := range strings.Split(logs.String(), "\n") {
		switch {
		case strings.Contains(line, `msg="model attempt failed"`):
			attempt = line
		case strings.Contains(line, "msg=http ") && strings.Contains(line, "/v1/chat/completions"):
			access = line
		}
	}
	for _, want := range []string{"request_id=" + id, "http_status=400", "provider_request_id=req_upstream_1", "upstream_model=m"} {
		if !strings.Contains(attempt, want) {
			t.Fatalf("attempt log %q lacks %q", attempt, want)
		}
	}
	if !strings.Contains(access, "request_id="+id) {
		t.Fatalf("access log %q lacks the request ID", access)
	}
	if strings.Contains(logs.String(), "private-prompt-text") {
		t.Fatalf("logs leaked request or upstream content:\n%s", logs.String())
	}
}

// The provider's error identifiers reach the attempt log so an operator can
// tell which field a provider rejected; free text in those fields does not.
func TestFailedAttemptLogsProviderErrorIdentifiers(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := setup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"InvalidParameter","param":"private-prompt-text here","message":"echoed: private-prompt-text"}}`)
	}))
	t.Cleanup(upstream.Close)
	if _, err := e.g.saveChannel(Channel{ID: "failing", Name: "Failing", Protocol: "openai-chat",
		BaseURL: upstream.URL + "/v1", PublicModel: "pool", UpstreamModel: "m", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"pool","messages":[{"role":"user","content":"private-prompt-text"}]}`, nil)
	if w.Code == http.StatusOK {
		t.Fatalf("want a failed request: %d", w.Code)
	}
	var attempt string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="model attempt failed"`) {
			attempt = line
		}
	}
	for _, want := range []string{"provider_error_type=invalid_request_error", "provider_error_code=InvalidParameter", `provider_error_param=""`} {
		if !strings.Contains(attempt, want) {
			t.Fatalf("attempt log %q lacks %q", attempt, want)
		}
	}
	if strings.Contains(logs.String(), "private-prompt-text") {
		t.Fatalf("logs leaked request or upstream content:\n%s", logs.String())
	}
}

func TestFailedAttemptLogsTheNamedUnsupportedField(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	e := setup(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"unsupported_parameter","param":null,"message":"Unsupported parameter: 'store' near 'privateword'"}}`)
	}))
	t.Cleanup(upstream.Close)
	if _, err := e.g.saveChannel(Channel{ID: "failing", Name: "Failing", Protocol: "openai-chat",
		BaseURL: upstream.URL + "/v1", PublicModel: "pool", UpstreamModel: "m", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	pinCall(e, "kb", "/v1/chat/completions", `{"model":"pool","messages":[{"role":"user","content":"privateword"}]}`, nil)
	if !strings.Contains(logs.String(), "provider_error_param=store") || strings.Contains(logs.String(), "privateword") {
		t.Fatalf("want only the known field in the log:\n%s", logs.String())
	}
}

func TestLogIdentifierKeepsOnlyIdentifiers(t *testing.T) {
	for in, want := range map[string]string{
		"InvalidParameter":       "InvalidParameter",
		"tools[0].function.name": "tools[0].function.name",
		"has space":              "",
		"引号":                     "",
		strings.Repeat("a", 65):  "",
	} {
		if got := logIdentifier(in, 64); got != want {
			t.Errorf("logIdentifier(%q) = %q, want %q", in, got, want)
		}
	}
}
