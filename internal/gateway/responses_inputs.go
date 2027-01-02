package gateway

import (
	"fmt"
	"slices"

	"github.com/caoergou/tollarch/internal/model"
)

// Managed members share a channel credential, so a caller must supply its
// history inline. A provider-side object ID alone has no member ownership here.
func (c candidate) checkResponsesInputs(body map[string]any) error {
	if err := model.CheckBodyClips(body, c.inputModalities); err != nil {
		return err
	}
	for _, key := range []string{"previous_response_id", "conversation", "prompt"} {
		if body[key] != nil {
			return fmt.Errorf("%w: %s requires provider-side state; send the input inline", errChannelInput, key)
		}
	}
	for _, key := range []string{"store", "background"} {
		if value, present := body[key]; present && value != false {
			return fmt.Errorf("%w: Responses requires %s=false", errChannelInput, key)
		}
	}
	// Reject unknown top-level options instead of silently enabling new classes
	// of shared resources on an upstream that evolves independently.
	for key := range body {
		switch key {
		case "model", "input", "instructions", "reasoning", "text", "temperature", "top_p", "max_output_tokens",
			"tools", "tool_choice", "parallel_tool_calls", "max_tool_calls", "include", "stream", "stream_options",
			"store", "background", "previous_response_id", "conversation", "prompt", "metadata", "client_metadata",
			"service_tier", "truncation", "top_logprobs", "prompt_cache_key", "prompt_cache_retention", "safety_identifier",
			"user", "context_management":
		default:
			return fmt.Errorf("%w: unsupported Responses request option", errChannelInput)
		}
	}
	if err := checkResponseTools(body["tools"]); err != nil {
		return err
	}
	if choice, ok := body["tool_choice"].(map[string]any); ok {
		if choice["type"] == "allowed_tools" {
			if err := checkResponseTools(choice["tools"]); err != nil {
				return err
			}
		} else if err := checkResponseTools([]any{choice}); err != nil {
			return err
		}
	}
	switch items := body["input"].(type) {
	case string:
		return nil
	case []any:
		images := c.inputModalities == nil || slices.Contains(c.inputModalities, "image")
		for _, item := range items {
			if err := checkResponseItem(item, images); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("%w: Responses requires an inline string or list of input items", errChannelInput)
	}
}

func checkResponseTools(raw any) error {
	if raw == nil {
		return nil
	}
	tools, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("%w: invalid Responses tools", errChannelInput)
	}
	for _, entry := range tools {
		t, _ := entry.(map[string]any)
		switch t["type"] {
		case "function", "custom", "local_shell", "web_search", "web_search_preview":
		case "namespace":
			if err := checkResponseTools(t["tools"]); err != nil {
				return err
			}
		case "tool_search":
			if t["execution"] != "client" {
				return fmt.Errorf("%w: only client-executed tool_search is supported", errChannelInput)
			}
		default:
			return fmt.Errorf("%w: unsupported Responses tool for a shared channel", errChannelInput)
		}
	}
	return nil
}

func checkResponseItem(raw any, images bool) error {
	item, _ := raw.(map[string]any)
	switch item["type"] {
	case nil, "message":
		if item["role"] != nil && item["content"] != nil {
			return checkResponseContent(item["content"], images)
		}
	case "function_call", "custom_tool_call":
		// An inline call's ID links local history and its tool result.
		if item["call_id"] != nil && item["name"] != nil && (item["arguments"] != nil || item["input"] != nil) {
			return nil
		}
	case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
		if item["call_id"] != nil || item["id"] != nil {
			return checkResponseContent(item["output"], images)
		}
	case "reasoning", "compaction":
		if item["encrypted_content"] != nil || item["summary"] != nil || item["content"] != nil {
			return nil
		}
	case "tool_search_call", "local_shell_call", "web_search_call":
		if item["arguments"] != nil || item["action"] != nil {
			return nil
		}
	case "tool_search_output":
		if item["call_id"] != nil && item["tools"] != nil {
			return checkResponseTools(item["tools"])
		}
	}
	return fmt.Errorf("%w: unsupported or non-inline Responses input item", errChannelInput)
}

func checkResponseContent(raw any, images bool) error {
	switch content := raw.(type) {
	case string:
		return nil
	case []any:
		for _, entry := range content {
			if err := checkResponseContent(entry, images); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		switch content["type"] {
		case "input_text", "output_text", "refusal":
			return nil
		case "input_image":
			if content["file_id"] != nil || content["image_url"] == nil {
				return fmt.Errorf("%w: supply the image inline or by URL; shared file IDs are unsupported", errChannelInput)
			}
			if !images {
				return fmt.Errorf("%w: image input is disabled", errChannelInput)
			}
			return nil
		}
	}
	return fmt.Errorf("%w: unsupported Responses content block", errChannelInput)
}
