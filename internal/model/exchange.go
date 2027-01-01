package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

// Where an outbound call stopped before a complete reply arrived.
const (
	StageNotSent = "not_sent" // refused inside the gateway
	StageBlocked = "blocked"  // the outbound address rules refused the destination
	StageDNS     = "dns"
	StageConnect = "connect"
	StageProxy   = "proxy"
	StageTLS     = "tls"
	StageNoReply = "no_reply" // connected, no response headers
	StageReading = "reading"  // the reply broke off
)

const exchangeBodyLimit = 64 << 10

// Exchange observes one outbound call at the egress choke point. It holds
// facts about the call. The text of a failed call stays in memory until the
// attempt is recorded. It leaves this type through Evidence, cleaned, and
// through ProviderMessage for tests.
type Exchange struct {
	keepAll       bool
	searches      searchReceipt
	streamReceipt streamReceiptCheck

	mu          sync.Mutex
	memberText  any      // the client's request, for comparison only
	known       []string // names the record holds anyway
	outbound    outbound
	started     time.Time
	connected   *int64 // milliseconds after started
	sent        *int64
	replied     *int64
	proto       string
	header      http.Header
	stage       string
	timedOut    bool
	canceled    bool
	endpoint    string
	status      int
	requestID   string
	contentType string
	bytes       int64
	body        []byte

	onRateLimits func(http.Header)
}

type exchangeKey struct{}

// ObserveExchange returns a context whose outbound call reports to the
// returned Exchange. Several calls under one context leave the last one.
// fixedPrompt keeps the reply of successful calls too, which providers use for
// inline errors. Pass true only when the request holds no member content.
func ObserveExchange(ctx context.Context, fixedPrompt bool) (context.Context, *Exchange) {
	ex := &Exchange{keepAll: fixedPrompt, stage: StageNotSent}
	return context.WithValue(ctx, exchangeKey{}, ex), ex
}

type signInKey struct{}

// signingIn marks the calls that fetch a token before the request itself. Both
// sides of such a call hold credentials, so its text is never kept.
func signingIn(ctx context.Context) context.Context {
	return context.WithValue(ctx, signInKey{}, true)
}

// CompareWith names what a member's request held before translation, and the
// names that may stay in a reply. Call it before the request is sent.
func (ex *Exchange) CompareWith(request any, known ...string) {
	ex.mu.Lock()
	ex.memberText, ex.known = request, known
	ex.mu.Unlock()
}

// Release drops the text of both sides. The attempt is recorded.
func (ex *Exchange) Release() {
	if ex == nil {
		return
	}
	ex.mu.Lock()
	ex.searches.seen = nil
	ex.memberText, ex.outbound, ex.body, ex.header = nil, outbound{}, nil, nil
	ex.mu.Unlock()
}

func exchangeFrom(ctx context.Context) *Exchange {
	ex, _ := ctx.Value(exchangeKey{}).(*Exchange)
	return ex
}

func (ex *Exchange) set(stage string) {
	if ex == nil {
		return
	}
	ex.mu.Lock()
	ex.stage = stage
	ex.mu.Unlock()
}

// start forgets an earlier call and records host and path. The query and any
// user information are left out: both can carry a credential.
func (ex *Exchange) start(m *manifest.Manifest, req *http.Request) {
	if ex == nil {
		return
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	ex.stage, ex.timedOut, ex.status, ex.requestID, ex.contentType, ex.bytes, ex.body = StageConnect, false, 0, "", "", 0, nil
	ex.canceled = false
	ex.connected, ex.sent, ex.replied, ex.proto, ex.header = nil, nil, nil, "", nil
	ex.searches = searchReceipt{}
	ex.streamReceipt = streamReceiptCheck{}
	ex.started = time.Now()
	ex.outbound = newOutbound(m, req)
	ex.endpoint = ex.outbound.path
}

// mark notes when a step was first reached.
func (ex *Exchange) mark(at **int64) {
	if *at == nil {
		ms := time.Since(ex.started).Milliseconds()
		*at = &ms
	}
}

func (ex *Exchange) trace() *httptrace.ClientTrace {
	if ex == nil {
		return &httptrace.ClientTrace{}
	}
	return &httptrace.ClientTrace{
		DNSStart:          func(httptrace.DNSStartInfo) { ex.set(StageDNS) },
		ConnectStart:      func(string, string) { ex.set(StageConnect) },
		TLSHandshakeStart: func() { ex.set(StageTLS) },
		GotConn: func(httptrace.GotConnInfo) {
			ex.mu.Lock()
			defer ex.mu.Unlock()
			ex.stage = StageNoReply
			ex.mark(&ex.connected)
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			ex.mu.Lock()
			defer ex.mu.Unlock()
			if info.Err == nil {
				ex.mark(&ex.sent)
			}
		},
	}
}

// fail records a call that returned no response. result is the classified
// error and cause the transport's own.
func (ex *Exchange) fail(result, cause error, dialFailed bool) {
	if ex == nil {
		return
	}
	var dns *net.DNSError
	ex.mu.Lock()
	defer ex.mu.Unlock()
	switch {
	case errors.Is(result, ErrBlockedAddress):
		ex.stage = StageBlocked
	case errors.Is(result, ErrProxyNotReached):
		ex.stage = StageProxy
	case errors.Is(result, ErrProviderNotReached) && errors.As(cause, &dns):
		ex.stage = StageDNS
	}
	ex.timedOut = errors.Is(result, context.DeadlineExceeded)
	// The caller can leave after a real connection failure. The classified
	// error alone can include that later cancellation.
	ex.canceled = !dialFailed && errors.Is(cause, context.Canceled) && errors.Is(result, context.Canceled)
}

func (ex *Exchange) reply(resp *http.Response) {
	if ex == nil {
		return
	}
	ids := http.Header{}
	captureRequestID(ids, resp.Header)
	ex.mu.Lock()
	ex.stage, ex.status, ex.requestID = "", resp.StatusCode, ids.Get("X-Request-Id")
	ex.contentType = strings.ToLower(resp.Header.Get("Content-Type"))
	ex.proto, ex.header = resp.Proto, resp.Header
	ex.mark(&ex.replied)
	observe := ex.onRateLimits
	var signals http.Header
	if !ex.providerReplyLocked() {
		observe = nil
	}
	if observe != nil {
		signals = ex.rateLimitHeadersLocked("")
	}
	ex.mu.Unlock()
	// Timestamp even a bare error. The protocol still decides whether to
	// forward Retry-After, which is never passed to the listener.
	if observe != nil && (len(signals) != 0 || resp.StatusCode >= 400) {
		observe(signals)
	}
	if resp.Body != nil {
		resp.Body = &exchangeBody{ReadCloser: resp.Body, ex: ex}
	}
}

// OnRateLimits registers a listener before the call starts. A response can
// take minutes to stream, so notify the router before returning its body.
func (ex *Exchange) OnRateLimits(observe func(http.Header)) {
	ex.mu.Lock()
	ex.onRateLimits = observe
	ex.mu.Unlock()
}

// IsPrivateRateLimitHeader identifies provider quota signals used by the
// router. Retry-After has separate rules for forwarding to callers.
func IsPrivateRateLimitHeader(name string) bool {
	name = strings.ToLower(name)
	return name == "retry-after-ms" || strings.HasPrefix(name, "anthropic-ratelimit-") ||
		strings.HasPrefix(name, "x-ratelimit-")
}

// RateLimitHeaders gives routing the quota signals of this attempt only.
// Keep the protocol handler's Retry-After decision and leave its response alone.
func (ex *Exchange) RateLimitHeaders(retryAfter string) http.Header {
	ex.mu.Lock()
	defer ex.mu.Unlock()
	return ex.rateLimitHeadersLocked(retryAfter)
}

func (ex *Exchange) providerReplyLocked() bool {
	return !ex.outbound.signIn && (ex.status < 300 || ex.status >= 400)
}

func (ex *Exchange) rateLimitHeadersLocked(retryAfter string) http.Header {
	var h http.Header
	if retryAfter != "" {
		h = http.Header{"Retry-After": {retryAfter}}
	}
	if !ex.providerReplyLocked() {
		return h
	}
	for name := range ex.header {
		if IsPrivateRateLimitHeader(name) {
			if h == nil {
				h = make(http.Header)
			}
			h.Set(name, ex.header.Get(name))
		}
	}
	return h
}

type exchangeBody struct {
	io.ReadCloser
	ex *Exchange
}

func (b *exchangeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	ex := b.ex
	ex.mu.Lock()
	defer ex.mu.Unlock()
	limit := ex.limit()
	chunk := p[:n]
	if len(ex.body) == 0 {
		chunk = bytes.TrimLeft(chunk, " \t\r\n")
	}
	if room := limit - len(ex.body); room > 0 {
		ex.body = append(ex.body, chunk[:min(len(chunk), room)]...)
	}
	ex.bytes += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		ex.stage = StageReading
		ex.timedOut = errors.Is(err, ErrStreamIdleTimeout) || errors.Is(err, context.DeadlineExceeded)
	}
	return n, err
}

// limit is how much of the reply is held. Some providers report an error as
// JSON with HTTP 200, so that much of a JSON reply is held as well. Of anything
// else the first byte tells JSON from other text.
func (ex *Exchange) limit() int {
	if ex.keepAll || ex.status >= 300 || isJSONMediaType(ex.contentType) {
		return exchangeBodyLimit
	}
	return 1
}

// ExchangeFacts is what may be stored about a failed call.
type ExchangeFacts struct {
	Endpoint, Stage string
	RequestLine     string // method and address without query
	TimedOut        bool
	Canceled        bool // the transport stopped because the request was canceled
	Status          int
	ReplyFormat     string // json | stream | empty | other; empty without a reply
	ReplyBytes      int64
	// Milliseconds after the call started; nil for a step that was not reached.
	ConnectedMS, SentMS, RepliedMS *int64
}

// Facts reports the call without any reply text.
func (ex *Exchange) Facts() ExchangeFacts {
	if ex == nil {
		return ExchangeFacts{}
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	f := ExchangeFacts{Endpoint: ex.endpoint, RequestLine: ex.outbound.line, Stage: ex.stage, TimedOut: ex.timedOut, Status: ex.status, ReplyBytes: ex.bytes,
		Canceled: ex.canceled, ConnectedMS: ex.connected, SentMS: ex.sent, RepliedMS: ex.replied}
	if ex.status != 0 {
		complete := ex.limit() > 1 && int64(len(ex.body)) < exchangeBodyLimit && ex.stage == ""
		switch {
		case ex.bytes == 0:
			f.ReplyFormat = "empty"
		case strings.HasPrefix(ex.contentType, "text/event-stream"):
			f.ReplyFormat = "stream"
		case (bytes.HasPrefix(ex.body, []byte("{")) || bytes.HasPrefix(ex.body, []byte("["))) && (!complete || json.Valid(ex.body)):
			f.ReplyFormat = "json"
		default:
			f.ReplyFormat = "other"
		}
	}
	return f
}

// ProviderError reads the error identity from the observed failure reply. It
// is nil when there was no failure reply.
func (ex *Exchange) ProviderError() *ProviderError {
	if ex == nil {
		return nil
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if ex.status >= 400 {
		return newProviderError(ex.status, ex.body)
	}
	return inlineProviderError(ex.status, ex.body)
}

// ProviderMessage returns the provider's own explanation, unredacted. It is
// empty unless the request held a fixed prompt: a provider may quote the
// request in its message (INV-08).
func (ex *Exchange) ProviderMessage() string {
	if ex == nil || !ex.keepAll {
		return ""
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if ex.outbound.signIn {
		return ""
	}
	if ex.status < 400 && inlineProviderError(ex.status, ex.body) == nil {
		return ""
	}
	envelope, ok := decodeFailureEnvelope(ex.body)
	if !ok {
		return ""
	}
	var inner struct {
		Message json.RawMessage `json:"message"`
	}
	_ = json.Unmarshal(envelope["error"], &inner)
	var base struct {
		Message json.RawMessage `json:"status_msg"`
	}
	_ = json.Unmarshal(envelope["base_resp"], &base)
	for _, raw := range []json.RawMessage{inner.Message, envelope["message"], envelope["error"], base.Message, envelope["detail"]} {
		var text string
		if json.Unmarshal(raw, &text) == nil && strings.TrimSpace(text) != "" {
			return text
		}
	}
	return ""
}
