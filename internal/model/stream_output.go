package model

import (
	"bytes"
	"encoding/json"
	"math"
	"unicode/utf8"
)

// EstimateTextTokens applies the same heuristic to request and response text.
func EstimateTextTokens(text string) int {
	var n textTokenCount
	n.add(text)
	return n.tokens()
}

type textTokenCount struct {
	ascii, wide int64
}

func (n *textTokenCount) add(text string) {
	for _, r := range text {
		if r < utf8.RuneSelf {
			n.ascii++
		} else {
			n.wide++
		}
	}
	n.ascii = min(n.ascii, 4*maxExactTokens)
	n.wide = min(n.wide, maxExactTokens)
}

func (n textTokenCount) tokens() int {
	// Round once for the entire output, independently of SSE chunking.
	return int(min((n.ascii+3)/4+n.wide, maxExactTokens, int64(math.MaxInt)))
}

// StreamOutputCounter observes a single attempt's client-facing SSE bytes,
// after translation, projection and any other output transformations. It keeps
// only counts across events. A split frame needs a bounded, private copy until
// its blank line arrives.
type StreamOutputCounter struct {
	protocol     Protocol
	count        textTokenCount
	partial      []byte
	unmeasurable bool
}

// NewStreamOutputCounter selects the protocol seen by the caller.
func NewStreamOutputCounter(protocol string) *StreamOutputCounter {
	return &StreamOutputCounter{protocol: NormalizeProtocol(protocol)}
}

// Tokens returns zero if no measurable output was delivered. A stream that
// includes media cannot be priced from just its text.
func (c *StreamOutputCounter) Tokens() int {
	if c.unmeasurable {
		return 0
	}
	return c.count.tokens()
}

// Feed consumes only the successful prefix of a downstream Write. An incomplete
// final event never contributes, even if its data line contains valid JSON.
func (c *StreamOutputCounter) Feed(p []byte) {
	limit := maxProjectedBodyBytes
	if c.protocol == ProtocolMessages {
		limit = maxMessagesSSEFrameBytes
	}
	for len(p) > 0 && !c.unmeasurable {
		if len(c.partial) == 0 {
			if end := findSSEFrameEnd(p[:min(len(p), limit)]); end > 0 {
				c.observe(p[:end])
				p = p[end:]
				continue
			}
		}
		// Resume at the next newline, without rescanning a large partial
		// frame for every short write.
		n := bytes.IndexByte(p, '\n') + 1
		if n == 0 {
			n = len(p)
		}
		if n > limit-len(c.partial) {
			c.unmeasurable = true
			c.partial = nil
			return
		}
		c.partial = append(c.partial, p[:n]...)
		p = p[n:]
		if bytes.HasSuffix(c.partial, []byte("\n\n")) || bytes.HasSuffix(c.partial, []byte("\n\r\n")) {
			c.observe(c.partial)
			c.partial = nil
		}
	}
}

func (c *StreamOutputCounter) observe(frame []byte) {
	var data bytes.Buffer
	var event string
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		line = bytes.TrimSuffix(line, []byte("\r"))
		if field, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			event = string(bytes.TrimSpace(field))
			if event == "error" {
				return
			}
		}
		appendSSEData(&data, line)
	}
	payload := bytes.TrimSpace(data.Bytes())
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return
	}
	switch c.protocol {
	case ProtocolChat:
		c.chat(payload)
	case ProtocolMessages:
		c.messages(event, payload)
	case ProtocolResponses:
		c.responses(event, payload)
	case ProtocolGemini:
		c.gemini(payload)
	}
}

func (c *StreamOutputCounter) chat(data []byte) {
	var chunk struct {
		Type    string          `json:"type"`
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Delta struct {
				Content   string     `json:"content"`
				Refusal   string     `json:"refusal"`
				Reasoning string     `json:"reasoning_content"`
				Audio     *struct{}  `json:"audio"`
				Images    []struct{} `json:"images"`
				ToolCalls []struct {
					Function struct {
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	err := json.Unmarshal(data, &chunk)
	if hasJSONError(chunk.Error) || chunk.Type == "error" {
		return
	}
	if err != nil {
		// Native passthrough can carry structured content (e.g. images)
		// where the text decoder expects a string.
		c.unmeasurable = json.Valid(data)
		return
	}
	for _, choice := range chunk.Choices {
		d := choice.Delta
		if d.Audio != nil || len(d.Images) > 0 {
			c.unmeasurable = true
			return
		}
		c.count.add(d.Content)
		c.count.add(d.Refusal)
		c.count.add(d.Reasoning)
		for _, tool := range d.ToolCalls {
			c.count.add(tool.Function.Arguments)
		}
	}
}

func (c *StreamOutputCounter) messages(event string, data []byte) {
	var ev anthropicSSEEvent
	if json.Unmarshal(data, &ev) != nil || ev.Error != nil || event != "" && event != ev.Type {
		return
	}
	switch ev.Type {
	case "content_block_start":
		switch ev.Block.Type {
		case "text":
			c.count.add(ev.Block.Text)
		case "thinking":
			c.count.add(ev.Block.Thinking)
		case "image", "audio", "video", "document":
			c.unmeasurable = true
		}
	case "content_block_delta":
		switch ev.Delta.Type {
		case "text_delta":
			c.count.add(ev.Delta.Text)
		case "thinking_delta":
			c.count.add(ev.Delta.Thinking)
		case "input_json_delta":
			c.count.add(ev.Delta.PartialJSON)
		}
	}
}

func (c *StreamOutputCounter) responses(event string, data []byte) {
	var ev struct {
		Type  string          `json:"type"`
		Error json.RawMessage `json:"error"`
		Delta string          `json:"delta"`
		Item  struct {
			Type      string `json:"type"`
			Arguments string `json:"arguments"`
			Input     string `json:"input"`
		} `json:"item"`
	}
	if json.Unmarshal(data, &ev) != nil || hasJSONError(ev.Error) || event != "" && event != ev.Type {
		return
	}
	// .done and response.completed can repeat the entire output.
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta", "response.reasoning_summary_text.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		c.count.add(ev.Delta)
	case "response.output_item.added":
		switch ev.Item.Type {
		case "function_call":
			c.count.add(ev.Item.Arguments)
		case "custom_tool_call":
			c.count.add(ev.Item.Input)
		case "image_generation_call":
			c.unmeasurable = true
		}
	case "response.output_audio.delta", "response.audio.delta", "response.image_generation_call.partial_image":
		c.unmeasurable = true
	}
}

func (c *StreamOutputCounter) gemini(data []byte) {
	var reply struct {
		Error          json.RawMessage `json:"error"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text          string              `json:"text"`
					FunctionCall  *geminiFunctionCall `json:"functionCall"`
					InlineData    *struct{}           `json:"inlineData"`
					InlineDataAlt *struct{}           `json:"inline_data"`
					FileData      *struct{}           `json:"fileData"`
					FileDataAlt   *struct{}           `json:"file_data"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}
	if json.Unmarshal(data, &reply) != nil || hasJSONError(reply.Error) || reply.PromptFeedback.BlockReason != "" {
		return
	}
	// Gemini may send the last new content alongside finishReason.
	for _, candidate := range reply.Candidates {
		for _, part := range candidate.Content.Parts {
			if part.InlineData != nil || part.InlineDataAlt != nil || part.FileData != nil || part.FileDataAlt != nil {
				c.unmeasurable = true
				return
			}
			c.count.add(part.Text)
			if call := part.FunctionCall; call != nil && !bytes.Equal(call.Args, []byte("null")) {
				c.count.add(string(call.Args))
			}
		}
	}
}
