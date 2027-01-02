package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/echo"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/manifest"
)

// Marks that stand for removed text. The console shows them in the reader's
// language.
const (
	SecretRemoved      = "⟦key removed⟧"
	MemberInputRemoved = "⟦member input removed⟧"
)

// Why the body of a reply is not part of the record.
const (
	OmittedNotCompared = "not_compared" // it may quote the member's request
	OmittedModelOutput = "model_output" // it may hold the model's answer
	OmittedSignIn      = "sign_in"      // a token exchange, both sides are secret
)

// WireText is one side of a call as an administrator may read it.
type WireText struct {
	Start   string   // status line or request line
	Headers []string // "name: value"
	Body    string
	Bytes   int64  // size of the original body
	Cut     bool   // the body is longer than what is kept
	Omitted string // why there is no body
}

// Evidence is what a failed call leaves in the record. It holds no secret and
// no text that a member sent (INV-07, INV-08).
type Evidence struct {
	Reply             *WireText // nil without a reply
	Request           *WireText // only for the fixed request of a test
	Type, Code, Param string    // the provider's error identity
	NamedFields       string    // see ProviderError.NamedFields
	RequestID         string    // the provider's own ID of the call
}

// outbound refers to the request as it was sent.
type outbound struct {
	signIn  bool
	line    string // method and address
	path    string // host and path
	header  http.Header
	body    func() (io.ReadCloser, error)
	length  int64
	secrets []string
}

// plainHeaders hold no credential. Every other request header is treated as one.
var plainHeaders = map[string]bool{
	"Accept": true, "Accept-Encoding": true, "Anthropic-Beta": true, "Anthropic-Version": true, "Content-Length": true,
	"Content-Type": true, "Mcp-Protocol-Version": true, "Openai-Beta": true, "User-Agent": true, "X-Amz-Content-Sha256": true, "X-Amz-Date": true,
}

func newOutbound(m *manifest.Manifest, req *http.Request) outbound {
	o := outbound{
		signIn: req.Context().Value(signInKey{}) != nil,
		header: req.Header, body: req.GetBody, length: req.ContentLength,
	}
	if m != nil {
		o.secrets = append(o.secrets, m.Secret("api_key"))
		if m.ProxyURL != nil {
			password, _ := m.ProxyURL.User.Password()
			o.secrets = append(o.secrets, password)
		}
	}
	for name, values := range req.Header {
		if !plainHeaders[name] {
			for _, value := range values {
				o.secrets = append(o.secrets, strings.TrimPrefix(value, "Bearer "))
			}
		}
	}
	for _, values := range req.URL.Query() {
		o.secrets = append(o.secrets, values...)
	}
	// An administrator can type a key into the address of an account.
	parts := strings.Split(req.URL.EscapedPath(), "/")
	for i, part := range parts {
		parts[i] = mark(part, secretCuts(part, o.secrets))
	}
	o.path = req.URL.Host + strings.Join(parts, "/")
	o.line = req.Method + " " + req.URL.Scheme + "://" + o.path
	return o
}

// Evidence cleans what a failed call left behind. err is the failure that the
// caller saw; it names the provider's error when that came inside a stream.
// Every text of the reply that is stored or logged passes through clean, all of
// them in one call: the request is read once and one time limit covers it.
func (ex *Exchange) Evidence(err error) Evidence {
	if ex == nil {
		return Evidence{}
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	var out Evidence
	var body *field
	id := ex.idField()
	fields := []*field{id}
	seen := ex.identity(err)
	named := []*field{{text: seen.Type, key: "type"}, {text: seen.Code, key: "code"}, {text: seen.Param, key: "param"}}
	for _, f := range named {
		if len(f.text) > maxIdentity || !echo.Comparable(f.text) {
			f.text = ""
		}
		f.compare = !echo.ProtocolWord(f.text)
		fields = append(fields, f)
	}
	if ex.status != 0 {
		if out.Reply, body = ex.replyText(); body != nil {
			fields = append(fields, body)
		}
	}
	ex.clean(fields)
	out.RequestID = id.whole()
	out.Type, out.Code, out.Param, out.NamedFields = named[0].whole(), named[1].whole(), named[2].whole(), seen.NamedFields
	if out.Reply != nil && out.RequestID != "" {
		name := "x-request-id: "
		if ex.header.Get("X-Request-Id") == "" {
			name = "request-id: "
		}
		out.Reply.Headers = append(out.Reply.Headers, name+out.RequestID)
	}
	switch {
	case body == nil:
	case !body.ok:
		out.Reply.Omitted = OmittedNotCompared
	default:
		out.Reply.setBody(body.clean)
	}
	if ex.keepAll && !ex.outbound.signIn && ex.outbound.line != "" {
		out.Request = ex.requestText()
	}
	return out
}

// RequestID is the provider's ID of a call that did not fail.
func (ex *Exchange) RequestID() string {
	if ex == nil {
		return ""
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	id := ex.idField()
	ex.clean([]*field{id})
	return id.whole()
}

const maxIdentity = 256

// identity reads which error the provider reported, not yet cleaned.
func (ex *Exchange) identity(err error) ProviderError {
	var seen *ProviderError
	if ex.status != 0 && !ex.outbound.signIn {
		if ex.status >= 400 {
			seen = newProviderError(ex.status, ex.body)
		} else {
			seen = inlineProviderError(ex.status, ex.body)
		}
	}
	if seen == nil || seen.Type+seen.Code+seen.Param == "" {
		var inner *ProviderError
		if errors.As(err, &inner) && inner != nil {
			seen = inner
		}
	}
	if seen == nil {
		return ProviderError{}
	}
	return *seen
}

// knownMedia are the content types that the record names. A provider can write
// anything into the header, so any other value is left out.
var knownMedia = map[string]bool{
	"application/json": true, "application/problem+json": true, "application/x-ndjson": true, "application/octet-stream": true,
	"application/xml": true, "text/xml": true, "text/html": true, "text/plain": true, "text/event-stream": true,
	"application/vnd.amazon.eventstream": true, "audio/mpeg": true, "audio/wav": true, "multipart/form-data": true,
}

// replyText returns the reply without its request ID and body, and the body to
// clean when it may be stored.
func (ex *Exchange) replyText() (*WireText, *field) {
	out := &WireText{Start: strings.TrimSpace(fmt.Sprintf("%s %d %s", ex.proto, ex.status, http.StatusText(ex.status))), Bytes: ex.bytes}
	if media, params, err := mime.ParseMediaType(ex.header.Get("Content-Type")); err == nil && knownMedia[media] {
		if charset := strings.ToLower(params["charset"]); charset == "utf-8" {
			media += "; charset=utf-8"
		}
		out.Headers = append(out.Headers, "content-type: "+media)
	}
	if wait := retryAfter(ex.header.Get("Retry-After")); wait != "" {
		out.Headers = append(out.Headers, "retry-after: "+wait)
	}
	switch {
	case ex.outbound.signIn:
		out.Omitted = OmittedSignIn
		return out, nil
	case ex.bytes == 0:
		return out, nil
	case !ex.keepAll && ex.status < 300 && (inlineProviderError(ex.status, ex.body) == nil || !onlyError(ex.body)):
		out.Omitted = OmittedModelOutput
		return out, nil
	}
	body := ex.body
	if out.Cut = len(body) >= exchangeBodyLimit; out.Cut {
		// A quote that the limit cut short is too short to recognize.
		body = body[:len(body)-64]
		for i := 0; i < utf8.UTFMax && !utf8.Valid(body); i++ {
			body = body[:len(body)-1]
		}
	}
	text := string(body)
	if ex.keepAll {
		text = strings.ToValidUTF8(text, "\uFFFD")
	} else if !echo.Comparable(text) {
		out.Omitted = OmittedNotCompared
		return out, nil
	}
	return out, &field{text: text, compare: true}
}

// setBody keeps at most exchangeBodyLimit bytes. The marks can be longer than
// the text that they replace.
func (w *WireText) setBody(text string) {
	if len(text) > exchangeBodyLimit {
		w.Cut = true
		text = text[:exchangeBodyLimit]
		for i := 0; i < utf8.UTFMax && !utf8.ValidString(text); i++ {
			text = text[:len(text)-1]
		}
		if open := strings.LastIndex(text, "⟦"); open > strings.LastIndex(text, "⟧") {
			text = text[:open]
		}
	}
	w.Body = text
}

// retryAfter returns the value when it is a number of seconds or a date.
func retryAfter(value string) string {
	if _, err := strconv.ParseUint(value, 10, 20); err == nil {
		return value
	}
	if at, err := http.ParseTime(value); err == nil {
		return at.UTC().Format(http.TimeFormat)
	}
	return ""
}

// errorFields are the fields of an error envelope that may hold text.
var errorFields = map[string]bool{
	"error": true, "errors": true, "type": true, "code": true, "param": true, "message": true, "msg": true, "status": true, "reason": true,
	"detail": true, "details": true, "@type": true, "domain": true, "base_resp": true, "status_msg": true, "error_code": true, "error_msg": true,
	"request_id": true, "requestId": true, "trace_id": true, "id": true, "object": true, "model": true, "created_at": true,
}

// onlyError reports that a reply with HTTP 200 holds an error and nothing that
// can be an answer, at any depth. A field that this function does not know may
// be one, unless it holds no text.
func onlyError(body []byte) bool {
	var v any
	if json.Unmarshal(bytes.TrimPrefix(bytes.TrimSpace(body), []byte("\xef\xbb\xbf")), &v) != nil {
		return false
	}
	var clear func(v any, known bool) bool
	clear = func(v any, known bool) bool {
		switch v := v.(type) {
		case string:
			return known || v == ""
		case []any:
			for _, item := range v {
				if !clear(item, known) {
					return false
				}
			}
		case map[string]any:
			for name, item := range v {
				if !clear(item, errorFields[name]) {
					return false
				}
			}
		}
		return true
	}
	return clear(v, false)
}

func (ex *Exchange) requestText() *WireText {
	o := ex.outbound
	out := &WireText{Start: o.line}
	names := make([]string, 0, len(o.header))
	for name := range o.header {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		value := SecretRemoved
		if plainHeaders[name] {
			value = o.header.Get(name)
		} else if strings.HasPrefix(o.header.Get(name), "Bearer ") {
			value = "Bearer " + SecretRemoved
		}
		out.Headers = append(out.Headers, strings.ToLower(name)+": "+value)
	}
	out.Bytes = max(o.length, 0)
	if o.body == nil {
		return out
	}
	reader, err := o.body()
	if err != nil {
		return out
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, exchangeBodyLimit+1))
	if err != nil {
		return out
	}
	if out.Cut = len(raw) > exchangeBodyLimit; out.Cut {
		raw = raw[:exchangeBodyLimit]
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, raw, "", "  ") == nil {
		raw = pretty.Bytes()
	}
	body := &field{text: strings.ToValidUTF8(string(raw), "\uFFFD")}
	ex.clean([]*field{body})
	out.setBody(body.clean)
	return out
}

// field is one text of a reply on its way into the record.
type field struct {
	text    string
	key     string // its name in the reply
	id      bool
	compare bool // it may repeat what a member sent

	clean string
	ok    bool // false when it could not be compared; clean is then empty
}

// whole returns a value that is only worth keeping when nothing was removed.
func (f *field) whole() string {
	if !f.ok || f.clean != f.text {
		return ""
	}
	return f.text
}

// idField holds the provider's request ID when it looks like one. Random IDs are
// not compared: only words and long numbers can repeat something. A call that
// cannot be compared at all, such as an audio upload, so keeps its random ID.
func (ex *Exchange) idField() *field {
	f := &field{id: true}
	letters, digits, words := 0, 0, 0
	for i := range len(ex.requestID) {
		switch c := ex.requestID[i]; {
		case c >= '0' && c <= '9':
			letters, digits = 0, digits+1
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letters, digits = letters+1, 0
		case strings.IndexByte("-_.:/+=", c) >= 0:
			letters, digits = 0, 0
		default:
			return f
		}
		if letters == 3 {
			words++
		}
		f.compare = f.compare || letters >= 5 || digits >= 6 || words >= 2
	}
	f.text = ex.requestID
	return f
}

// UnbilledRejection reports an HTTP status by which a server says that it did
// not take the request on. A status from 500 on is never one of them: it can
// also come from something in front of the server.
func UnbilledRejection(status int) bool {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusPaymentRequired,
		http.StatusForbidden, http.StatusNotFound, http.StatusRequestTimeout, http.StatusConflict,
		http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity,
		http.StatusTooManyRequests:
		return true
	}
	return false
}

// CleanText is Evidence for a text about a call that no Exchange observed: it
// removes the credentials of req and what the text repeats from its body. known
// are names that may stay. ok is false when the text cannot be compared.
func CleanText(req *http.Request, text string, known ...string) (clean string, ok bool) {
	if !echo.Comparable(text) {
		return "", false
	}
	ex := &Exchange{outbound: newOutbound(nil, req), known: known}
	f := &field{text: text, compare: true}
	ex.clean([]*field{f})
	return f.clean, f.ok
}

type cut struct {
	echo.Span
	mark string
}

func secretCuts(text string, secrets []string) []cut {
	var cuts []cut
	for _, s := range echo.FindSecrets(text, secrets) {
		cuts = append(cuts, cut{s, SecretRemoved})
	}
	for _, s := range guardrails.DefaultDetector().Detect(text) {
		cuts = append(cuts, cut{echo.Span{Start: s.Start, End: s.End}, SecretRemoved})
	}
	return cuts
}

// clean removes secrets and, for a member's request, everything that repeats
// it. Fields that could not be compared get ok false and no text.
func (ex *Exchange) clean(fields []*field) {
	var texts []echo.Text
	var compared []*field
	for _, f := range fields {
		if f.compare && !ex.keepAll && f.text != "" {
			texts = append(texts, echo.Text{Body: f.text, Key: f.key, ID: f.id})
			compared = append(compared, f)
		}
	}
	cuts := map[*field][]cut{}
	failed := false
	if len(compared) > 0 {
		var spans [][]echo.Span
		sent, ok := ex.sentBody()
		if ok {
			sources := []echo.Source{echo.JSON(sent)}
			if ex.memberText != nil {
				sources = append(sources, echo.Value(ex.memberText))
			}
			var err error
			spans, err = echo.FindAll(texts, ex.known, sources...)
			ok = err == nil
		}
		failed = !ok
		for i, f := range compared {
			for k := 0; ok && k < len(spans[i]); k++ {
				cuts[f] = append(cuts[f], cut{spans[i][k], MemberInputRemoved})
			}
		}
	}
	for _, f := range fields {
		if failed && slices.Contains(compared, f) {
			continue
		}
		f.ok = true
		f.clean = mark(f.text, append(secretCuts(f.text, ex.outbound.secrets), cuts[f]...))
	}
}

// mark puts the marks in place of the cuts. Where two overlap, the secret wins.
func mark(text string, cuts []cut) string {
	slices.SortStableFunc(cuts, func(a, b cut) int { return a.Start - b.Start })
	var out strings.Builder
	at := 0
	for i := 0; i < len(cuts); {
		c := cuts[i]
		for i++; i < len(cuts) && cuts[i].Start <= c.End; i++ {
			c.End = max(c.End, cuts[i].End)
			if cuts[i].mark == SecretRemoved {
				c.mark = SecretRemoved
			}
		}
		out.WriteString(text[at:c.Start])
		out.WriteString(c.mark)
		at = c.End
	}
	out.WriteString(text[at:])
	return out.String()
}

// sentBody reads the translated request again. It is JSON for every format
// that can be compared.
func (ex *Exchange) sentBody() ([]byte, bool) {
	if ex.outbound.body == nil || ex.outbound.length < 0 || ex.outbound.length > echo.MaxSource {
		return nil, false
	}
	reader, err := ex.outbound.body()
	if err != nil {
		return nil, false
	}
	defer reader.Close()
	raw, err := io.ReadAll(io.LimitReader(reader, echo.MaxSource+1))
	return raw, err == nil && len(raw) <= echo.MaxSource
}
