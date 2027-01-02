package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A pause does not end by itself, so status names it instead of a reset time.
func TestStatusNamesAPause(t *testing.T) {
	replies := map[string]string{
		"/connect/login":      loginStartBody,
		"/connect/login/poll": `{"status":"approved","key":"` + loginTestKey + `","account":"Alice"}`,
		"/portal/api/me":      `{"principal":{"user":"alice"},"currency":{"display":"USD","rates":{}}}`,
		"/portal/api/me/limits": `{"limits":[
			{"layer":"key","period":"total","currency":"USD","limit":0,"spent":0,"held":0,"remaining":0,"resets_at":"0001-01-01T00:00:00Z"},
			{"layer":"group","label":"Engineering","period":"daily","currency":"USD","limit":5000000,"spent":5000000,"held":0,"remaining":0,"resets_at":"2026-12-26T00:00:00Z"},
			{"layer":"person","period":"monthly","currency":"USD","limit":0,"spent":2000000,"held":0,"remaining":0,"resets_at":"2027-01-01T00:00:00Z"}]}`,
		"/portal/api/slots": `{"slots":[]}`, "/portal/api/models": `{"models":[]}`, "/v1/models": `{"data":[]}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = w.Write([]byte(replies[r.URL.Path]))
	}))
	defer srv.Close()
	loginHome(t)
	if out, err := runLogin("--base", srv.URL, "--allow-http"); err != nil {
		t.Fatalf("sign in: %v\n%s", err, out)
	}
	var out bytes.Buffer
	if err := run([]string{"status"}, strings.NewReader(""), &out, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"  Spending paused (Personal). New requests are refused until an administrator resumes it.\n",
		"  New requests are refused: Daily limit (From group · Engineering) — spending limit reached (Resets 2026-12-26 00:00 UTC)\n",
		"  - Daily limit (From group · Engineering): $0.00 left · $5.00 of $5.00 used · Resets 2026-12-26 00:00 UTC\n",
		// The limit of a key cannot be paused, so nobody can resume it.
		"  New requests are refused: Total key limit (Personal key) — spending limit reached\n",
		"  - Total key limit (Personal key): $0.00 left · $0.00 of $0.00 used\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "2027-01-01") || strings.Count(out.String(), "paused") != 1 {
		t.Errorf("status promises that a pause ends, or pauses a key:\n%s", out.String())
	}
}
