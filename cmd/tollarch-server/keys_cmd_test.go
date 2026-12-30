package main

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/gateway"
)

func fakeOperatorSocket(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "op.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return path
}

func TestKeysCreatePrintsOnlyTheKeyOnStdout(t *testing.T) {
	var got gateway.OperatorKeyRequest
	path := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/keys" {
			http.Error(w, "unexpected", 500)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"key":"tla_secret","meta":{"id":"k1"}}`))
	})
	var stdout, stderr bytes.Buffer
	err := runKeys([]string{"create", "-socket", path, "-user", "bob", "-expires", "2h", "-models", "a, b", "-budget", "1.25"}, &stdout, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "tla_secret\n" || !strings.Contains(stderr.String(), `"k1"`) || strings.Contains(stderr.String(), "tla_secret") {
		t.Fatalf("stdout %q stderr %q", stdout.String(), stderr.String())
	}
	if got.User != "bob" || got.ExpiresIn != "2h" || strings.Join(got.AllowedModels, "|") != "a|b" || got.SubBudgetMicros == nil || *got.SubBudgetMicros != 1250000 || got.SubBudgetCurrency != "USD" {
		t.Fatalf("request %+v", got)
	}
}

func TestKeysCommandErrors(t *testing.T) {
	path := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error":{"message":"no such active user: nobody"}}`))
	})
	var out bytes.Buffer
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"server message": {[]string{"create", "-socket", path, "-user", "nobody"}, "no such active user"},
		"missing user":   {[]string{"list", "-socket", path}, "-user is required"},
		"missing id":     {[]string{"revoke", "-socket", path, "-user", "bob"}, "-id is required"},
		"bad budget":     {[]string{"create", "-socket", path, "-user", "bob", "-budget", "-1"}, "-budget"},
		"unknown sub":    {[]string{"rotate", "-socket", path, "-user", "bob"}, "unknown keys subcommand"},
		"no server":      {[]string{"list", "-socket", filepath.Join(t.TempDir(), "none.sock"), "-user", "bob"}, "operator socket"},
		"no subcommand":  {nil, "usage"},
	} {
		err := runKeys(tc.args, &out, &out)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
