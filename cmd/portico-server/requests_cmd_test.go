package main

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
)

func TestRequestsCommand(t *testing.T) {
	var query string
	reply := `{"requests":[{"time":"2026-12-22T15:20:00Z","request_id":"r1","user":"bob","key":"k\u001b[2J\tx","client":"codex","client_version":"0.46.0","client_ip":"203.0.113.7","model":"m","provider":"P","status":"ok","http_status":200,"calls":1,"upload":{"bytes":149504,"ms":17100},"first_byte_ms":900,"latency_ms":3600}]}`
	path := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/requests" {
			http.Error(w, "unexpected", 500)
			return
		}
		query = r.URL.Query().Encode()
		w.Write([]byte(reply))
	})
	var stdout, stderr bytes.Buffer
	if err := runRequests([]string{"-socket", path, "-key", "k", "-since", "2h", "-id", "r1"}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if query != "key=k&request_id=r1&since=2h" {
		t.Fatalf("query %q", query)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "UPLOAD MS") || strings.ContainsAny(stdout.String(), "\x1b\t") {
		t.Fatalf("table %q", stdout.String())
	}
	if got := strings.Join(strings.Fields(lines[1]), " "); got != "2026-12-22 15:20:00 r1 bob k [2J x codex 0.46.0 203.0.113.7 m P ok 200 146.0 17100 900 3600 -" {
		t.Fatalf("row %q", got)
	}
	stdout.Reset()
	if err := runRequests([]string{"-socket", path, "-json"}, &stdout, &stderr); err != nil || !strings.Contains(stdout.String(), `"ms": 17100`) {
		t.Fatalf("%v %s", err, stdout.String())
	}
	reply = `{"requests":[]}`
	stdout.Reset()
	if err := runRequests([]string{"-socket", path}, &stdout, &stderr); err != nil || stdout.Len() != 0 || !strings.Contains(stderr.String(), "no matching requests") {
		t.Fatalf("%v %q %q", err, stdout.String(), stderr.String())
	}
	if err := runRequests([]string{"-socket", path, "stray"}, &stdout, &stderr); err == nil {
		t.Fatal("a stray argument was accepted")
	}
}

func TestRequestsRejectsBlankFilters(t *testing.T) {
	path := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("blank filter reached the operator")
		w.Write([]byte(`{"requests":[]}`))
	})
	for _, name := range []string{"user", "id", "key", "session", "status", "since", "until", "limit"} {
		for _, blank := range []string{"", " \t\n", "\u00a0", "\u3000"} {
			var stdout, stderr bytes.Buffer
			err := runRequests([]string{"-socket", path, "-" + name + "=" + blank, "-json"}, &stdout, &stderr)
			if err == nil || !strings.Contains(err.Error(), "-"+name) || stdout.Len() != 0 {
				t.Errorf("-%s=%q: got error %v and output %q", name, blank, err, stdout.String())
			}
		}
	}
}
