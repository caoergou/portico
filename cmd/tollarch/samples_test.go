package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The Command line page of the console shows what each command prints. This test
// runs the commands against made-up data and compares every line with the page.
func TestCommandLinePageShowsRealOutput(t *testing.T) {
	const page = "../../web/src/pages/cli/samples.json"
	replies := map[string]string{
		"/connect/login":      loginStartBody,
		"/connect/login/poll": `{"status":"approved","key":"` + loginTestKey + `","account":"Alice"}`,
		"/portal/api/me": `{"principal":{"user":"alice","name":"Alice","groups":["Engineering"]},
			"currency":{"display":"CNY","rates":{"CNY":0.14}}}`,
		"/portal/api/me/limits": `{"limits":[{"layer":"person","period":"monthly","currency":"CNY",
			"limit":300000000,"spent":86200000,"held":0,"remaining":213800000,"resets_at":"2027-01-01T00:00:00Z"}]}`,
		"/portal/api/slots": `{"slots":[]}`,
		"/portal/api/models": `{"models":[
			{"id":"engineering-model","availability":"ready","claude_code":true,"client_protocols":["anthropic"],"price":{"currency":"USD","input":3,"output":15}},
			{"id":"quick","availability":"ready","client_protocols":["openai-chat","openai-responses"],"price":{"currency":"USD","input":1.25,"output":10}}]}`,
		"/portal/api/usage/daily": `{"by_capability":[{"capability":"model:engineering-model","calls":214,"cost":{"CNY":86.2}}]}`,
		"/portal/api/usage": `{"recent":[
			{"time":"2026-12-18T09:41:07Z","client":"claude-code","capability":"model:engineering-model","status":"ok","cost":{"CNY":0.42}},
			{"time":"2026-12-18T09:38:52Z","client":"codex","capability":"model:quick","status":"ok","cost":{"CNY":0.17}}]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := replies[r.URL.Path]
		if !ok {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	home, _ := loginHome(t)
	command := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(args, strings.NewReader(""), &out, &out); err != nil {
			t.Fatalf("tollarch %v: %v\n%s", args, err, out.String())
		}
		return strings.TrimSpace(strings.NewReplacer(srv.URL, "https://ai.example.com", home, "/home/alice").Replace(out.String()))
	}
	got := map[string]string{"tollarch login": command("login", "--base", srv.URL, "--allow-http")}
	for _, client := range []string{"codex", "claude"} {
		command("setup", client)
	}
	for _, name := range []string{"status", "usage", "models"} {
		got["tollarch "+name] = command(name)
	}
	got["tollarch reset claude"] = command("reset", "claude")

	raw, err := os.ReadFile(page)
	var shown map[string]string
	if err == nil {
		err = json.Unmarshal(raw, &shown)
	}
	for name, want := range got {
		if shown[name] != want {
			t.Errorf("%s in %s (%v) does not match the output:\n%s", name, page, err, want)
		}
	}
	if len(shown) != len(got) || t.Failed() {
		want, _ := json.MarshalIndent(got, "", "  ")
		t.Fatalf("%s should be:\n%s", page, want)
	}
}
