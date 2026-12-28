package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func supportedByID(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var cards []map[string]any
	if err := json.Unmarshal(raw, &cards); err != nil {
		t.Fatal(err)
	}
	out := map[string]any{}
	for _, card := range cards {
		out[card["id"].(string)] = card["gateway_supported"]
	}
	return out
}

func TestDirectoriesStateWhetherTheGatewayCanCallEachModel(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[
			{"id":"qwen3.8-omni-flash-realtime"},
			{"id":"painter","supported_endpoint_types":["image-generation"]},
			{"id":"chatter","supported_endpoint_types":["openai"]},
			{"id":"clip","architecture":{"output_modalities":["video"]}},
			{"id":"qwen-vl-ocr"},{"id":"text-embedding-v4"}]}`)
	}))
	defer srv.Close()
	want := map[string]any{
		"qwen3.8-omni-flash-realtime": false, "painter": false, "clip": false,
		"chatter": true, "qwen-vl-ocr": true, "text-embedding-v4": true,
	}
	check := func(source string, cards any) {
		t.Helper()
		raw, _ := json.Marshal(cards)
		got := supportedByID(t, raw)
		for id, verdict := range want {
			if got[id] != verdict {
				t.Errorf("%s: %s = %v, want %v", source, id, got[id], verdict)
			}
		}
	}

	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/provider-models/custom", admin, map[string]any{"base_url": srv.URL + "/v1", "proxy": "direct"})
	if code != http.StatusOK {
		t.Fatalf("lookup: %d %s", code, raw)
	}
	check("lookup", data["model_cards"])

	createSyncTestConnection(t, e, admin, "kinds", srv.URL+"/v1", "test-kinds-0001", nil, nil)
	code, data, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/kinds/sync", admin, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("sync: %d %s", code, raw)
	}
	check("sync", data["sync_state"].(map[string]any)["upstream"])

	// A directory stored by an older version carries no verdict.
	e.g.channels.mu.Lock()
	for i := range e.g.channels.connections {
		if state := e.g.channels.connections[i].SyncState; state != nil {
			for j := range state.Upstream {
				state.Upstream[j].GatewaySupported = false
			}
		}
	}
	e.g.channels.mu.Unlock()
	_, data, _ = e.doAdminCookie(http.MethodGet, "/admin/api/connections", admin, nil)
	check("list", data["connections"].([]any)[0].(map[string]any)["sync_state"].(map[string]any)["upstream"])
}

func TestLocalCatalogStatesSupportAndIsComplete(t *testing.T) {
	e := setup(t)
	models := map[string]any{"gpt-realtime-9": map[string]any{}}
	for i := range 125 {
		models[fmt.Sprintf("m-%03d", i)] = map[string]any{}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"lab": map[string]any{"name": "Lab", "models": models}})
	}))
	defer srv.Close()
	if err := e.g.Catalog.Load(context.Background(), srv.URL); err != nil {
		t.Fatal(err)
	}
	_, data, _ := e.do("GET", "/admin/api/model-catalog?provider=lab", "ka", nil)
	rows, _ := data["models"].([]any)
	if len(rows) != 126 || data["truncated"] != false {
		t.Fatalf("got %d rows, truncated %v", len(rows), data["truncated"])
	}
	for _, row := range rows {
		m := row.(map[string]any)["model"].(map[string]any)
		if want := m["id"] != "gpt-realtime-9"; m["gateway_supported"] != want {
			t.Errorf("%v: gateway_supported = %v", m["id"], m["gateway_supported"])
		}
	}
}
