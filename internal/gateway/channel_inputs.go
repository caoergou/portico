package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/model"
)

var errImageInputDisabled = errors.New("image input is disabled")

var errChannelInput = model.ErrIRChannelInput

// inputKinds are the values of an input policy. Every route accepts text.
var inputKinds = []string{"text", "image", "video"}

// newModelInputs is the policy of a model that is added: text, and each other
// kind that the provider's model list or the catalog names. Without that
// information there is no policy, and every input is passed on.
func newModelInputs(listed []string) []string {
	var policy []string
	for _, kind := range inputKinds {
		if slices.Contains(listed, kind) {
			policy = append(policy, kind)
		}
	}
	if policy != nil && policy[0] != "text" {
		policy = append([]string{"text"}, policy...)
	}
	return policy
}

// switchInputs turns single kinds on or off and keeps the others. A route
// without a policy already accepts every kind; turning one off names the rest.
func switchInputs(policy []string, on map[string]bool) ([]string, error) {
	for kind, wanted := range on {
		if kind == "text" || !slices.Contains(inputKinds, kind) {
			return nil, badRequestHint("inputs can turn image and video on or off.")
		}
		if policy == nil && wanted {
			continue
		}
		if policy == nil {
			policy = inputKinds
		}
		policy = slices.DeleteFunc(slices.Clone(inputKinds), func(k string) bool {
			if k == kind {
				return !wanted
			}
			return !slices.Contains(policy, k)
		})
	}
	return policy, nil
}

// inputRefusal is the answer to an input that no route of the model accepts,
// and the fixed text for the record. It repeats nothing from the request. The
// codes of a clip also name the cause in the records and the member's reason.
func inputRefusal(err error) (status int, code string, recorded error) {
	switch {
	case errors.Is(err, model.ErrIRVideoInputDisabled):
		return http.StatusBadRequest, "video_input_disabled", model.ErrIRVideoInputDisabled
	case errors.Is(err, model.ErrIRVideoAddress):
		return http.StatusBadRequest, "video_link_unsupported", model.ErrIRVideoAddress
	case errors.Is(err, model.ErrIRVideoType):
		return http.StatusBadRequest, "video_type_unsupported", model.ErrIRVideoType
	case errors.Is(err, model.ErrIRVideoTooLarge):
		return http.StatusRequestEntityTooLarge, "video_too_large", model.ErrIRVideoTooLarge
	case errors.Is(err, errImageInputDisabled):
		return http.StatusBadRequest, "image_input_disabled", errChannelInput
	}
	return http.StatusBadRequest, "unsupported_model_input", errChannelInput
}

// tellingRefusal keeps the first reason. Only a route that takes no video gives
// way: what another one says about the clip is what the caller can change.
func tellingRefusal(first, next error) error {
	if first == nil || errors.Is(first, model.ErrIRVideoInputDisabled) {
		return next
	}
	return first
}

// Only message content specifies an input modality. Tool definitions, function
// arguments, metadata and literal text may themselves contain image-like JSON.
func (c candidate) checkInputs(body map[string]any) error {
	policy := c.inputModalities
	if err := model.CheckBodyClips(body, policy); err != nil {
		return err
	}
	if c.revision == 0 && policy == nil {
		return nil
	}
	if err := checkContentInputs(body["system"], policy); err != nil {
		return err
	}
	messages, _ := body["messages"].([]any)
	for _, raw := range messages {
		message, _ := raw.(map[string]any)
		if audio, ok := message["audio"].(map[string]any); ok && audio["id"] != nil {
			return fmt.Errorf("%w: supply audio inline; shared audio references are unsupported", errChannelInput)
		}
		if err := checkContentInputs(message["content"], policy); err != nil {
			return err
		}
	}
	return nil
}

func checkContentInputs(content any, policy []string) error {
	switch value := content.(type) {
	case string, nil:
		return nil
	case []any:
		for _, item := range value {
			if err := checkContentInputs(item, policy); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		if model.IsClip(value) {
			return nil // CheckBodyClips has checked it
		}
		// Inspect content attachments, not arbitrary metadata or tool arguments.
		for _, field := range []string{"source", "file", "image_url"} {
			attachment, _ := value[field].(map[string]any)
			if attachment["file_id"] != nil || (field == "source" && attachment["type"] == "file") {
				return fmt.Errorf("%w: supply attachments inline or by URL; shared file IDs are unsupported", errChannelInput)
			}
		}
		if value["file_id"] != nil {
			return fmt.Errorf("%w: shared file IDs are unsupported", errChannelInput)
		}
		switch value["type"] {
		case "text", "refusal", "thinking", "redacted_thinking", "tool_use", "server_tool_use", "tool_reference":
			return nil
		case "image", "image_url", "input_image":
			if policy == nil || slices.Contains(policy, "image") {
				return nil
			}
			return fmt.Errorf("%w: %w", errChannelInput, errImageInputDisabled)
		case "document":
			if src, ok := value["source"].(map[string]any); ok && src["type"] == "content" {
				if err := checkContentInputs(src["content"], policy); err != nil {
					return err
				}
			}
		case "tool_result":
			return checkContentInputs(value["content"], policy)
		}
	}
	if policy == nil {
		return nil
	}
	return fmt.Errorf("%w: content block is outside the channel's declared input modalities", errChannelInput)
}
