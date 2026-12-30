package gateway

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"slices"
	"strings"
)

const probeToolName = "tollarch_probe_value"

type probeChallenge struct {
	api      modelAPI
	feature  string
	expected string
	body     map[string]any
}

func probeTurn(role string, content any) map[string]any {
	return map[string]any{"role": role, "content": content}
}

func (p *probeChallenge) setInput(content any) {
	if p.api == responsesAPI {
		p.body["input"] = []any{probeTurn("user", content)}
	} else {
		p.body["messages"] = []any{probeTurn("user", content)}
	}
}

// Models that think first spend output tokens before any visible text, so the
// limit leaves room for that. The answers themselves are a few words.
const probeOutputLimit = 1024

func newProbeChallenge(api modelAPI, feature, publicModel string) *probeChallenge {
	p := &probeChallenge{api: api, feature: feature, body: map[string]any{"model": publicModel}}
	limit := "max_tokens"
	if api == geminiAPI {
		p.body["generationConfig"] = map[string]any{"maxOutputTokens": probeOutputLimit}
	} else {
		if api == responsesAPI {
			limit = "max_output_tokens"
		}
		if api == chatAPI {
			limit = "max_completion_tokens"
		}
		p.body[limit] = probeOutputLimit
	}
	switch feature {
	case "tool_call":
		p.setInput("Call tollarch_probe_value with no arguments. Once it returns, reply with only its returned value.")
		schema := map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
		f := map[string]any{"name": probeToolName, "description": "Read the value assigned to this check.", "parameters": schema}
		switch api {
		case chatAPI:
			p.body["tools"] = []any{map[string]any{"type": "function", "function": f}}
			p.body["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": probeToolName}}
		case messagesAPI:
			p.body["tools"] = []any{map[string]any{"name": probeToolName, "description": f["description"], "input_schema": schema}}
			p.body["tool_choice"] = map[string]any{"type": "tool", "name": probeToolName}
		case responsesAPI:
			f["type"] = "function"
			p.body["tools"] = []any{f}
			p.body["tool_choice"] = map[string]any{"type": "function", "name": probeToolName}
		}
	case "vision":
		var encoded string
		encoded, p.expected = probeImage()
		prompt := "Name the three colored stripes in the image from left to right. Use only red, green, blue, yellow, magenta or cyan, with spaces between the three color names."
		dataURL := "data:image/png;base64," + encoded
		var promptType string
		var attachment map[string]any
		switch api {
		case chatAPI:
			promptType = "text"
			attachment = map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL}}
		case messagesAPI:
			promptType = "text"
			attachment = map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": encoded}}
		case responsesAPI:
			promptType = "input_text"
			attachment = map[string]any{"type": "input_image", "image_url": dataURL}
		}
		p.setInput([]any{map[string]any{"type": promptType, "text": prompt}, attachment})
	case "structured_output":
		p.setInput("Return the object required by the response schema, using the permitted code.")
		p.expected = newID()
		schema := map[string]any{"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string", "enum": []string{p.expected}}}, "required": []string{"code"}, "additionalProperties": false}
		format := map[string]any{"name": "probe_result", "strict": true, "schema": schema}
		switch api {
		case chatAPI:
			p.body["response_format"] = map[string]any{"type": "json_schema", "json_schema": format}
		case messagesAPI:
			p.body["output_config"] = map[string]any{"format": map[string]any{"type": "json_schema", "schema": schema}}
		case responsesAPI:
			format["type"] = "json_schema"
			p.body["text"] = map[string]any{"format": format}
		}
	case "reasoning":
		p.setInput("How many ways can two fair dice sum to eight? Give only the number.")
		switch api {
		case chatAPI:
			p.body["reasoning_effort"] = "low"
		case messagesAPI:
			p.body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": 1024}
			p.body[limit] = 1280
		case responsesAPI:
			p.body["reasoning"] = map[string]any{"effort": "low"}
		}
	case "video":
		var encoded string
		encoded, p.expected = probeVideo()
		prompt := "The clip shows three colors, one after another. Name them in this order. Use only red, green, blue, yellow, magenta or cyan, with spaces between the three color names."
		switch api {
		case chatAPI:
			p.setInput([]any{
				map[string]any{"type": "text", "text": prompt},
				map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + encoded}},
			})
		case messagesAPI:
			p.setInput([]any{
				map[string]any{"type": "text", "text": prompt},
				map[string]any{"type": "video", "source": map[string]any{"type": "base64", "media_type": "video/mp4", "data": encoded}},
			})
		case geminiAPI:
			delete(p.body, "model")
			p.body["contents"] = []any{map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{"text": prompt},
					map[string]any{"inlineData": map[string]any{"mimeType": "video/mp4", "data": encoded}},
				},
			}}
		}
	case "streaming", "disconnect":
		p.setInput("List the days of the week in order, separated by spaces.")
		p.body["stream"] = true
	}
	return p
}

type probeColor struct {
	name string
	rgb  color.RGBA
}

var probeColors = []probeColor{
	{"red", color.RGBA{255, 0, 0, 255}}, {"green", color.RGBA{0, 255, 0, 255}}, {"blue", color.RGBA{0, 0, 255, 255}},
	{"yellow", color.RGBA{255, 255, 0, 255}}, {"magenta", color.RGBA{255, 0, 255, 255}}, {"cyan", color.RGBA{0, 255, 255, 255}},
}

// Every file shows three colors one after another, two seconds each: suppliers
// that look at one frame a second see all of them. The name gives the order and
// is never sent. Tollarch cannot encode video, so the files were made once, each
// with this command and the colors as hexadecimal numbers:
//
//	src() { echo "color=0x${1}:s=320x240:r=5:d=2"; }
//	ffmpeg -f lavfi -i "$(src 00ffff)" -f lavfi -i "$(src ff0000)" -f lavfi -i "$(src ffff00)" \
//	  -filter_complex "[0][1][2]concat=n=3,format=yuv420p" -c:v libx264 -preset veryslow -g 10 \
//	  -bsf:v filter_units=remove_types=6 -fflags +bitexact -movflags +faststart cyan-red-yellow.mp4
//
//go:embed probe_clips/*.mp4
var probeClips embed.FS

// probeVideo picks one of the clips, so that an answer cannot be prepared.
func probeVideo() (encoded, colors string) {
	files, _ := probeClips.ReadDir("probe_clips")
	var choice [1]byte
	rand.Read(choice[:])
	name := files[int(choice[0])%len(files)].Name()
	clip, _ := probeClips.ReadFile("probe_clips/" + name)
	return base64.StdEncoding.EncodeToString(clip), strings.ReplaceAll(strings.TrimSuffix(name, ".mp4"), "-", " ")
}

// No part of the prompt or filename discloses the order of the stripes.
func probeImage() (string, string) {
	colors := slices.Clone(probeColors)
	var choices [3]byte
	rand.Read(choices[:])
	img := image.NewRGBA(image.Rect(0, 0, 144, 48))
	var names []string
	for i, b := range choices {
		j := int(b) % len(colors)
		stripe := colors[j]
		colors = append(colors[:j], colors[j+1:]...)
		draw.Draw(img, image.Rect(i*48, 0, (i+1)*48, 48), image.NewUniform(stripe.rgb), image.Point{}, draw.Src)
		names = append(names, stripe.name)
	}
	var out bytes.Buffer
	_ = png.Encode(&out, img)
	return base64.StdEncoding.EncodeToString(out.Bytes()), strings.Join(names, " ")
}

type probeResponse struct {
	Choices []struct {
		Message struct {
			Content          string
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string
			ToolCalls        []struct {
				ID, Type string
				Function struct{ Name, Arguments string }
			} `json:"tool_calls"`
		}
	}
	Content    []probeResponseBlock
	Candidates []struct {
		Content struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"content"`
	} `json:"candidates"`
	Output []struct {
		Type, Role, Name, Arguments string
		CallID                      string `json:"call_id"`
		Content, Summary            []probeResponseBlock
	}
	Usage struct {
		Chat struct {
			Reasoning float64 `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		Responses struct {
			Reasoning float64 `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	}
}
type probeResponseBlock struct {
	Type, ID, Name, Text, Thinking, Data string
	Input                                map[string]any
}

func (r *probeResponse) answer(api modelAPI) string {
	var out strings.Builder
	switch api {
	case chatAPI:
		if len(r.Choices) > 0 {
			out.WriteString(r.Choices[0].Message.Content)
		}
	case geminiAPI:
		if len(r.Candidates) > 0 {
			for _, part := range r.Candidates[0].Content.Parts {
				out.WriteString(part.Text)
			}
		}
	case messagesAPI:
		for _, b := range r.Content {
			if b.Type == "text" {
				out.WriteString(b.Text)
			}
		}
	case responsesAPI:
		for _, item := range r.Output {
			if item.Type == "message" && item.Role == "assistant" {
				for _, b := range item.Content {
					if b.Type == "output_text" {
						out.WriteString(b.Text)
					}
				}
			}
		}
	}
	return strings.TrimSpace(out.String())
}
func (r *probeResponse) hasReasoning(api modelAPI) bool {
	switch api {
	case chatAPI:
		if r.Usage.Chat.Reasoning > 0 {
			return true
		}
		if len(r.Choices) > 0 {
			m := r.Choices[0].Message
			return strings.TrimSpace(m.ReasoningContent) != "" || strings.TrimSpace(m.Reasoning) != ""
		}
	case messagesAPI:
		for _, b := range r.Content {
			if b.Type == "thinking" && strings.TrimSpace(b.Thinking) != "" || b.Type == "redacted_thinking" && b.Data != "" {
				return true
			}
		}
	case responsesAPI:
		if r.Usage.Responses.Reasoning > 0 {
			return true
		}
		for _, item := range r.Output {
			if item.Type == "reasoning" {
				for _, b := range item.Summary {
					if b.Type == "summary_text" && strings.TrimSpace(b.Text) != "" {
						return true
					}
				}
			}
		}
	}
	return false
}

func (r *probeResponse) requestsTool(api modelAPI) bool {
	switch api {
	case chatAPI:
		for _, item := range r.Choices {
			if len(item.Message.ToolCalls) > 0 {
				return true
			}
		}
	case messagesAPI:
		for _, block := range r.Content {
			if block.Type == "tool_use" || block.Type == "server_tool_use" {
				return true
			}
		}
	case responsesAPI:
		for _, item := range r.Output {
			if item.Type != "message" && item.Type != "reasoning" {
				return true
			}
		}
	}
	return false
}

func emptyProbeArgs(raw string) bool {
	var args map[string]any
	return json.Unmarshal([]byte(raw), &args) == nil && args != nil && len(args) == 0
}

// Build the second turn only for exactly one matching, local no-argument call.
// Include the original assistant history (e.g. a signature required on native
// Messages); never execute a name or arguments supplied by the provider.
func (p *probeChallenge) continueTool(r *probeResponse, raw []byte) bool {
	var history struct {
		Choices         []struct{ Message map[string]any }
		Content, Output []any
	}
	if json.Unmarshal(raw, &history) != nil {
		return false
	}
	var id string
	p.expected = newID()
	switch p.api {
	case chatAPI:
		if len(r.Choices) != 1 || len(r.Choices[0].Message.ToolCalls) != 1 {
			return false
		}
		call := r.Choices[0].Message.ToolCalls[0]
		if call.Type != "function" || call.Function.Name != probeToolName || !emptyProbeArgs(call.Function.Arguments) || call.ID == "" {
			return false
		}
		h := p.body["messages"].([]any)
		p.body["messages"] = append(h, history.Choices[0].Message, map[string]any{"role": "tool", "tool_call_id": call.ID, "content": p.expected})
	case messagesAPI:
		for _, b := range r.Content {
			if b.Type != "tool_use" && b.Type != "text" && b.Type != "thinking" && b.Type != "redacted_thinking" {
				return false
			}
			if b.Type == "tool_use" {
				if id != "" || b.Name != probeToolName || b.Input == nil || len(b.Input) != 0 || b.ID == "" {
					return false
				}
				id = b.ID
			}
		}
		if id == "" {
			return false
		}
		h := p.body["messages"].([]any)
		p.body["messages"] = append(h, probeTurn("assistant", history.Content), probeTurn("user", []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": p.expected}}))
	case responsesAPI:
		for _, b := range r.Output {
			if b.Type != "function_call" && b.Type != "message" && b.Type != "reasoning" {
				return false
			}
			if b.Type == "function_call" {
				if id != "" || b.Name != probeToolName || !emptyProbeArgs(b.Arguments) || b.CallID == "" {
					return false
				}
				id = b.CallID
			}
		}
		if id == "" {
			return false
		}
		h := p.body["input"].([]any)
		h = append(h, history.Output...)
		p.body["input"] = append(h, map[string]any{"type": "function_call_output", "call_id": id, "output": p.expected})
	}
	delete(p.body, "tool_choice")
	return true
}
