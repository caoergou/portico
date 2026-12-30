package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestHasDemoFlag(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"--demo"}, true},
		{[]string{"-demo"}, true},
		{[]string{"--demo", "-listen", ":8080"}, true},
		{[]string{"-listen", "127.0.0.1:0", "--demo=true"}, true},
		{[]string{"-config", "tollarch.yaml"}, false},
		{nil, false},
	}
	for _, tc := range cases {
		if got := hasDemoFlag(tc.args); got != tc.want {
			t.Fatalf("hasDemoFlag(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}

func TestDemoSandbox_ZeroKeyAirGappedEndToEnd(t *testing.T) {
	// Writing the month of data takes many times longer with the race detector on a busy machine.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pr, pw := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		defer pw.Close()
		errCh <- runDemoWithContext(ctx, []string{"--demo", "-listen", "127.0.0.1:0"}, pw)
	}()

	var bannerBuf strings.Builder
	sc := bufio.NewScanner(pr)
	bannerReady := make(chan struct{})
	go func() {
		for sc.Scan() {
			line := sc.Text()
			bannerBuf.WriteString(line + "\n")
			if strings.HasPrefix(line, "Ctrl+C") { // the last line
				close(bannerReady)
			}
		}
		// Drain any trailing output until shutdown closes pw.
	}()

	select {
	case <-bannerReady:
	case err := <-errCh:
		t.Fatalf("demo exited before printing banner: %v\npartial banner:\n%s", err, bannerBuf.String())
	case <-time.After(2 * time.Minute):
		t.Fatalf("timed out waiting for demo startup banner:\n%s", bannerBuf.String())
	}

	banner := bannerBuf.String()
	for _, needle := range []string{"Open     http://localhost:", "Alice", "Bob", "tla_demo_bob_", "curl ", "tollarch/coding", "X-Tollarch-Run-Id: demo-terminal", "[TRIGGER_429]"} {
		if !strings.Contains(banner, needle) {
			t.Fatalf("banner missing %q:\n%s", needle, banner)
		}
	}

	command, after, ok := strings.Cut(banner, "\n\nAdd ")
	if !ok || strings.Contains(command, "[TRIGGER_429]") || !strings.Contains(after, "[TRIGGER_429]") {
		t.Error("show a plain command before explaining how to trigger failover")
	}
	addrRe := regexp.MustCompile(`127\.0\.0\.1:[0-9]+`)
	addr := addrRe.FindString(banner)
	if addr == "" {
		t.Fatalf("could not extract bound 127.0.0.1:<port> from banner:\n%s", banner)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split host port %q: %v", addr, err)
	}

	keyRe := regexp.MustCompile(`tla_demo_bob_[0-9A-Za-z]+[0-9a-f]{8}`)
	demoKey := keyRe.FindString(banner)
	if demoKey == "" || !access.ValidateKeyFormat(demoKey) {
		t.Fatalf("extracted invalid demo key %q from banner:\n%s", demoKey, banner)
	}

	baseURL := "http://" + addr
	portalURL := "http://localhost:" + port
	client := &http.Client{Timeout: 30 * time.Second}

	// 1. /healthz
	resp, err := client.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", resp.StatusCode)
	}

	// 1b. /auth/info demo_keys & demo_accounts must all sign in cleanly (#306) and dry-run guardrails (#310)
	infoResp, err := client.Get(portalURL + "/auth/info")
	if err != nil {
		t.Fatalf("GET /auth/info: %v", err)
	}
	rawInfo, _ := io.ReadAll(infoResp.Body)
	infoResp.Body.Close()
	if infoResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /auth/info status = %d: %s", infoResp.StatusCode, string(rawInfo))
	}
	var authInfo struct {
		DemoKeys     []string `json:"demo_keys"`
		DemoAccounts []struct {
			Key   string `json:"key"`
			User  string `json:"user"`
			Name  string `json:"name"`
			Admin bool   `json:"admin"`
		} `json:"demo_accounts"`
	}
	if err := json.Unmarshal(rawInfo, &authInfo); err != nil {
		t.Fatalf("decode /auth/info: %v (%s)", err, string(rawInfo))
	}
	if len(authInfo.DemoKeys) != 3 || len(authInfo.DemoAccounts) != 4 {
		t.Fatalf("expected 3 demo keys and 4 demo_accounts matching mock SSO personas on /auth/info, got: %s", string(rawInfo))
	}
	for _, k := range authInfo.DemoKeys {
		meReq, _ := http.NewRequest(http.MethodGet, portalURL+"/portal/api/me", nil)
		meReq.Header.Set("Authorization", "Bearer "+k)
		meResp, err := client.Do(meReq)
		if err != nil {
			t.Fatalf("GET /portal/api/me for %s: %v", k, err)
		}
		rawMe, _ := io.ReadAll(meResp.Body)
		meResp.Body.Close()
		if meResp.StatusCode != http.StatusOK {
			t.Fatalf("demo key %q failed /portal/api/me with status=%d: %s", k, meResp.StatusCode, string(rawMe))
		}
		var keyMe struct {
			CanAdminister bool `json:"can_administer"`
		}
		if err := json.Unmarshal(rawMe, &keyMe); err != nil || keyMe.CanAdminister {
			t.Fatalf("personal demo key %q should authenticate as member workstation key (can_administer=false), got: %s", k, string(rawMe))
		}
	}
	for _, acct := range authInfo.DemoAccounts {
		jar, _ := cookiejar.New(nil)
		sessClient := &http.Client{Timeout: 30 * time.Second, Jar: jar}
		loginResp, err := sessClient.Get(portalURL + "/auth/login?user=" + acct.User)
		if err != nil {
			t.Fatalf("GET /auth/login?user=%s: %v", acct.User, err)
		}
		loginResp.Body.Close()
		meResp, err := sessClient.Get(portalURL + "/portal/api/me")
		if err != nil {
			t.Fatalf("GET /portal/api/me after session sign-in for %s: %v", acct.User, err)
		}
		rawMe, _ := io.ReadAll(meResp.Body)
		meResp.Body.Close()
		if meResp.StatusCode != http.StatusOK {
			t.Fatalf("session sign-in failed for %s (%d): %s", acct.User, meResp.StatusCode, string(rawMe))
		}
		var mePayload struct {
			CanAdminister bool `json:"can_administer"`
			Principal     struct {
				User  string `json:"user"`
				Name  string `json:"name"`
				Admin bool   `json:"admin"`
			} `json:"principal"`
		}
		if err := json.Unmarshal(rawMe, &mePayload); err != nil {
			t.Fatalf("decode /portal/api/me for %s: %v", acct.User, err)
		}
		if mePayload.Principal.User != acct.User || mePayload.Principal.Name != acct.Name || mePayload.CanAdminister != acct.Admin {
			t.Fatalf("demo session mismatch for %s: got %+v, want %+v", acct.User, mePayload, acct)
		}
		if acct.Admin {
			for _, adminPath := range []string{"/admin/api/stats/upstreams", "/admin/api/stats/flows", "/admin/api/guardrails"} {
				admResp, err := sessClient.Get(portalURL + adminPath)
				if err != nil {
					t.Fatalf("GET %s as demo admin: %v", adminPath, err)
				}
				admBody, _ := io.ReadAll(admResp.Body)
				admResp.Body.Close()
				if admResp.StatusCode != http.StatusOK {
					t.Fatalf("GET %s as demo admin = %d: %s", adminPath, admResp.StatusCode, string(admBody))
				}
			}
			// #309: Demo non-admin groups use UI-editable model_group_policies rather than static wildcards.
			entResp, err := sessClient.Get(portalURL + "/admin/api/entitlements")
			if err != nil {
				t.Fatalf("GET /admin/api/entitlements: %v", err)
			}
			rawEnt, _ := io.ReadAll(entResp.Body)
			entResp.Body.Close()
			var entPayload struct {
				Groups []struct {
					Name  string   `json:"name"`
					Admin bool     `json:"admin"`
					Allow []string `json:"allow"`
				} `json:"groups"`
			}
			if entResp.StatusCode != http.StatusOK || json.Unmarshal(rawEnt, &entPayload) != nil {
				t.Fatalf("GET /admin/api/entitlements = %d: %s", entResp.StatusCode, string(rawEnt))
			}
			for _, g := range entPayload.Groups {
				if g.Admin {
					continue
				}
				for _, wildcard := range []string{"model:*", "mcp:*", "tool:*", "skill:*"} {
					if slices.Contains(g.Allow, wildcard) {
						t.Fatalf("demo non-admin group %s must not carry static wildcard %q: %v", g.Name, wildcard, g.Allow)
					}
				}
			}
			chResp, err := sessClient.Get(portalURL + "/admin/api/channels")
			if err != nil {
				t.Fatalf("GET /admin/api/channels: %v", err)
			}
			rawCh, _ := io.ReadAll(chResp.Body)
			chResp.Body.Close()
			var chPayload struct {
				ModelSummaries map[string]struct {
					MemberGroups    []string `json:"member_groups"`
					InheritedGroups []string `json:"inherited_groups"`
				} `json:"model_summaries"`
			}
			if chResp.StatusCode != http.StatusOK || json.Unmarshal(rawCh, &chPayload) != nil {
				t.Fatalf("GET /admin/api/channels = %d: %s", chResp.StatusCode, string(rawCh))
			}
			sonnet := chPayload.ModelSummaries["demo-sonnet-5-6"]
			if !slices.Contains(sonnet.MemberGroups, "engineering") || slices.Contains(sonnet.InheritedGroups, "engineering") || slices.Contains(sonnet.InheritedGroups, "product") {
				t.Fatalf("expected demo-sonnet-5-6 editable for non-admin groups (not inherited), got: %+v", sonnet)
			}

			dryReq, _ := http.NewRequest(http.MethodPost, portalURL+"/admin/api/guardrails/dry-run",
				strings.NewReader(`{"text":"token sk-proj-1234567890abcdef1234567890abcdef","policy":{"action":"redact_restore","enable_secrets":true}}`))
			dryReq.Header.Set("Content-Type", "application/json")
			dryReq.Header.Set("Origin", portalURL)
			dryResp, err := sessClient.Do(dryReq)
			if err != nil {
				t.Fatalf("POST /admin/api/guardrails/dry-run: %v", err)
			}
			dryBody, _ := io.ReadAll(dryResp.Body)
			dryResp.Body.Close()
			if dryResp.StatusCode != http.StatusOK || !bytes.Contains(dryBody, []byte(`"redacted_text"`)) {
				t.Fatalf("POST /admin/api/guardrails/dry-run = %d: %s", dryResp.StatusCode, string(dryBody))
			}
		}
	}

	// 2. Non-streaming /v1/chat/completions via semantic slot tollarch/coding
	chatReqBody := `{"model":"tollarch/coding","messages":[{"role":"user","content":"Hello Tollarch demo!"}]}`
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(chatReqBody))
	req.Header.Set("Authorization", "Bearer "+demoKey)
	req.Header.Set("Content-Type", "application/json")
	chatResp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST /v1/chat/completions: %v", err)
	}
	rawChat, _ := io.ReadAll(chatResp.Body)
	chatResp.Body.Close()
	if chatResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions status = %d: %s", chatResp.StatusCode, string(rawChat))
	}
	var chatJSON struct {
		Choices []struct {
			Message struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(rawChat, &chatJSON); err != nil || len(chatJSON.Choices) == 0 || chatJSON.Choices[0].Message.Content == "" {
		t.Fatalf("unexpected /v1/chat/completions payload: %s", string(rawChat))
	}

	// 3. Streaming /v1/chat/completions via semantic slot tollarch/fast
	streamReqBody := `{"model":"tollarch/fast","stream":true,"messages":[{"role":"user","content":"Stream fast response"}]}`
	sReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(streamReqBody))
	sReq.Header.Set("Authorization", "Bearer "+demoKey)
	sReq.Header.Set("Content-Type", "application/json")
	sResp, err := client.Do(sReq)
	if err != nil {
		t.Fatalf("POST streaming /v1/chat/completions: %v", err)
	}
	rawStream, _ := io.ReadAll(sResp.Body)
	sResp.Body.Close()
	if sResp.StatusCode != http.StatusOK || !bytes.Contains(rawStream, []byte("data: [DONE]")) {
		t.Fatalf("unexpected streaming /v1/chat/completions (%d): %s", sResp.StatusCode, string(rawStream))
	}

	// 4. Anthropic /v1/messages endpoint
	msgReqBody := `{"model":"tollarch/coding","max_tokens":128,"messages":[{"role":"user","content":"Hello from Claude Code"}]}`
	mReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/messages", strings.NewReader(msgReqBody))
	mReq.Header.Set("x-api-key", demoKey)
	mReq.Header.Set("anthropic-version", "2023-06-01")
	mReq.Header.Set("Content-Type", "application/json")
	mResp, err := client.Do(mReq)
	if err != nil {
		t.Fatalf("POST /v1/messages: %v", err)
	}
	rawMsg, _ := io.ReadAll(mResp.Body)
	mResp.Body.Close()
	if mResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/messages status = %d: %s", mResp.StatusCode, string(rawMsg))
	}
	var msgJSON struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(rawMsg, &msgJSON); err != nil || msgJSON.Type != "message" || len(msgJSON.Content) == 0 {
		t.Fatalf("unexpected /v1/messages payload: %s", string(rawMsg))
	}

	// 5. Deterministic synthetic 429 failover on [TRIGGER_429] prompt
	failoverBody := `{"model":"tollarch/coding","messages":[{"role":"user","content":"Please test [TRIGGER_429] failover now"}]}`
	fReq, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(failoverBody))
	fReq.Header.Set("Authorization", "Bearer "+demoKey)
	fReq.Header.Set("Content-Type", "application/json")
	fResp, err := client.Do(fReq)
	if err != nil {
		t.Fatalf("POST failover /v1/chat/completions: %v", err)
	}
	rawFailover, _ := io.ReadAll(fResp.Body)
	fResp.Body.Close()
	if fResp.StatusCode != http.StatusOK || !bytes.Contains(rawFailover, []byte("The first provider answered 429")) {
		t.Fatalf("expected 200 failover backup reply on [TRIGGER_429], got status=%d body=%s", fResp.StatusCode, string(rawFailover))
	}

	// 6. Clean graceful shutdown
	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("demo shutdown returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for demo server graceful shutdown")
	}
}

func TestDemoMockUpstream_AllProtocols(t *testing.T) {
	up, err := startDemoUpstream()
	if err != nil {
		t.Fatalf("startDemoUpstream: %v", err)
	}
	defer up.Close()

	client := &http.Client{Timeout: 3 * time.Second}

	// Primary returns 429 on X-Tollarch-Demo-Failover: 429 header
	req429, _ := http.NewRequest(http.MethodPost, up.BaseURL+"/primary/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))
	req429.Header.Set("X-Tollarch-Demo-Failover", "429")
	r429, err := client.Do(req429)
	if err != nil {
		t.Fatal(err)
	}
	r429.Body.Close()
	if r429.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on X-Tollarch-Demo-Failover header, got %d", r429.StatusCode)
	}

	// OpenAI Responses endpoint
	rResp, err := client.Post(up.BaseURL+"/backup/v1/responses", "application/json", strings.NewReader(`{"model":"o3-demo","input":"hello responses"}`))
	if err != nil {
		t.Fatal(err)
	}
	bResp, _ := io.ReadAll(rResp.Body)
	rResp.Body.Close()
	if rResp.StatusCode != http.StatusOK || !bytes.Contains(bResp, []byte(`"status":"completed"`)) {
		t.Fatalf("unexpected /v1/responses: %d %s", rResp.StatusCode, string(bResp))
	}

	// Gemini generateContent endpoint
	gResp, err := client.Post(up.BaseURL+"/backup/v1beta/models/gemini-2.5-flash:generateContent", "application/json", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello gemini"}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	bGem, _ := io.ReadAll(gResp.Body)
	gResp.Body.Close()
	if gResp.StatusCode != http.StatusOK || !bytes.Contains(bGem, []byte(`"candidates"`)) {
		t.Fatalf("unexpected Gemini response: %d %s", gResp.StatusCode, string(bGem))
	}

	// Embedded Mock MCP endpoint
	mcpResp, err := client.Get(up.BaseURL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("expected mock upstream /healthz 200, got %d", mcpResp.StatusCode)
	}
}
