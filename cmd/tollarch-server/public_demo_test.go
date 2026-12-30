package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPublicDemoOrigin(t *testing.T) {
	for _, bad := range []string{"http://example.org", "/", "https://example.org/a", "https://x@y", "https://a?q", "https://a#b", "//example.org"} {
		if _, err := publicDemoURL(bad); err == nil {
			t.Error(bad)
		}
	}
	if got, err := publicDemoURL("https://example.org:443/"); err != nil || got != "https://example.org:443" {
		t.Fatal(got, err)
	}
}

type publicStarts chan string

func (s publicStarts) Write(p []byte) (int, error) {
	if _, address, ok := strings.Cut(string(p), "Shared public demo at https://demo.invalid (listening on "); ok {
		s <- "http://" + strings.TrimSuffix(address, ")\n")
	}
	return len(p), nil
}

func clearDemoConfig(t *testing.T) {
	t.Helper()
	for _, key := range []string{"TOLLARCH_CONFIG", "TOLLARCH_DATABASE", "TOLLARCH_DATABASE_URL", "DATABASE_URL", "TOLLARCH_DATA_DIR"} {
		t.Setenv(key, "")
	}
}

func TestPublicDemoRestarts(t *testing.T) {
	clearDemoConfig(t)
	t.Setenv("TOLLARCH_DEMO_PUBLIC_URL", "https://demo.invalid")
	expire := make(chan func(), 1)
	defer func() { demoTimer = time.AfterFunc }()
	demoTimer = func(d time.Duration, stop func()) *time.Timer {
		if d != 24*time.Hour {
			t.Errorf("lifetime %s", d)
		}
		expire <- stop
		return time.AfterFunc(d, stop)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	starts := make(publicStarts, 2)
	done := make(chan error, 1)
	go func() { done <- runDemoWithContext(ctx, []string{"-listen", "127.0.0.1:0"}, starts) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	var previousKey string
	for life := 0; life < 2; life++ {
		select {
		case err := <-done:
			done <- nil
			t.Fatalf("stopped before start %d: %v", life, err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case base := <-starts:
			for method, want := range map[string]int{"GET": 200, "POST": 403} {
				req, err := http.NewRequestWithContext(ctx, method, base+"/auth/info", nil)
				if err != nil {
					t.Fatal(err)
				}
				res, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				var body struct {
					Mock  bool
					Error struct{ Code string }
				}
				err = json.NewDecoder(res.Body).Decode(&body)
				res.Body.Close()
				if err != nil || res.StatusCode != want || (method == "GET" && !body.Mock) || (method == "POST" && body.Error.Code != "public_demo_not_available") {
					t.Fatalf("%s: %d %+v %v", method, res.StatusCode, body, err)
				}
			}
			previousKey = exerciseSharedDemo(t, ctx, client, base, previousKey)
			if life == 0 {
				(<-expire)()
			}
		}
	}
}

func TestPublicDemoConflict(t *testing.T) {
	clearDemoConfig(t)
	t.Setenv("TOLLARCH_DEMO_PUBLIC_URL", "https://demo.invalid")
	dir := t.TempDir()
	file := filepath.Join(dir, "tollarch.db")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][2]string{
		{"-config", "file"}, {"TOLLARCH_CONFIG", "file"},
		{"TOLLARCH_DATABASE", file}, {"TOLLARCH_DATABASE", "sqlite://" + file}, {"TOLLARCH_DATABASE", "postgres://db.invalid/tollarch"},
		{"TOLLARCH_DATABASE_URL", "postgresql://db.invalid/tollarch"}, {"DATABASE_URL", "postgres://db.invalid/tollarch"}, {"TOLLARCH_DATA_DIR", dir},
	} {
		t.Run(tc[0]+" "+filepath.Base(tc[1]), func(t *testing.T) {
			args := []string{"serve", "-listen", "invalid"}
			if tc[0] == "-config" {
				args = append(args, "-config="+tc[1])
			} else {
				t.Setenv(tc[0], tc[1])
			}
			if err := dispatchOperatorCommand(args); err == nil || !strings.Contains(err.Error(), tc[0]) || !strings.Contains(err.Error(), "TOLLARCH_DEMO_PUBLIC_URL") {
				t.Fatal(err)
			}
		})
	}
}

// The image sets TOLLARCH_DATABASE. Without a file there it is no real gateway.
func TestPublicDemoDefaultImageCommand(t *testing.T) {
	clearDemoConfig(t)
	t.Setenv("TOLLARCH_DATABASE", filepath.Join(t.TempDir(), "tollarch.db"))
	t.Setenv("TOLLARCH_DEMO_PUBLIC_URL", "http://invalid.test")
	for _, args := range [][]string{{"serve"}, {"serve", "-public-url="}} {
		if err := dispatchOperatorCommand(args); err == nil || !strings.Contains(err.Error(), "HTTPS origin") {
			t.Fatalf("public demo did not reject insecure origin: %v", err)
		}
	}
}

// The test visitor has its own transport. The default one belongs to the
// running demo and cannot even dial the gateway's listening port.
func exerciseSharedDemo(t *testing.T, ctx context.Context, client *http.Client, base, previous string) string {
	t.Helper()
	var session *http.Cookie
	var key string
	call := func(method, path, body, header string, want int) (string, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", "https://demo.invalid")
		req.Header.Set("Content-Type", "application/json")
		if header == "Authorization" {
			req.Header.Set(header, "Bearer "+key)
		} else if header != "" {
			req.Header.Set(header, key)
		} else if session != nil {
			req.AddCookie(session)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want {
			var failure struct {
				Error struct{ Code, Type, Message string }
			}
			_ = json.Unmarshal(b, &failure)
			t.Fatalf("%s %s got %d want %d (%s %s %s): %v", method, path, res.StatusCode, want, failure.Error.Type, failure.Error.Code, failure.Error.Message, err)
		}
		if strings.HasPrefix(path, "/auth/login") {
			session = res.Cookies()[0]
		}
		return string(b), res.Header.Get("X-Tollarch-Request-Id")
	}
	login := func(user string) { call("POST", "/auth/login?user="+user, "{}", "", 204) }
	login("bob")
	if previous != "" {
		key = previous
		call("GET", "/v1/models", "", "Authorization", 401)
		keys, _ := call("GET", "/portal/api/keys", "", "", 200)
		if strings.Contains(keys, "visitor-marker") {
			t.Fatal("visitor key survived rotation")
		}
	}
	raw, _ := call("POST", "/portal/api/keys", `{"name":"visitor-marker"}`, "", 201)
	var created struct{ Key string }
	if json.Unmarshal([]byte(raw), &created) != nil || created.Key == "" {
		t.Fatal("no key")
	}
	key = created.Key
	call("GET", "/v1/models", "", "X-API-Key", 200)
	call("GET", "/admin/api/people", "", "Authorization", 403)
	call("POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"demo","version":"1"}}}`, "Authorization", 200)
	const chat = `{"model":"tollarch/coding","max_tokens":256,"messages":[{"role":"user","content":"Hello"}]}`
	_, id := call("POST", "/v1/chat/completions", chat, "Authorization", 200)
	// Too large is no broken upload: a client must not send the same body again.
	call("POST", "/v1/chat/completions", strings.Repeat(" ", 256<<10)+chat, "Authorization", 413)
	// An oversized tool name is rejected before dispatch and leaves no echoed error or ledger row.
	oversized, _ := call("POST", "/mcp", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mcp-demo-docs__`+strings.Repeat("<", 200_000)+`","arguments":{}}}`, "Authorization", 200)
	if !strings.Contains(oversized, `"-32602"`) && !strings.Contains(oversized, `-32602`) || strings.Contains(oversized, "<") || strings.Contains(oversized, `\u003c`) {
		t.Fatalf("unexpected oversized MCP reply (%d bytes): %.200s", len(oversized), oversized)
	}
	login("alice")
	if page, _ := call("GET", "/admin/api/audit?limit=50&include_config=0", "", "", 200); strings.Contains(page, `tool \u003c`) || len(page) > 400<<10 {
		t.Fatalf("unexpected audit page (%d bytes): contains oversized tool name=%v", len(page), strings.Contains(page, `tool \u003c`))
	}
	audit, _ := call("GET", "/admin/api/audit?request_id="+id, "", "", 200)
	if id == "" || !strings.Contains(audit, id) || strings.Contains(audit, key) {
		t.Fatal("missing request or exposed key")
	}
	for _, user := range []string{"alice", "bob"} {
		call("POST", "/admin/api/people/"+user+"/offboard", "{}", "", 403)
		call("POST", "/admin/api/people/"+user+"/sign-out", "{}", "", 403)
	}
	call("PUT", "/admin/api/groups/admins/members", `{"members":[]}`, "", 403)
	call("PUT", "/admin/api/groups/admins/members", `{"members":["alice","bob"]}`, "", 403)
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("outside provider contacted") }))
	defer canary.Close()
	refusal, _ := call("POST", "/admin/api/connections", fmt.Sprintf(`{"id":"outside","name":"Outside","base_url":%q,"proxy":"direct"}`, canary.URL), "", 403)
	if !strings.Contains(refusal, "simulated providers") {
		t.Fatal("missing demo explanation", refusal)
	}
	const limit = "/admin/api/limits/members/bob"
	raw, _ = call("GET", limit, "", "", 200)
	var config struct{ Revision int64 }
	if json.Unmarshal([]byte(raw), &config) != nil {
		t.Fatal("bad limit")
	}
	call("PUT", limit+"/pause", fmt.Sprintf(`{"revision":%d,"paused":true}`, config.Revision), "", 200)
	call("POST", "/v1/chat/completions", chat, "Authorization", 402)
	login("bob")
	call("GET", "/portal/api/me", "", "", 200)
	login("alice")
	call("GET", "/admin/api/people", "", "", 200)
	month := time.Now().UTC().Format("2006-01")
	billRaw, _ := call("GET", "/admin/api/usage/billing?month="+month, "", "", 200)
	if !strings.Contains(billRaw, `"by_group"`) || !strings.Contains(billRaw, `"engineering"`) {
		t.Fatal("missing billing report", billRaw)
	}
	bgRaw, _ := call("GET", "/admin/api/billing-groups/bob", "", "", 200)
	var bg struct {
		GroupID  string `json:"primary_billing_group_id"`
		Revision string `json:"revision"`
	}
	if json.Unmarshal([]byte(bgRaw), &bg) != nil || bg.GroupID != "engineering" || bg.Revision == "" {
		t.Fatalf("unexpected billing group: %s", bgRaw)
	}
	updatedRaw, _ := call("PUT", "/admin/api/billing-groups/bob", fmt.Sprintf(`{"primary_billing_group_id":"product","revision":%q}`, bg.Revision), "", 200)
	var updated struct {
		GroupID  string `json:"primary_billing_group_id"`
		Revision string `json:"revision"`
	}
	if json.Unmarshal([]byte(updatedRaw), &updated) != nil || updated.GroupID != "product" || updated.Revision == bg.Revision {
		t.Fatalf("unexpected updated billing group: %s", updatedRaw)
	}
	call("PUT", "/admin/api/billing-groups/bob", fmt.Sprintf(`{"primary_billing_group_id":"engineering","revision":%q}`, updated.Revision), "", 200)
	// The simulated provider is also the proxy of this account.
	reserve := slices.IndexFunc(demoModels, func(m demoModel) bool { return m.account == reserveAccount })
	if probe, _ := call("POST", "/admin/api/channels/"+demoModels[reserve].deployment()+"/probe", "{}", "", 200); !strings.Contains(probe, `"output_tokens"`) {
		t.Fatal(probe)
	}
	return key
}
