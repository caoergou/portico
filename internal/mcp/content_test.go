package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

// A member gets each block with every field that the server sent.
func TestContentArrivesComplete(t *testing.T) {
	for name, block := range map[string]string{
		"text":            `{"type":"text","text":"a <b> & c","annotations":{"audience":["user"],"priority":0.5}}`,
		"empty text":      `{"type":"text","text":""}`,
		"image":           `{"type":"image","data":"aGk=","mimeType":"image/png","_meta":{"n":12345678901234567890}}`,
		"embedded text":   `{"type":"resource","resource":{"uri":"file:///report.md","mimeType":"text/markdown","text":"# Report"}}`,
		"embedded binary": `{"type":"resource","resource":{"uri":"file:///a.bin","blob":"aGk="}}`,
		"link":            `{"type":"resource_link","uri":"file:///report.md","name":"Report","size":7}`,
		"other case":      `{"type":"text","text":"real","Text":"other","TEXT":7}`,
		"unknown type":    `{"type":"chart","text":["not","text"],"data":{"rows":[1,2]},"mimeType":7}`,
	} {
		answer := `{"id":$ID,"result":{"content":[` + block + `]}}`
		for kind, body := range map[string]string{"application/json": answer, "text/event-stream": "data: " + answer + "\n\n"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req Request
					_ = json.NewDecoder(r.Body).Decode(&req)
					if req.Method != "tools/call" {
						writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
						return
					}
					w.Header().Set("Content-Type", kind)
					_, _ = w.Write([]byte(strings.Replace(body, "$ID", string(req.ID), 1)))
				}))
				defer server.Close()
				res, err := NewUpstream(server.URL).CallTool(t.Context(), "k", nil, "test", nil)
				if err != nil {
					t.Fatal(err)
				}
				sameJSON(t, res.Content, "["+block+"]")
			})
		}
	}
}

func TestAnswerIsValidUTF8(t *testing.T) {
	var r Response
	if err := json.Unmarshal([]byte("{\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"a\xffb\"}],\"structuredContent\":{\"k\":\"\xff\"}}}"), &r); err != nil {
		t.Fatal(err)
	}
	sameJSON(t, r.Result, "{\"content\":[{\"type\":\"text\",\"text\":\"a\uFFFDb\"}],\"structuredContent\":{\"k\":\"\uFFFD\"}}")
	if raw, _ := json.Marshal(r); !utf8.Valid(raw) {
		t.Errorf("%q", raw)
	}
}

func TestChangedTextKeepsTheOtherFields(t *testing.T) {
	var c Content
	if err := json.Unmarshal([]byte(`{"type":"text","text":"no such page","annotations":{"priority":1}}`), &c); err != nil {
		t.Fatal(err)
	}
	c.Text += " (request_id: r-1)"
	sameJSON(t, c, `{"type":"text","text":"no such page (request_id: r-1)","annotations":{"priority":1}}`)
	sameJSON(t, Content{Type: "text", Text: "own"}, `{"type":"text","text":"own"}`)
}

func sameJSON(t *testing.T, got any, want string) {
	t.Helper()
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	read := func(s string) (v any) {
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber()
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if !reflect.DeepEqual(read(string(raw)), read(want)) {
		t.Errorf("got %s, want %s", raw, want)
	}
}
