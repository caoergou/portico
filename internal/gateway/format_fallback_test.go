package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

const toolRequest = `{"model":"pool","input":"hi","max_output_tokens":20,"tool_choice":"auto","tools":[{"type":"function","name":"f","description":"d","parameters":{"type":"object","properties":{}}}]}`

func refuse(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const invalidParameter = `{"code":"InvalidParameter","message":"tool_choice needs tools"}`

// A provider that serves one model in two formats may refuse a request in only
// one of them; the member gets the answer of the format that works.
func TestFormatRefusalTriesTheOtherFormat(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, messages := addPoolDeployment(t, e, "a", messagesAPI, 20, refuse(400, invalidParameter))
	_, chat := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
	w := pinCall(e, "kb", "/v1/responses", toolRequest, nil)
	e.g.Bus.Wait()
	if w.Code != http.StatusOK || messages.Load() != 1 || chat.Load() != 1 {
		t.Fatalf("want an answer from the Chat route: %d messages=%d chat=%d %s", w.Code, messages.Load(), chat.Load(), w.Body)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if len(rows) != 1 || rows[0].Status != "ok" || len(rows[0].Attempts) != 2 || rows[0].Attempts[0].HTTPStatus != 400 || rows[0].Attempts[1].HTTPStatus != 200 {
		t.Fatalf("want one request with both attempts: %+v", rows)
	}
}

// toolFormat names the wire format a request body was written in.
func toolFormat(body []byte) modelAPI {
	var b struct {
		Input, Messages json.RawMessage
		Tools           []map[string]json.RawMessage
	}
	if json.Unmarshal(body, &b) != nil || len(b.Tools) != 1 {
		return ""
	}
	tool := b.Tools[0]
	switch {
	case b.Input != nil && b.Messages == nil && tool["parameters"] != nil:
		return responsesAPI
	case b.Messages != nil && b.Input == nil && tool["function"] != nil:
		return chatAPI
	case b.Messages != nil && b.Input == nil && tool["input_schema"] != nil:
		return messagesAPI
	}
	return ""
}

// Formats of one upstream model each get a body in their own format, whichever
// is tried first. Both routes must name the same upstream model, as one account
// serving two formats does; addPoolDeployment gives every route its own.
func TestEachFormatGetsItsOwnBody(t *testing.T) {
	t.Parallel()
	formats := []modelAPI{chatAPI, messagesAPI, responsesAPI}
	for _, first := range formats {
		for _, second := range formats {
			if first == second {
				continue
			}
			t.Run(string(first)+" then "+string(second), func(t *testing.T) {
				t.Parallel()
				e := setup(t)
				var got [2]atomic.Value
				for i, api := range []modelAPI{first, second} {
					reply := poolReply(api)
					if i == 0 {
						reply = refuse(400, invalidParameter)
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						body, _ := io.ReadAll(r.Body)
						got[i].Store(toolFormat(body))
						reply(w, r)
					}))
					t.Cleanup(server.Close)
					ch := Channel{ID: fmt.Sprintf("r%d", i), Name: fmt.Sprintf("route %d", i), Protocol: string(api), BaseURL: server.URL, PublicModel: "pool", UpstreamModel: "shared", Priority: int32(20 - i), Enabled: true}
					if _, err := e.g.saveChannel(ch, true); err != nil {
						t.Fatal(err)
					}
				}
				w := pinCall(e, "kb", "/v1/responses", toolRequest, nil)
				if w.Code != http.StatusOK || got[0].Load() != first || got[1].Load() != second {
					t.Fatalf("status=%d first got %v, second got %v: %s", w.Code, got[0].Load(), got[1].Load(), w.Body)
				}
			})
		}
	}
}

// A request that is wrong in itself is sent at most once per format.
func TestFormatRefusalTriesEachFormatOnce(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, m1 := addPoolDeployment(t, e, "a", messagesAPI, 20, refuse(400, invalidParameter))
	_, m2 := addPoolDeployment(t, e, "b", messagesAPI, 15, refuse(400, invalidParameter))
	_, c1 := addPoolDeployment(t, e, "c", chatAPI, 10, refuse(400, invalidParameter))
	_, c2 := addPoolDeployment(t, e, "d", chatAPI, 5, poolReply(chatAPI))
	w := pinCall(e, "kb", "/v1/responses", toolRequest, nil)
	if w.Code != http.StatusBadRequest || m1.Load() != 1 || m2.Load() != 0 || c1.Load() != 1 || c2.Load() != 0 {
		t.Fatalf("status=%d messages=%d/%d chat=%d/%d", w.Code, m1.Load(), m2.Load(), c1.Load(), c2.Load())
	}
}

// A refusal that reported usage was billed, so nothing is sent again.
func TestFormatRefusalWithUsageIsFinal(t *testing.T) {
	t.Parallel()
	e := setup(t)
	addPoolDeployment(t, e, "a", messagesAPI, 20, refuse(400, `{"error":{"type":"x"},"usage":{"input_tokens":9,"output_tokens":2}}`))
	_, chat := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
	if w := pinCall(e, "kb", "/v1/responses", toolRequest, nil); w.Code == http.StatusOK || chat.Load() != 0 {
		t.Fatalf("billed refusal was replayed: %d chat=%d", w.Code, chat.Load())
	}
}

func TestFormatRefusedBoundaries(t *testing.T) {
	refused := &model.ProviderError{Status: 400, Code: "InvalidParameter"}
	for name, tc := range map[string]struct {
		allow, managed, committed, first bool
		usage                            pricing.Usage
		status                           int
		err, ctx                         error
		want                             bool
	}{
		"unclassified 400":     {allow: true, managed: true, status: 400, err: refused, want: true},
		"unclassified 422":     {allow: true, managed: true, status: 422, err: &model.ProviderError{Status: 422}, want: true},
		"no fallback allowed":  {managed: true, status: 400, err: refused},
		"static route":         {allow: true, status: 400, err: refused},
		"output reached":       {allow: true, managed: true, committed: true, status: 400, err: refused},
		"first byte":           {allow: true, managed: true, first: true, status: 400, err: refused},
		"usage reported":       {allow: true, managed: true, usage: pricing.Usage{"input_tokens": 1}, status: 400, err: refused},
		"client gone":          {allow: true, managed: true, status: 400, err: refused, ctx: errors.New("gone")},
		"context too long":     {allow: true, managed: true, status: 400, err: withFailureClass(refused, provider.FailureContextTooLong)},
		"content refused":      {allow: true, managed: true, status: 400, err: withFailureClass(refused, provider.FailureContentRefused)},
		"local translation":    {allow: true, managed: true, status: 400, err: model.ErrRequestTranslation},
		"outcome unknown":      {allow: true, managed: true, status: 400, err: fmt.Errorf("%w: %w", model.ErrAcceptanceUnknown, refused)},
		"incomplete answer":    {allow: true, managed: true, status: 400, err: errors.New("short body")},
		"server error is kept": {allow: true, managed: true, status: 500, err: &model.ProviderError{Status: 500}},
	} {
		if got := formatRefused(tc.allow, tc.managed, tc.committed, tc.first, tc.usage, tc.status, tc.err, tc.ctx); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}

func saveToolProbe(t *testing.T, e *env, id, status, detail string) {
	t.Helper()
	for _, c := range e.g.channels.snapshot() {
		if c.ID != id {
			continue
		}
		key := featureProbeKey{id, c.Protocol, "tool_call"}
		c, binding, err := e.g.beginFeatureProbe(key, c.Revision)
		if err != nil {
			t.Fatal(err)
		}
		defer e.g.endFeatureProbe(key)
		if _, err := e.g.saveFeatureProbe(c, binding, featureProbeResult{ChannelID: id, Revision: c.Revision, Protocol: c.Protocol,
			Feature: "tool_call", Status: status, Detail: detail, RequestIDs: []string{"0123456789abcdef"}, CheckedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("no channel %s", id)
}

// An endpoint can answer 200 while hiding the tools from the model. Once the
// saved tests show that, requests with tools use the route that passed.
func TestToolRequestsAvoidRoutesThatFailedTheToolTest(t *testing.T) {
	plain := strings.Replace(toolRequest, `"tool_choice":"auto","tools":[{"type":"function","name":"f","description":"d","parameters":{"type":"object","properties":{}}}]`, `"temperature":1`, 1)
	for _, tc := range []struct {
		name, messages, detail, chat, body string
		wantChat                           bool
	}{
		{"failed and passed", "failed", "no_tool_call", "passed", toolRequest, true},
		{"refused and passed", "failed", "upstream_error", "passed", toolRequest, true},
		{"timeout proves nothing", "failed", "timed_out", "passed", toolRequest, false},
		{"no proven alternative", "failed", "no_tool_call", "", toolRequest, false},
		{"not tested", "", "", "", toolRequest, false},
		{"request without tools", "failed", "no_tool_call", "passed", plain, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			_, messages := addPoolDeployment(t, e, "a", messagesAPI, 20, poolReply(messagesAPI))
			_, chat := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
			if tc.messages != "" {
				saveToolProbe(t, e, "a", tc.messages, tc.detail)
			}
			if tc.chat != "" {
				saveToolProbe(t, e, "b", tc.chat, "tool_roundtrip_ok")
			}
			w := pinCall(e, "kb", "/v1/responses", tc.body, nil)
			if w.Code != http.StatusOK || (chat.Load() == 1) != tc.wantChat || chat.Load()+messages.Load() != 1 {
				t.Fatalf("status=%d messages=%d chat=%d %s", w.Code, messages.Load(), chat.Load(), w.Body)
			}
		})
	}
}
