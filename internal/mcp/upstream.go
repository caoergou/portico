package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/model"
)

const maxMCPResponseBytes = 8 << 20

var alibabaCloudMetadataIP = netip.MustParseAddr("100.100.100.200")

func mcpDialControl(_, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("blocked MCP upstream address: invalid endpoint")
	}
	addr := ap.Addr().Unmap()
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr == netip.AddrFrom4([4]byte{255, 255, 255, 255}) || addr == alibabaCloudMetadataIP {
		return fmt.Errorf("blocked MCP upstream address %s: link-local and cloud metadata ranges are forbidden", addr)
	}
	return nil
}

// How a call failed. Each error of an Upstream starts with one of these or with
// model.ErrAcceptanceUnknown, for a call that was sent and of which nobody knows
// whether the tool ran. The rest of the text is for administrators: it can have
// the address of the server and words of its answer, without credentials and
// without what the member sent.
var (
	ErrNotReached = errors.New("could not connect to the tool server")
	ErrNotOpened  = errors.New("the tool server did not open a session, so the call was not sent")
	ErrRefused    = errors.New("the tool server answered with an error")
	// ErrToolFailed is for the caller: a Result with IsError is no error here.
	ErrToolFailed = errors.New("the tool reported an error")
)

// NotSent reports a failure before the call itself went out.
func NotSent(err error) bool { return errors.Is(err, ErrNotReached) || errors.Is(err, ErrNotOpened) }

func failed(ctx context.Context, kind error, text string) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return fmt.Errorf("%w: %w: %s", context.Canceled, kind, text)
	}
	return fmt.Errorf("%w: %s", kind, text)
}

const (
	maxErrorBytes    = 64 << 10 // of an answer that reports an error
	maxRecordedBytes = 2 << 10
)

// recordable is the text of a failed call without secrets and member input.
// reached tells that it can hold words of the server.
func recordable(hr *http.Request, req Request, text string, reached bool) string {
	var call struct {
		Name string `json:"name"` // the caller checked it against the granted tools
	}
	_ = json.Unmarshal(req.Params, &call)
	text, ok := model.CleanText(hr, strings.TrimSpace(strings.ToValidUTF8(text, "\uFFFD")), req.Method, call.Name)
	if !ok {
		return "the text is left out, because it could not be compared with the request"
	}
	if reached {
		text = withoutNumbers(text, hr.URL.Host, req.Params)
	}
	if len(text) > maxRecordedBytes {
		text = strings.ToValidUTF8(text[:maxRecordedBytes], "") + "…"
	}
	return text
}

// withoutNumbers removes the numbers that the member sent. CleanText leaves the
// short ones alone, but an error of a tool is about its arguments ("invalid PIN
// 7741"). The digits of the address and of a JSON escape are no such number.
func withoutNumbers(text, host string, params json.RawMessage) string {
	var call struct {
		Arguments any `json:"arguments"`
	}
	dec := json.NewDecoder(bytes.NewReader(params))
	dec.UseNumber()
	_ = dec.Decode(&call)
	sent := map[string]bool{}
	for _, n := range regexp.MustCompile(`[0-9]+`).FindAllString(fmt.Sprint(call.Arguments), -1) {
		sent[strings.TrimLeft(n, "0")] = true
	}
	parts := regexp.MustCompile(regexp.QuoteMeta(host) + `|\\u[0-9a-fA-F]{4}|[0-9]+`)
	return parts.ReplaceAllStringFunc(text, func(part string) string {
		if sent[strings.TrimLeft(part, "0")] {
			return model.MemberInputRemoved
		}
		return part
	})
}

// answers reports that r answers the request id: a server can also send its own
// requests and notices, or the answer to another call.
func (r Response) answers(id json.RawMessage) bool {
	return len(id) > 0 && bytes.Equal(r.ID, id) && (r.Result != nil) != (r.Error != nil)
}

// readAnswer finds the answer to the request id in a stream of events.
func readAnswer(r io.Reader, limit int, id json.RawMessage) (out Response, err error) {
	err = model.ReadEvents(r, limit, func(data []byte) bool {
		var event Response // nothing of an earlier event may stay
		if json.Unmarshal(data, &event) != nil || !event.answers(id) {
			return false
		}
		out = event
		return true
	})
	return out, err
}

func isStream(contentType string, body []byte) bool {
	return strings.HasPrefix(strings.ToLower(contentType), "text/event-stream") ||
		bytes.HasPrefix(body, []byte("data:")) || bytes.HasPrefix(body, []byte("event:")) ||
		bytes.Contains(body, []byte("\ndata:")) || bytes.Contains(body, []byte("\rdata:"))
}

// rpcMessage reports whether the body of an HTTP error holds JSON-RPC, which can
// be meant for somebody else, and whether it holds the result of a call.
func rpcMessage(body []byte) (message, result bool) {
	message = bytes.Contains(bytes.ToLower(body), []byte(`"jsonrpc"`))
	var one map[string]json.RawMessage
	var list []map[string]json.RawMessage
	if json.Unmarshal(body, &one) == nil {
		list = append(list, one)
	} else if json.Unmarshal(body, &list) != nil {
		return message, false
	}
	for _, fields := range list {
		has := map[string]bool{}
		for name := range fields {
			has[strings.ToLower(name)] = true
		}
		result = result || has["result"]
		message = message || has["result"] || has["method"] || has["id"] && has["error"]
	}
	return message, result
}

// Upstream is a client for one remote MCP server, keyed by the credential used,
// so each employee gets their own session.
type Upstream struct {
	URL    string
	client *http.Client
	mu     sync.Mutex
	sess   map[string]string // credential key -> Mcp-Session-Id
	seq    atomic.Int64
}

// NewUpstream returns a client for url with redirects disabled, link-local/IMDS
// dial-time blocking, and bounded response reads.
func NewUpstream(url string) *Upstream {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   mcpDialControl,
	}
	tr := &http.Transport{
		DialContext:           egress.Dial(dialer.DialContext),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	return &Upstream{
		URL: url,
		client: &http.Client{
			Timeout:   60 * time.Second,
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		sess: map[string]string{},
	}
}

// post sends one message and returns the result of the server.
func (u *Upstream) post(ctx context.Context, headers map[string]string, session string, req Request) (any, string, error) {
	b, _ := json.Marshal(req)
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, u.URL, bytes.NewReader(b))
	if err != nil {
		return nil, "", failed(ctx, ErrNotReached, "the address is not valid")
	}
	var connected atomic.Bool
	hr = hr.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}))
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "application/json, text/event-stream")
	hr.Header.Set("MCP-Protocol-Version", ProtocolVersion)
	if session != "" {
		hr.Header.Set("Mcp-Session-Id", session)
	}
	for k, v := range headers {
		hr.Header.Set(k, v)
	}
	fail := func(kind error, prefix, text string) (any, string, error) {
		if req.Method == "initialize" && kind != ErrNotReached {
			kind = ErrNotOpened
		}
		return nil, "", failed(ctx, kind, strings.TrimSuffix(prefix+recordable(hr, req, text, kind != ErrNotReached), ": "))
	}
	resp, err := u.client.Do(hr)
	if errors.Is(err, egress.ErrPublicDemo) {
		return nil, "", fmt.Errorf("%w: %w", ErrNotReached, egress.ErrPublicDemo)
	}
	if err != nil {
		// With a connection the server can have read the call.
		if connected.Load() {
			return fail(model.ErrAcceptanceUnknown, "", err.Error())
		}
		return fail(ErrNotReached, "", err.Error())
	}
	defer resp.Body.Close()
	newSess := resp.Header.Get("Mcp-Session-Id")
	if len(req.ID) == 0 && resp.StatusCode < 300 { // notification
		return nil, newSess, nil
	}
	if resp.StatusCode == http.StatusNotFound && session != "" {
		return nil, "", errSessionGone
	}
	var out Response
	status := ""
	if resp.StatusCode >= 300 {
		status = fmt.Sprintf("HTTP %d: ", resp.StatusCode)
	}
	contentType := resp.Header.Get("Content-Type")
	if resp.StatusCode < 300 && isStream(contentType, nil) {
		if out, err = readAnswer(resp.Body, maxMCPResponseBytes, req.ID); errors.Is(err, io.ErrUnexpectedEOF) {
			return fail(model.ErrAcceptanceUnknown, "", "the stream ended without a complete answer to this call")
		} else if err != nil {
			return fail(model.ErrAcceptanceUnknown, "", err.Error())
		}
	} else {
		limit := maxMCPResponseBytes
		if resp.StatusCode >= 300 {
			limit = maxErrorBytes
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
		cut, body := err != nil || len(raw) > limit, bytes.TrimSpace(raw)
		stream := resp.StatusCode >= 300 && isStream(contentType, body)
		switch {
		case cut:
			out = Response{}
		case stream:
			out, _ = readAnswer(bytes.NewReader(raw), limit, req.ID)
		case json.Unmarshal(raw, &out) != nil:
			out = Response{}
		}
		switch {
		case out.answers(req.ID) && (resp.StatusCode < 300 || out.Error != nil):
		case resp.StatusCode >= 300:
			// As for a model provider: a refusal is certain below 500, and when
			// the answer can be read. A result next to it says the opposite.
			isJSON := bytes.HasPrefix(body, []byte("{")) || bytes.HasPrefix(body, []byte("["))
			message, result := rpcMessage(body)
			kind := model.ErrAcceptanceUnknown
			if model.UnbilledRejection(resp.StatusCode) && !result && !stream {
				kind = ErrRefused
			}
			switch {
			case cut: // the end of a quote can be missing
				return fail(model.ErrAcceptanceUnknown, status, "the answer is too long or broke off")
			case stream:
				return fail(kind, status, "the answer is a stream without an error for this call")
			case kind == ErrRefused && out.Error != nil && (len(out.ID) == 0 || string(out.ID) == "null"):
				// A server that cannot read a request names no ID. This is the
				// answer to our request, so it can be about no other call.
				return fail(kind, status, rpcErrorText(out.Error))
			case message:
				return fail(kind, status, "the answer is a JSON-RPC message, but no error for this call")
			case isJSON && !json.Valid(body):
				return fail(model.ErrAcceptanceUnknown, status, "the answer cannot be read")
			}
			return fail(kind, status, string(raw))
		case err != nil:
			return fail(model.ErrAcceptanceUnknown, "", err.Error())
		case cut:
			return fail(model.ErrAcceptanceUnknown, "", fmt.Sprintf("the answer exceeds %d bytes", limit))
		default:
			return fail(model.ErrAcceptanceUnknown, "", "the answer is not one to this call")
		}
	}
	if out.Error != nil {
		return fail(ErrRefused, status, rpcErrorText(out.Error))
	}
	return out.Result, newSess, nil
}

func rpcErrorText(e *RPCError) string { return fmt.Sprintf("JSON-RPC error %d: %s", e.Code, e.Message) }

var errSessionGone = fmt.Errorf("session gone")

func (u *Upstream) id() json.RawMessage { return json.RawMessage(fmt.Sprint(u.seq.Add(1))) }

func (u *Upstream) session(ctx context.Context, credKey string, headers map[string]string) (string, error) {
	u.mu.Lock()
	s, ok := u.sess[credKey]
	u.mu.Unlock()
	if ok {
		return s, nil
	}
	params, _ := json.Marshal(map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "tollarch", "version": "0"},
	})
	_, sess, err := u.post(ctx, headers, "", Request{JSONRPC: "2.0", ID: u.id(), Method: "initialize", Params: params})
	if err != nil {
		return "", err
	}
	_, _, _ = u.post(ctx, headers, sess, Request{JSONRPC: "2.0", Method: "notifications/initialized"})
	u.mu.Lock()
	u.sess[credKey] = sess
	u.mu.Unlock()
	return sess, nil
}

// Call sends one request, opening (or reopening) a session first. A request that
// was sent once stays sent, whatever happens to its repetition.
func (u *Upstream) Call(ctx context.Context, credKey string, headers map[string]string, method string, params any) (json.RawMessage, error) {
	refused := func(err error) error {
		reason := err.Error()
		for _, prefix := range []error{context.Canceled, ErrNotOpened} {
			reason = strings.TrimPrefix(reason, prefix.Error()+": ")
		}
		return failed(ctx, ErrRefused, "HTTP 404: the session is gone, and a new one could not be used: "+reason)
	}
	for attempt := 0; attempt < 2; attempt++ {
		sess, err := u.session(ctx, credKey, headers)
		if err != nil {
			if attempt > 0 {
				err = refused(err)
			}
			return nil, err
		}
		p, _ := json.Marshal(params)
		result, _, err := u.post(ctx, headers, sess, Request{JSONRPC: "2.0", ID: u.id(), Method: method, Params: p})
		if err == errSessionGone {
			u.mu.Lock()
			delete(u.sess, credKey)
			u.mu.Unlock()
			continue
		}
		if err != nil {
			if attempt > 0 && NotSent(err) {
				err = refused(err)
			}
			return nil, err
		}
		b, _ := json.Marshal(result)
		return b, nil
	}
	return nil, failed(ctx, ErrRefused, "HTTP 404: the session kept expiring")
}

// ListTools returns the upstream's tools.
func (u *Upstream) ListTools(ctx context.Context, credKey string, headers map[string]string) ([]Tool, error) {
	raw, err := u.Call(ctx, credKey, headers, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []Tool `json:"tools"`
	}
	return out.Tools, json.Unmarshal(raw, &out)
}

// CallTool runs one upstream tool.
func (u *Upstream) CallTool(ctx context.Context, credKey string, headers map[string]string, name string, args map[string]any) (Result, error) {
	raw, err := u.Call(ctx, credKey, headers, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return Result{}, err
	}
	var res Result
	if !isToolResult(raw) || json.Unmarshal(raw, &res) != nil {
		return Result{}, failed(ctx, model.ErrAcceptanceUnknown, "the answer is not the result of a tool")
	}
	var sent struct {
		StructuredContent json.RawMessage `json:"structuredContent"`
	}
	if res.StructuredContent != nil && json.Unmarshal(raw, &sent) == nil {
		res.StructuredContent = sent.StructuredContent // with its long numbers, as in Response
	}
	return res, nil
}

// isToolResult checks what the protocol requires: "content", also beside
// structuredContent, as a list of blocks that name their type and hold what a
// block of this type is for. The list may be empty, and a type may be one that
// this gateway does not know.
func isToolResult(raw []byte) bool {
	var res struct {
		Content []map[string]any `json:"content"`
	}
	if json.Unmarshal(raw, &res) != nil || res.Content == nil {
		return false
	}
	return !slices.ContainsFunc(res.Content, func(block map[string]any) bool {
		kind, _ := block["type"].(string)
		switch strings.TrimSpace(kind) {
		case "":
			return true
		case "text":
			return !isText(block["text"])
		case "image", "audio":
			return !isText(block["data"])
		case "resource_link":
			return !isText(block["uri"])
		case "resource":
			resource, _ := block["resource"].(map[string]any)
			return !isText(resource["text"]) && !isText(resource["blob"])
		}
		return false
	})
}

func isText(v any) bool {
	_, ok := v.(string)
	return ok
}
