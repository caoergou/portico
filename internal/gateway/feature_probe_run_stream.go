package gateway

import (
	"bytes"
	"encoding/json"
	"strings"
)

// A text check accepts public wire events in protocol order. A successful HTTP
// stream or an isolated terminal marker does not identify an emitted text part.
type probeStreamState struct {
	delta, terminal, sawFinish, invalid    bool
	started                                bool
	truncated                              bool // stopped at the output limit, which says nothing about the stream format
	activeBlock                            bool
	blockType                              string
	nextBlock                              int
	responseID, messageID                  string
	outputIndex, partIndex                 int
	partOpen, textDone, partDone, itemDone bool
	text                                   strings.Builder
}

type probeSSEItem struct {
	ID, Type, Role, Status, Text string
	Content                      []probeResponseBlock
}

type probeSSEEvent struct {
	Type    string
	Choices []struct {
		Index        int
		Delta        struct{ Role, Content string }
		FinishReason string `json:"finish_reason"`
	}
	Message, Item, Part probeSSEItem
	Response            struct {
		ID, Status        string
		Output            []probeSSEItem
		IncompleteDetails struct{ Reason string } `json:"incomplete_details"`
	}
	Index        *int
	ContentBlock probeSSEItem `json:"content_block"`
	Delta        json.RawMessage
	Text         string
	ItemID       string `json:"item_id"`
	OutputIndex  *int   `json:"output_index"`
	ContentIndex *int   `json:"content_index"`
}

func (s *probeStreamState) observeFrame(api modelAPI, frame []byte) {
	var data []byte
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(v, []byte(" "))...)
		}
	}
	if len(data) == 0 {
		return
	}
	if api == chatAPI && bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		s.terminal = s.sawFinish
		// An empty stream is reported as no_text_delta, with no positive evidence.
		s.invalid = s.delta && !s.sawFinish
		return
	}
	var event probeSSEEvent
	if json.Unmarshal(data, &event) != nil {
		s.invalid = true
		return
	}
	switch api {
	case chatAPI:
		s.invalid = !s.chat(event)
	case messagesAPI:
		s.invalid = !s.messages(event)
	case responsesAPI:
		s.invalid = !s.responses(event)
	}
}

func (s *probeStreamState) chat(e probeSSEEvent) bool {
	// A usage-only chunk can follow the final choice.
	if len(e.Choices) == 0 {
		return true
	}
	if len(e.Choices) != 1 || s.sawFinish {
		return false
	}
	c := e.Choices[0]
	if c.Index != 0 || (c.Delta.Role != "" && c.Delta.Role != "assistant") {
		return false
	}
	if strings.TrimSpace(c.Delta.Content) != "" {
		s.delta = true
	}
	if c.FinishReason != "" {
		if c.FinishReason != "stop" {
			s.truncated = c.FinishReason == "length"
			return false
		}
		s.sawFinish = true
	}
	return true
}

func (s *probeStreamState) messages(e probeSSEEvent) bool {
	var d struct {
		Type, Text string
		StopReason string `json:"stop_reason"`
	}
	switch e.Type {
	case "ping":
		return true
	case "message_start":
		if s.started || e.Message.ID == "" || e.Message.Role != "assistant" || e.Message.Type != "message" {
			return false
		}
		s.started = true
	case "content_block_start":
		if !s.started || s.sawFinish || s.activeBlock || e.Index == nil || *e.Index != s.nextBlock || e.ContentBlock.Type == "" {
			return false
		}
		s.blockType = e.ContentBlock.Type
		s.activeBlock = true
	case "content_block_delta":
		if !s.activeBlock || e.Index == nil || *e.Index != s.nextBlock || json.Unmarshal(e.Delta, &d) != nil {
			return false
		}
		if d.Type == "text_delta" {
			if s.blockType != "text" {
				return false
			}
			if strings.TrimSpace(d.Text) != "" {
				s.delta = true
			}
		} else if s.blockType == "text" {
			return false
		}
	case "content_block_stop":
		if !s.activeBlock || e.Index == nil || *e.Index != s.nextBlock {
			return false
		}
		s.activeBlock = false
		s.nextBlock++
	case "message_delta":
		if !s.started || s.activeBlock || s.sawFinish || json.Unmarshal(e.Delta, &d) != nil {
			return false
		}
		if d.StopReason != "end_turn" && d.StopReason != "stop_sequence" {
			s.truncated = d.StopReason == "max_tokens"
			return false
		}
		s.sawFinish = true
	case "message_stop":
		if !s.sawFinish {
			return false
		}
		s.terminal = true
	case "error":
		return false
	}
	return true
}

func sameProbeIndex(value *int, want int) bool { return value != nil && *value == want }

func (s *probeStreamState) partEvent(e probeSSEEvent) bool {
	return s.messageID != "" && e.ItemID == s.messageID && sameProbeIndex(e.OutputIndex, s.outputIndex) && sameProbeIndex(e.ContentIndex, s.partIndex)
}

func (s *probeStreamState) matchesFinalItem(item probeSSEItem) bool {
	if item.ID != s.messageID || item.Type != "message" || item.Role != "assistant" || item.Status != "completed" || len(item.Content) <= s.partIndex {
		return false
	}
	part := item.Content[s.partIndex]
	return part.Type == "output_text" && part.Text == s.text.String()
}

func (s *probeStreamState) responses(e probeSSEEvent) bool {
	switch e.Type {
	case "response.created":
		if s.started || e.Response.ID == "" || e.Response.Status != "in_progress" {
			return false
		}
		s.started = true
		s.responseID = e.Response.ID
	case "response.output_item.added":
		if !s.started || e.OutputIndex == nil || *e.OutputIndex < 0 {
			return false
		}
		if e.Item.Type != "message" {
			return true
		}
		if s.messageID != "" || e.Item.ID == "" || e.Item.Role != "assistant" {
			return false
		}
		s.messageID = e.Item.ID
		s.outputIndex = *e.OutputIndex
	case "response.content_part.added":
		if e.Part.Type != "output_text" {
			return true
		}
		if s.messageID == "" || e.ItemID != s.messageID || !sameProbeIndex(e.OutputIndex, s.outputIndex) || e.ContentIndex == nil || *e.ContentIndex < 0 || s.partOpen || s.partDone {
			return false
		}
		s.partIndex = *e.ContentIndex
		s.partOpen = true
	case "response.output_text.delta":
		var delta string
		if !s.partOpen || s.textDone || !s.partEvent(e) || json.Unmarshal(e.Delta, &delta) != nil {
			return false
		}
		s.text.WriteString(delta)
		if strings.TrimSpace(delta) != "" {
			s.delta = true
		}
	case "response.output_text.done":
		if !s.partOpen || s.textDone || !s.partEvent(e) || e.Text != s.text.String() {
			return false
		}
		s.textDone = true
	case "response.content_part.done":
		if e.Part.Type != "output_text" {
			return true
		}
		if !s.textDone || !s.partOpen || !s.partEvent(e) || e.Part.Text != s.text.String() {
			return false
		}
		s.partOpen = false
		s.partDone = true
	case "response.output_item.done":
		if e.Item.Type != "message" || e.Item.Status == "incomplete" {
			return true // response.incomplete follows with the reason
		}
		if !s.partDone || s.itemDone || !sameProbeIndex(e.OutputIndex, s.outputIndex) || !s.matchesFinalItem(e.Item) {
			return false
		}
		s.itemDone = true
		s.sawFinish = true
	case "response.completed":
		if !s.sawFinish || e.Response.Status != "completed" || e.Response.ID != s.responseID || len(e.Response.Output) <= s.outputIndex || !s.matchesFinalItem(e.Response.Output[s.outputIndex]) {
			return false
		}
		s.terminal = true
	case "response.incomplete":
		s.truncated = e.Response.IncompleteDetails.Reason == "max_output_tokens"
		return false
	case "error", "response.failed", "response.cancelled":
		return false
	}
	return true
}
