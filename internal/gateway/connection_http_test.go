package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSharedConnectionAndLegacyChannelRouteIndependently(t *testing.T) {
	e := setup(t)
	type upstreamCall struct{ path, model string }
	visits := make(chan upstreamCall, 10)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		visits <- upstreamCall{r.URL.Path, body.Model}
		writeProtocolReply(w, "openai-chat", "answer")
	}))
	defer up.Close()
	const path = "/admin/api/connections"
	icon := "brand:openrouter"
	create := Connection{
		ID: "lab", Name: "Lab", Icon: &icon, BaseURL: up.URL + "/v1", Proxy: "direct",
		Deployments: []Deployment{
			{ID: "lab-a", Name: "A", Protocol: "openai-chat", PublicModel: "public-a", UpstreamModel: "up-a"},
			{ID: "lab-b", Name: "B", Protocol: "openai-chat", PublicModel: "public-b", UpstreamModel: "up-b"},
		},
	}
	for _, method := range []string{"GET", "POST", "PUT"} {
		endpoint := path
		if method == "PUT" {
			endpoint += "/lab"
		}
		if status, _, _ := e.do(method, endpoint, "kb", create); status != 403 {
			t.Fatalf("member %s %s: %d", method, endpoint, status)
		}
	}
	save := func(method, endpoint string, body any, want int) Connection {
		t.Helper()
		status, _, raw := e.do(method, endpoint, "ka", body)
		if status != want {
			t.Fatalf("%s %s = %d: %s", method, endpoint, status, raw)
		}
		var saved Connection
		if status < 300 {
			if err := json.Unmarshal([]byte(raw), &saved); err != nil {
				t.Fatal(err)
			}
		}
		return saved
	}
	connection := save("POST", path, create, 201)
	if connection.Revision != 1 || len(connection.Deployments) != 2 || connection.Deployments[0].Enabled {
		t.Fatalf("unexpected new connection %+v", connection)
	}
	for i := range connection.Deployments {
		connection.Deployments[i].Enabled = true
	}
	connection = save("PUT", path+"/lab", connection, 200)

	call := func(model, upstream, expectedPath, deployment, parent string) string {
		t.Helper()
		resp := postModelRequest(t, e, model)
		if resp.Code != 200 {
			t.Fatalf("call %s: %d %s", model, resp.Code, resp.Body.String())
		}
		id := resp.Header().Get("X-Tollarch-Request-Id")
		got := <-visits
		if got.path != expectedPath || got.model != upstream {
			t.Fatalf("upstream: %+v", got)
		}
		row := waitForAuditRow(t, e, id)
		if len(row.Attempts) != 1 || row.Attempts[0].DeploymentID != deployment || row.Attempts[0].ConnectionID != parent {
			t.Fatalf("request %s attribution: %+v", id, row)
		}
		return id
	}
	oldID := call("public-a", "up-a", "/v1/chat/completions", "lab-a", "lab")

	// A shared edit changes both effective routes atomically. The previous
	// connection revision must no longer be able to overwrite either deployment.
	stale := connection
	connection.BaseURL = up.URL + "/org"
	connection = save("PUT", path+"/lab", connection, 200)
	save("PUT", path+"/lab", stale, 409)
	call("public-a", "up-a", "/org/chat/completions", "lab-a", "lab")
	call("public-b", "up-b", "/org/chat/completions", "lab-b", "lab")

	_, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	var legacy struct{ Channels []Channel }
	if err := json.Unmarshal([]byte(raw), &legacy); err != nil {
		t.Fatal(err)
	}
	var edit Channel
	for _, item := range legacy.Channels {
		if item.ID == "lab-a" {
			edit = item
		}
	}
	edit.BaseURL = up.URL + "/isolated"
	if code, _, raw := e.do("PUT", "/admin/api/channels/lab-a", "ka", edit); code != 200 {
		t.Fatalf("legacy edit: %d %s", code, raw)
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	detached := ""
	for _, c := range e.g.listConnections() {
		if c.Icon == nil || *c.Icon != icon {
			t.Fatalf("legacy edit lost connection icon for %s", c.ID)
		}
		for _, d := range c.Deployments {
			if d.ID == "lab-a" {
				detached = c.ID
			}
		}
	}
	if detached == "" || detached == "lab" {
		t.Fatal("legacy edit did not isolate its deployment")
	}
	call("public-a", "up-a", "/isolated/chat/completions", "lab-a", detached)
	call("public-b", "up-b", "/org/chat/completions", "lab-b", "lab")
	if row := waitForAuditRow(t, e, oldID); row.Attempts[0].ConnectionID != "lab" {
		t.Fatal("historical request changed owner")
	}
	if status, _, _ := e.do("POST", "/v1/chat/completions", "kc", hi("public-a")); status != 403 {
		t.Fatalf("group access widened: %d", status)
	}
}

func TestConnectionIconUpdateKeepsDeploymentIdentity(t *testing.T) {
	e := setup(t)
	const path = "/admin/api/connections"
	brand := "brand:openrouter"
	original := Connection{ID: "router", Name: "Router", Icon: &brand, BaseURL: "https://relay.example/v1",
		Deployments: []Deployment{{ID: "coder", Name: "Coder", Protocol: "openai-chat", PublicModel: "coding", UpstreamModel: "coder-v1"}}}
	status, saved, raw := e.do("POST", path, "ka", original)
	if status != http.StatusCreated || saved["icon"] != brand {
		t.Fatalf("create: %d %s", status, raw)
	}
	endpoint := path + "/router"
	delete(saved, "icon")
	status, saved, raw = e.do("PUT", endpoint, "ka", saved)
	if status != http.StatusOK || saved["icon"] != brand {
		t.Fatalf("older client lost brand: %d %s", status, raw)
	}
	upload := connectionIconPNG + iconTestPNG(t, 64, 64)
	saved["icon"] = upload
	status, saved, raw = e.do("PUT", endpoint, "ka", saved)
	if status != http.StatusOK || saved["icon"] != upload || saved["revision"] != float64(3) {
		t.Fatalf("upload: %d %s", status, raw)
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	reloaded := e.g.listConnections()[0]
	if reloaded.Icon == nil || *reloaded.Icon != upload || reloaded.Deployments[0].Revision != 1 {
		t.Fatalf("reloaded icon or deployment revision changed: %+v", reloaded)
	}
	*reloaded.Icon = ""
	if *e.g.listConnections()[0].Icon != upload {
		t.Fatal("mutating a snapshot affected the stored icon")
	}
	_, list, _ := e.do("GET", "/admin/api/channels", "ka", nil)
	ch := list["channel_status"].(map[string]any)["coder"].(map[string]any)
	if ch["connection_id"] != "router" {
		t.Fatalf("channel lost its shared connection: %+v", ch)
	}
	before := e.g.listConnections()
	for _, invalid := range []any{nil, 42, "https://example.com/logo.png"} {
		saved["icon"] = invalid
		if code, _, body := e.do("PUT", endpoint, "ka", saved); code != http.StatusBadRequest {
			t.Fatalf("invalid icon: %d %s", code, body)
		}
	}
	if err := e.g.LoadChannels(); err != nil || !reflect.DeepEqual(before, e.g.listConnections()) {
		t.Fatalf("invalid icon update rewrote the channel state: %v", err)
	}
	saved["icon"] = ""
	status, saved, raw = e.do("PUT", endpoint, "ka", saved)
	if _, set := saved["icon"]; status != http.StatusOK || set {
		t.Fatalf("restore automatic artwork: %d %s", status, raw)
	}
	if err := e.g.LoadChannels(); err != nil || e.g.listConnections()[0].Icon != nil {
		t.Fatalf("automatic artwork was not restored after reload: %v", err)
	}
}

func postModelRequest(t *testing.T, e *env, model string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(hi(model))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer kb")
	request.Header.Set("Content-Type", "application/json")
	resp := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(resp, request)
	return resp
}
