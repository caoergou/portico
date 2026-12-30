package provider_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/provider"
)

const (
	qwenBeijing   = "https://{workspace}.cn-beijing.maas.aliyuncs.com"
	qwenSingapore = "https://{workspace}.ap-southeast-1.maas.aliyuncs.com"
	qwenKeyEnv    = "TOLLARCH_CHANNEL_KEY_QWEN"
)

func qwenMessagesDeployment(t *testing.T, base string) provider.Deployment {
	t.Helper()
	qwen, ok := provider.Lookup("qwen")
	if !ok {
		t.Fatal("missing Qwen preset")
	}
	i := slices.IndexFunc(qwen.Deployments, func(d provider.Deployment) bool {
		return d.Protocol == "anthropic" && d.BaseURL == base
	})
	if i < 0 {
		t.Fatalf("missing Qwen Messages deployment for %s", base)
	}
	return qwen.Deployments[i]
}

func TestQwenEndpointListed(t *testing.T) {
	g := gateway.New(qwenTestConfig(), nil, nil, catalog.New())
	w := qwenRequest(g.Handler(), http.MethodGet, "/admin/api/channels", "Bearer FAKE-TEST-MARKER-admin", "")
	var data struct {
		Presets   []provider.Definition
		Protocols []struct {
			ID       string
			Examples []provider.Endpoint
		}
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &data) != nil {
		t.Fatalf("could not read portal presets: HTTP %d", w.Code)
	}
	i := slices.IndexFunc(data.Presets, func(d provider.Definition) bool { return d.ID == "qwen" })
	if i < 0 {
		t.Fatal("Qwen is missing from the portal presets")
	}
	for _, origin := range []string{qwenBeijing, qwenSingapore} {
		want := qwenMessagesDeployment(t, origin+"/apps/anthropic")
		if want.Model != "qwen-plus" || want.CredentialEnv != qwenKeyEnv || !slices.Contains(data.Presets[i].Deployments, want) {
			t.Errorf("missing or incorrect Qwen Messages option for %s", origin)
		}
	}
	for _, protocol := range data.Protocols {
		if protocol.ID == "anthropic" && slices.Contains(protocol.Examples, provider.Endpoint{
			Provider: "Alibaba Cloud Model Studio", BaseURL: qwenBeijing + "/apps/anthropic",
		}) {
			return
		}
	}
	t.Fatal("missing Qwen from the portal's Anthropic protocol endpoints")
}

func TestQwenChatUnchanged(t *testing.T) {
	qwen, ok := provider.Lookup("qwen")
	if !ok {
		t.Fatal("missing Qwen preset")
	}
	chatCount := 0
	for _, d := range qwen.Deployments {
		if d.Protocol == "openai-chat" {
			chatCount++
		}
	}
	if chatCount != 2 {
		t.Fatalf("got %d Qwen Chat deployments; want 2", chatCount)
	}
	for i, region := range []struct{ name, origin string }{{"Beijing", qwenBeijing}, {"Singapore", qwenSingapore}} {
		label := "Qwen Plus · " + region.name + " · API"
		want := provider.Deployment{
			Model: "qwen-plus", Label: label, Protocol: "openai-chat", BaseURL: region.origin + "/compatible-mode/v1",
			PublicModel: "qwen-plus", Name: label, ChannelID: "qwen-plus-chat", CredentialEnv: qwenKeyEnv,
		}
		if got := qwen.Deployments[i]; got != want {
			t.Errorf("Chat deployment %d = %+v; want %+v", i, got, want)
		}
	}
	if !slices.Contains(provider.Endpoints("openai-chat"), provider.Endpoint{
		Provider: "Alibaba Cloud Model Studio", BaseURL: qwenBeijing + "/compatible-mode/v1",
	}) {
		t.Fatal("missing original Qwen Chat protocol endpoint")
	}
}

func TestQwenMessagesOriginGuard(t *testing.T) {
	for _, region := range []struct{ origin, catalogID string }{{qwenBeijing, "alibaba-cn"}, {qwenSingapore, "alibaba"}} {
		d := qwenMessagesDeployment(t, region.origin+"/apps/anthropic")
		base := strings.Replace(d.BaseURL, "{workspace}", "fixture-workspace", 1)
		if err := provider.CheckCredentialOrigin(d.CredentialEnv, base); err != nil {
			t.Fatalf("official %s Messages origin rejected: %v", region.catalogID, err)
		}
		if supplier, catalogID := provider.IdentifyEndpoint(base); supplier != "qwen" || catalogID != region.catalogID {
			t.Errorf("official origin identified as (%q, %q); want (qwen, %s)", supplier, catalogID, region.catalogID)
		}
		for _, rejected := range []string{
			strings.Replace(base, "https://", "http://", 1),
			strings.Replace(base, "aliyuncs.com/", "aliyuncs.com:444/", 1),
			strings.Replace(base, "aliyuncs.com/", "aliyuncs.com.example.invalid/", 1),
			strings.Replace(base, "fixture-workspace", "a.fixture-workspace", 1),
			"https://fixture-workspace.us-east-1.maas.aliyuncs.com/apps/anthropic",
			"https://example.invalid/apps/anthropic",
		} {
			if err := provider.CheckCredentialOrigin(d.CredentialEnv, rejected); !errors.Is(err, provider.ErrCredentialOrigin) {
				t.Errorf("unregistered origin %s returned %v; want ErrCredentialOrigin", rejected, err)
			}
		}
	}
}

func qwenTestConfig() *config.Config {
	return &config.Config{
		Users:  map[string]config.User{"admin": {Groups: []string{"admins"}}, "member": {Groups: []string{"members"}}},
		Keys:   []config.Key{{Key: "FAKE-TEST-MARKER-admin", User: "admin"}, {Key: "FAKE-TEST-MARKER-member", User: "member"}},
		Groups: map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}, "members": {Allow: []string{"model:*"}}},
	}
}

func qwenRequest(handler http.Handler, method, path, authorization, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", authorization)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestQwenMessagesPassthrough(t *testing.T) {
	d := qwenMessagesDeployment(t, qwenBeijing+"/apps/anthropic")
	base, err := url.Parse(strings.Replace(d.BaseURL, "{workspace}", "fixture-workspace", 1))
	if err != nil {
		t.Fatal(err)
	}
	const upstreamKey = "FAKE-TEST-MARKER-upstream"
	t.Setenv("TOLLARCH_CHANNEL_KEY_QWEN_MOCK", upstreamKey)
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	const body = `{"model":"qwen-fixture","stream":true,"max_tokens":4096,"thinking":{"type":"enabled","budget_tokens":1024},"tools":[{"name":"lookup","input_schema":{"type":"object"}}],"messages":[{"role":"user","content":[{"type":"text","text":"look up a fixture"}]}]}`
	var expected map[string]any
	if err := json.Unmarshal([]byte(body), &expected); err != nil {
		t.Fatal(err)
	}
	expected["model"] = d.Model
	const stream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_fixture\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"qwen-plus\",\"content\":[],\"usage\":{\"input_tokens\":8}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_fixture\",\"name\":\"lookup\",\"input\":{}}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":3}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apps/anthropic/v1/messages" {
			t.Errorf("upstream received %s %s; want POST /apps/anthropic/v1/messages", r.Method, r.URL.Path)
		}
		if r.Header.Get("x-api-key") != upstreamKey || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
			t.Error("upstream received unexpected API key or version headers")
		}
		var got map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, expected) {
			t.Error("upstream body differs from the Messages request after the expected model substitution")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, stream)
	}))
	t.Cleanup(upstream.Close)

	g := gateway.New(qwenTestConfig(), nil, nil, catalog.New())
	if err := g.Access.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	g.Ledger, err = meter.NewWithStore(g.Access.SQLiteStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Ledger.Close() })
	h := g.Handler()
	data, err := json.Marshal(gateway.Channel{
		ID: d.ChannelID, Name: d.Name, BaseURL: upstream.URL + base.Path, Protocol: d.Protocol, Proxy: "direct",
		UpstreamModel: d.Model, PublicModel: "qwen-fixture", Enabled: true, CredentialEnv: "TOLLARCH_CHANNEL_KEY_QWEN_MOCK",
	})
	if err != nil {
		t.Fatal(err)
	}
	if w := qwenRequest(h, http.MethodPost, "/admin/api/channels", "Bearer FAKE-TEST-MARKER-admin", string(data)); w.Code != http.StatusCreated {
		t.Fatalf("create Qwen fixture: HTTP %d: %s", w.Code, w.Body)
	}
	w := qwenRequest(h, http.MethodPost, "/v1/messages", "Bearer FAKE-TEST-MARKER-member", body)
	g.Bus.Wait()
	requestID := w.Header().Get("X-Tollarch-Request-Id")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || !bytes.Equal(w.Body.Bytes(), []byte(stream)) || requestID == "" {
		t.Fatalf("unexpected Messages response: HTTP %d, content type=%q, stream preserved=%t, request ID present=%t", w.Code, w.Header().Get("Content-Type"), w.Body.String() == stream, requestID != "")
	}
	rows, err := g.Ledger.Recent("member", 2)
	if err != nil {
		t.Fatalf("Ledger.Recent: %v", err)
	}
	if len(rows) != 1 || rows[0].RequestID != requestID || rows[0].Protocol != "anthropic" || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].Protocol != "anthropic" {
		t.Fatalf("expected one ledger row and attempt for the request with protocol=anthropic, got %+v", rows)
	}
	if rows[0].Attempts[0].Status != "ok" {
		t.Fatalf("unexpected attempt status: %s", rows[0].Attempts[0].Status)
	}
}
