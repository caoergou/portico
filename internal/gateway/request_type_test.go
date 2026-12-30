package gateway

import (
	"encoding/csv"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestRequestTypeSelection(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		at := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		recordRequests(t, e,
			meter.Row{Time: at, RequestID: "ask", User: "bob", Capability: "model:managed/echo", Status: "ok"},
			meter.Row{Time: at.Add(time.Minute), RequestID: "probe", User: "alice", Capability: meter.ProbeCapability + "d", RequestedModel: "echo", Status: "ok"},
		)
		if got := listRequests(t, e, "origin=all"); len(got.Choices.Types) != 0 || len(got.Rows) != 2 || got.Rows[0].Type != "model" {
			t.Fatalf("model-only records: %+v", got.Choices)
		}
		imageCost := int64(30_000)
		recordRequests(t, e,
			meter.Row{Time: at.Add(2 * time.Minute), RequestID: "image", User: "carol", Capability: "tool:image-generation", Origin: "client", Client: "codex", ClientIP: "192.0.2.5", Status: "ok",
				Microdollars: &imageCost, Currency: "USD", PriceSource: "rate_card"},
			meter.Row{Time: at.Add(3 * time.Minute), RequestID: "docs", User: "alice", Capability: "mcp:mcp-demo-docs", Origin: "client", Status: "ok", CostPending: true,
				Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}},
			meter.Row{Time: at.Add(4 * time.Minute), RequestID: "find", User: "alice", Capability: "tool:web-search", Status: "ok"},
			meter.Row{Time: at.Add(5 * time.Minute), RequestID: "old-image", User: "alice", Capability: "tool:image-generation", Status: "denied", Error: "quota exceeded"},
			meter.Row{Time: at.Add(6 * time.Minute), RequestID: "notes", User: "bob", Capability: "skill:notes", Status: "ok"},
		)

		for query, want := range map[string][]string{
			"user=carol":                             {"image"},
			"type=images":                            {"old-image", "image"},
			"type=images&ip=192.0.2.5&origin=client": {"image"},
			"type=images&status=denied":              {"old-image"},
			"type=images&origin=test":                {},
			"type=images&cost=known":                 {"image"},
			"type=search":                            {"find"},
			"type=mcp&cost=unknown":                  {"docs"},
			"type=skill":                             {"notes"},
			"type=model":                             {"ask"},
			"type=model&origin=all&model=echo":       {"probe", "ask"},
			"type=model&origin=test":                 {"probe"},
			"type=mcp&model=mcp%3Amcp-demo-docs":     {},
		} {
			got := listRequests(t, e, query)
			calls := 0
			for _, bucket := range got.Summary.Buckets {
				calls += bucket.Calls
			}
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want) || got.Matched != len(want) || got.Summary.Calls != len(want) || calls != len(want) {
				t.Errorf("%s: rows %v, matched %d, summary %d, chart %d, want %v", query, ids, got.Matched, got.Summary.Calls, calls, want)
			}
			code, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if code != http.StatusOK || err != nil || len(lines) == 0 {
				t.Fatalf("%s: CSV response %d, %v", query, code, err)
			}
			col := slices.Index(lines[0], "request_id")
			var ids []string
			for _, line := range lines[1:] {
				id := line[col]
				ids = append(ids, id)
				if rows := listRequests(t, e, "request_id="+id).Rows; len(rows) != 1 || rows[0].RequestID != id {
					t.Errorf("cannot open CSV request %q", id)
				}
			}
			if !slices.Equal(ids, want) {
				t.Errorf("%s: CSV rows %v, want %v", query, ids, want)
			}
		}
		page := listRequests(t, e, "type=images&limit=1&offset=1")
		if len(page.Rows) != 1 || page.Rows[0].RequestID != "image" || page.Matched != 2 || page.Summary.Failed != 0 || page.Summary.Stopped != 1 || !slices.Equal(page.Choices.Models, []string{"echo"}) {
			t.Errorf("second page %v, matched %d, failed %d, stopped %d, models %v", requestIDs(page.Rows), page.Matched, page.Summary.Failed, page.Summary.Stopped, page.Choices.Models)
		}
		if !slices.Equal(page.Choices.Types, []string{"model", "images", "search", "mcp", "skill"}) {
			t.Errorf("type choices followed the selected page: %v", page.Choices.Types)
		}
		if rows := listRequests(t, e, "request_id=docs").Rows; len(rows) != 1 || rows[0].Type != "mcp" || rows[0].ToolName != "Demo docs" {
			t.Error("the MCP record did not name its server")
		}
		if got := listRequests(t, e, "type=images&cost=unknown"); len(got.CostReasons) != 0 {
			t.Errorf("image selection included the unpriced MCP call: %+v", got.CostReasons)
		}
		for _, path := range []string{"/admin/api/audit", "/admin/api/audit.csv"} {
			if code, _, _ := e.do("GET", path+"?type=invalid", "ka", nil); code != http.StatusBadRequest {
				t.Errorf("%s: invalid type returned %d", path, code)
			}
			if code, _, _ := e.do("GET", path+"?type=images", "kb", nil); code != http.StatusForbidden {
				t.Errorf("%s: member received %d", path, code)
			}
		}
	})
}

func TestCostReasonsSeparateToolsFromNamesakeModels(t *testing.T) {
	e := limitsFixture(t)
	const name = "mcp:mcp-demo-docs"
	channel := testChannel("https://example.org")
	channel.PublicModel, channel.CredentialEnv, channel.Enabled = name, "", false
	if _, err := e.g.saveChannel(channel, true); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	unpriced := func(id, capability string) meter.Row {
		return meter.Row{Time: at, RequestID: id, User: "alice", Status: "ok", Capability: capability,
			CostPending: true, Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}}
	}
	recordRequests(t, e, unpriced("model", "model:managed/"+name), unpriced("docs", name), unpriced("docs-again", name))

	mcp := costGroup{Type: "mcp", Model: name, ToolName: "Demo docs", Requests: 2}
	model := costGroup{Type: "model", Model: name, CanSetPrice: true, Requests: 1}
	for query, want := range map[string][]costGroup{
		"": {mcp, model}, "&type=mcp": {mcp}, "&type=model": {model},
	} {
		page := listRequests(t, e, "cost=unknown"+query)
		if len(page.CostReasons) != 1 || page.CostReasons[0].Requests != page.Matched ||
			!slices.Equal(page.CostReasons[0].Items, want) {
			t.Errorf("%s: unexpected groups %+v, want %+v", query, page.CostReasons, want)
		}
	}
}
