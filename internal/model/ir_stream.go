package model

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"math"

	"github.com/caoergou/portico/internal/pricing"
)

// StreamEventKind discriminates canonical streaming events across all protocols.
type StreamEventKind string

const (
	StreamEventStart          StreamEventKind = "start"
	StreamEventReasoningDelta StreamEventKind = "reasoning_delta"
	StreamEventReasoningDone  StreamEventKind = "reasoning_done"
	StreamEventTextDelta      StreamEventKind = "text_delta"
	StreamEventToolCallStart  StreamEventKind = "tool_call_start"
	StreamEventToolCallDelta  StreamEventKind = "tool_call_delta"
	StreamEventToolCallDone   StreamEventKind = "tool_call_done"
	StreamEventUsage          StreamEventKind = "usage"
	StreamEventTerminal       StreamEventKind = "terminal"
	StreamEventError          StreamEventKind = "error"
	StreamEventKeepAlive      StreamEventKind = "keepalive"
)

// CanonicalStreamEvent is one normalized event emitted by an upstream stream decoder
// and consumed by a client stream encoder.
type CanonicalStreamEvent struct {
	Kind StreamEventKind

	// Stream / item metadata
	ID               string
	Model            string
	Index            int
	StopReason       IRStopReason
	StopSequence     string
	IncompleteReason string

	// Text / Reasoning deltas
	Text            string
	Refusal         bool
	ReasoningKind   ReasoningKind
	SealedOrRawData string

	// Tool call deltas
	ToolCallID       string
	ToolName         string
	ToolNamespace    string
	ArgumentsDelta   string
	IsCustomTool     bool
	ThoughtSignature string

	// Cumulative or delta usage (merged monotonically by StreamTerminalVerifier)
	Usage           pricing.Usage
	ReasoningTokens *float64
	RawUsage        map[string]any

	// Error details when Kind == StreamEventError
	Err error

	// Optional dialect-scoped wire frame metadata for same-dialect fidelity
	OriginProtocol Protocol
	RawEvent       string
	RawData        []byte
	RawFrame       []byte
}

// IRStreamEncoder writes CanonicalStreamEvents in the client's requested SSE wire format.
type IRStreamEncoder interface {
	WriteEvent(ev CanonicalStreamEvent) error
	Close(upstreamErr error) error
}

// StreamTerminalVerifier enforces .agents/rules/protocol.md P2 (EOF is never a
// terminal event unless StreamEventTerminal was observed) and merges monotonic
// token usage per INV-03 / INV-04.
type StreamTerminalVerifier struct {
	sawTerminal     bool
	streamErr       error
	usage           pricing.Usage
	reasoningTokens *float64
	poisoned        map[string]bool
}

// NewStreamTerminalVerifier constructs a P2 stream lifecycle verifier.
func NewStreamTerminalVerifier() *StreamTerminalVerifier {
	return &StreamTerminalVerifier{
		poisoned: make(map[string]bool),
	}
}

// Observe records one CanonicalStreamEvent and monotonically updates metered usage.
func (v *StreamTerminalVerifier) Observe(ev CanonicalStreamEvent) {
	if ev.Usage != nil {
		v.mergeUsage(ev.Usage)
	}
	if ev.ReasoningTokens != nil && validCount(ev.ReasoningTokens) {
		if v.reasoningTokens == nil || *ev.ReasoningTokens >= *v.reasoningTokens {
			val := *ev.ReasoningTokens
			v.reasoningTokens = &val
		}
	}
	switch ev.Kind {
	case StreamEventTerminal:
		v.sawTerminal = true
	case StreamEventError:
		if ev.Err != nil && v.streamErr == nil {
			v.streamErr = ev.Err
		}
	}
}

// ReasoningTokens 返回流中观测到的单调最大思考 token 数（若存在）。
func (v *StreamTerminalVerifier) ReasoningTokens() *float64 {
	if v.reasoningTokens == nil {
		return nil
	}
	val := *v.reasoningTokens
	return &val
}

func (v *StreamTerminalVerifier) mergeUsage(next pricing.Usage) {
	for dim, val := range next {
		if v.poisoned[dim] {
			continue
		}
		if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 || val > maxExactTokens {
			v.poisoned[dim] = true
			if v.usage != nil {
				delete(v.usage, dim)
			}
			continue
		}
		if v.usage == nil {
			v.usage = pricing.Usage{}
		}
		if prev, exists := v.usage[dim]; !exists || val >= prev {
			v.usage[dim] = val
		}
	}
	// The Messages adapter reports cumulative snapshots. InvalidCacheWrite
	// is a status, not a counter. A reconciled snapshot may repair it.
	if _, invalid := v.usage[pricing.InvalidCacheWrite]; invalid {
		_, stillInvalid := next[pricing.InvalidCacheWrite]
		total, reported := next["cache_write_tokens"]
		if !stillInvalid && reported && total == v.usage["cache_write_tokens"] &&
			total == next[pricing.Write5m]+next[pricing.Write1h] &&
			next[pricing.Write5m] == v.usage[pricing.Write5m] && next[pricing.Write1h] == v.usage[pricing.Write1h] {
			delete(v.usage, pricing.InvalidCacheWrite)
		}
	}
	if len(v.usage) == 0 {
		v.usage = nil
	}
}

// Usage returns a snapshot of the accumulated monotonic pricing.Usage.
func (v *StreamTerminalVerifier) Usage() pricing.Usage {
	if len(v.usage) == 0 {
		return nil
	}
	cp := make(pricing.Usage, len(v.usage))
	for k, val := range v.usage {
		cp[k] = val
	}
	return cp
}

// Finish returns the final metered usage and verifies P2 terminal completion.
// If the stream ended without StreamEventTerminal and without an explicit error,
// Finish returns io.ErrUnexpectedEOF while preserving all usage observed so far.
func (v *StreamTerminalVerifier) Finish(upstreamErr error) (pricing.Usage, error) {
	u := v.Usage()
	if upstreamErr != nil {
		return u, upstreamErr
	}
	if v.streamErr != nil {
		return u, v.streamErr
	}
	if !v.sawTerminal {
		return u, io.ErrUnexpectedEOF
	}
	return u, nil
}

// readSSE 按空行边界分发完整 SSE 帧，确保截断尾帧绝不伪装成合法事件透出。
func readSSE(r io.Reader, maxFrame int, visit func(data, frame []byte) (done bool, err error)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxFrame)
	var data, frame bytes.Buffer
	for sc.Scan() {
		line := sc.Bytes()
		if frame.Len()+len(line)+1 > maxFrame {
			return errors.New("oversized SSE event")
		}
		frame.Write(line)
		frame.WriteByte('\n')
		if len(line) > 0 {
			appendSSEData(&data, line)
			continue
		}
		done, err := visit(data.Bytes(), frame.Bytes())
		if err != nil || done {
			return err
		}
		data.Reset()
		frame.Reset()
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// ReadEvents reads server-sent events outside the model protocols and gives the
// data of each complete one to visit, until that returns true. Unlike the model
// streams it takes a lone CR as the end of a line, too. Without a visit that
// returned true the error is io.ErrUnexpectedEOF or that of the reader.
func ReadEvents(r io.Reader, maxEvent int, visit func(data []byte) (done bool)) error {
	br := bufio.NewReader(r)
	if head, _ := br.Peek(3); string(head) == "\xef\xbb\xbf" {
		_, _ = br.Discard(3)
	}
	return readSSE(&lineFeeds{r: br}, maxEvent, func(data, _ []byte) (bool, error) { return visit(data), nil })
}

// lineFeeds turns CR and CRLF into LF. It never waits for the byte after a CR.
type lineFeeds struct {
	r       io.Reader
	afterCR bool
}

func (l *lineFeeds) Read(p []byte) (int, error) {
	for {
		n, err := l.r.Read(p)
		kept := 0
		for _, c := range p[:n] {
			skip := c == '\n' && l.afterCR
			l.afterCR = c == '\r'
			if skip {
				continue
			}
			if c == '\r' {
				c = '\n'
			}
			p[kept] = c
			kept++
		}
		if kept > 0 || err != nil || len(p) == 0 {
			return kept, err
		}
	}
}

func appendSSEData(data *bytes.Buffer, line []byte) {
	if field, ok := bytes.CutPrefix(line, []byte("data:")); ok {
		if data.Len() > 0 {
			data.WriteByte('\n')
		}
		data.Write(bytes.TrimPrefix(field, []byte(" ")))
	}
}
