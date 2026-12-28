package model

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// failedExchange is a member's call that the provider refused.
func failedExchange(sent, reply string, header http.Header) (*Exchange, *int) {
	reads := 0
	if header == nil {
		header = http.Header{}
	}
	return &Exchange{
		status: 400, proto: "HTTP/1.1", header: header, requestID: header.Get("X-Request-Id"), body: []byte(reply), bytes: int64(len(reply)),
		outbound: outbound{line: "POST https://api.example.com/v1/chat/completions", length: int64(len(sent)), secrets: []string{"provider-key-marker-1"},
			body: func() (io.ReadCloser, error) {
				reads++
				return io.NopCloser(strings.NewReader(sent)), nil
			}},
	}, &reads
}

func TestTheRequestIsReadOncePerAttempt(t *testing.T) {
	ex, reads := failedExchange(`{"messages":[{"content":"zebra quartz harbor"}]}`, `{"error":{"message":"no zebra quartz harbor","type":"odd_one","code":"odd_two","param":"zebra"}}`,
		http.Header{"X-Request-Id": {"request-alpha-1"}, "Retry-After": {"7"}})
	got := ex.Evidence(nil)
	if *reads != 1 {
		t.Errorf("the request was read %d times", *reads)
	}
	if got.Type != "odd_one" || got.Code != "odd_two" || got.Param != "" || got.RequestID != "request-alpha-1" || !strings.Contains(got.Reply.Body, `"message":"no `+MemberInputRemoved) {
		t.Errorf("%+v %+v", got, got.Reply)
	}
}

func TestStoredBodyStaysWithinItsLimit(t *testing.T) {
	for name, reply := range map[string]string{
		"member input": strings.Repeat("no '蓝' here, ", 4<<10),
		"with a tail":  strings.Repeat("x", 60<<10) + strings.Repeat(" no '蓝' here", 280),
	} {
		ex, _ := failedExchange(`{"messages":[{"content":"蓝"}]}`, reply, nil)
		body := ex.Evidence(nil).Reply
		if len(body.Body) > exchangeBodyLimit || !body.Cut || !utf8.ValidString(body.Body) || strings.Contains(body.Body, "蓝") {
			t.Errorf("%s: %d bytes, cut %v", name, len(body.Body), body.Cut)
		}
		if strings.Count(body.Body, "⟦") != strings.Count(body.Body, "⟧") {
			t.Errorf("%s: a mark was cut in two", name)
		}
	}
}

func TestProviderRequestIDIsCleaned(t *testing.T) {
	const sent = `{"messages":[{"content":"zebra quartz, jade fox, call 7741993, chat"}]}`
	for id, keep := range map[string]bool{
		"req_011CSHoEeqs5C35K2UUqR7Fy": true, "0f8b1a52-77aa-4b1e-9c55-2f1f0a7be321": true, "chatcmpl-9x7": true, "gateway-7f/pLx9Qa-000001": true, "20261222141523": true,
		"up-req-chat-a": true, "req_zebra_1": false, "zebra": false, "req-jade-fox": false, "id-7741993": false, "zebra quartz": false, "id;zebra": false, "id<b>": false,
		"provider-key-marker-1": false, "sk-proj-aB3dE5fG7haB3dE5fG7haB3dE5fG7h": false,
	} {
		want := ""
		if keep {
			want = id
		}
		ex, _ := failedExchange(sent, `{}`, http.Header{"X-Request-Id": {id}})
		if got := ex.Evidence(nil); got.RequestID != want || strings.Contains(strings.Join(got.Reply.Headers, "\n"), "request-id") != keep {
			t.Errorf("failed call: %q became %q, headers %q", id, got.RequestID, got.Reply.Headers)
		}
		ex, _ = failedExchange(sent, `{}`, http.Header{"X-Request-Id": {id}})
		if got := ex.RequestID(); got != want {
			t.Errorf("successful call: %q became %q", id, got)
		}
		// An upload cannot be compared. Only an ID without words is kept.
		ex, _ = failedExchange("--boundary", `{}`, http.Header{"X-Request-Id": {id}})
		if got := ex.Evidence(nil); got.RequestID != "" && !keep {
			t.Errorf("upload: %q was kept", id)
		}
	}
	ex, _ := failedExchange("--boundary", `{}`, http.Header{"X-Request-Id": {"req_91bd07"}})
	if got := ex.Evidence(nil); got.RequestID != "req_91bd07" || got.Reply.Omitted != OmittedNotCompared {
		t.Errorf("upload: %+v", got)
	}
}

func TestReplyHeadersHoldKnownValuesOnly(t *testing.T) {
	for _, tc := range []struct{ media, wait, want string }{
		{"application/json; charset=UTF-8", "7", "content-type: application/json; charset=utf-8|retry-after: 7"},
		{"text/html", "Tue, 22 Dec 2026 14:00:00 GMT", "content-type: text/html|retry-after: Tue, 22 Dec 2026 14:00:00 GMT"},
		{"text/zebra-quartz", "zebra quartz", ""},
		{"application/json; note=zebra", "7741993000", "content-type: application/json"},
	} {
		ex, _ := failedExchange(`{"messages":[]}`, `{}`, http.Header{"Content-Type": {tc.media}, "Retry-After": {tc.wait}})
		if got := strings.Join(ex.Evidence(nil).Reply.Headers, "|"); got != tc.want {
			t.Errorf("%q and %q became %q", tc.media, tc.wait, got)
		}
	}
}

func TestAddressHoldsNoKey(t *testing.T) {
	const typed = "sk-proj-aB3dE5fG7haB3dE5fG7haB3dE5fG7h"
	for _, path := range []string{"/" + typed + "/v1/chat/completions", "/keys/provider-key-marker-1/v1/chat/completions"} {
		req, _ := http.NewRequest("POST", "https://user:pw@api.example.com"+path+"?key=provider-key-marker-1", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer provider-key-marker-1")
		o := newOutbound(nil, req)
		for _, text := range []string{o.line, o.path} {
			if strings.Contains(text, "iG6g") || strings.Contains(text, "marker") || strings.Contains(text, "pw") || !strings.HasSuffix(text, "/v1/chat/completions") {
				t.Errorf("%s", text)
			}
		}
	}
	req, _ := http.NewRequest("POST", "https://api.example.com/openai/deployments/gpt-5-east/chat/completions?api-version=2026-10-21", strings.NewReader("{}"))
	req.Header.Set("Api-Key", "0123456789abcdef0123456789abcdef")
	if o := newOutbound(nil, req); o.line != "POST https://api.example.com/openai/deployments/gpt-5-east/chat/completions" {
		t.Errorf("%s", o.line)
	}
}

func TestErrorInHTTP200HoldsNoAnswer(t *testing.T) {
	const answer = "partial answer of the model"
	for body, only := range map[string]bool{
		`{"error":{"message":"stopped","code":"x","type":"y","param":null},"usage":{"prompt_tokens":3}}`:           true,
		`{"base_resp":{"status_code":2013,"status_msg":"invalid params"},"choices":null,"id":"1","model":"m"}`:     true,
		`{"type":"error","error":{"details":[{"@type":"t","reason":"r"}],"message":"m"},"output":[],"content":""}`: true,
		`{"error":{"message":"m"},"response":{"output":[{"content":[{"text":"` + answer + `"}]}]}}`:                false,
		`{"error":{"message":"m","partial":{"delta":"` + answer + `"}}}`:                                           false,
		`{"error":{"message":{"content":"` + answer + `"}}}`:                                                       false,
		`{"error":{"message":"m"},"result":"` + answer + `"}`:                                                      false,
		`{"error":{"message":"m"},"choices":[{"text":"` + answer + `"}]}`:                                          false,
		`{"error":{"message":"m"},"output":["` + answer + `"]}`:                                                    false,
		`{"error":{"message":"cut`: false,
	} {
		if got := onlyError([]byte(body)); got != only {
			t.Errorf("%s: %v", body, got)
		}
		ex, _ := failedExchange(`{"messages":[]}`, body, nil)
		ex.status = 200
		if reply := ex.Evidence(nil).Reply; (reply.Omitted == "") != only || strings.Contains(fmt.Sprint(reply), answer) {
			t.Errorf("%s: %+v", body, reply)
		}
	}
}
