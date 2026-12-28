package gateway

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestResponsesInputsKeepSharedProviderResourcesIsolated(t *testing.T) {
	text := candidate{inputModalities: []string{"text"}}
	for _, test := range []struct {
		body    string
		wantErr bool
	}{
		{`{"input":"hello","store":false,"include":["reasoning.encrypted_content"],"reasoning":{"effort":"low"}}`, false},
		{`{"input":[{"type":"reasoning","id":"rs1","encrypted_content":"sealed"},{"role":"user","content":[{"type":"input_text","text":"look up the file_id field"}]},{"type":"function_call","id":"call1","call_id":"c","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":[{"type":"input_text","text":"42"}]}],"tools":[{"type":"namespace","name":"functions","tools":[{"type":"function","name":"lookup","parameters":{"properties":{"file_id":{"type":"string"}}}}]}]}`, false},
		{`{"input":[{"type":"item_reference","id":"item_owned_by_someone_else"}]}`, true},
		{`{"input":"hello","store":true}`, true},
		{`{"input":"hello","background":true}`, true},
		{`{"input":"hello","previous_response_id":"resp_other"}`, true},
		{`{"input":"hello","conversation":{"id":"conv_other"}}`, true},
		{`{"input":"hello","prompt":{"id":"pmpt_other"}}`, true},
		{`{"input":"hello","tools":[{"type":"file_search","vector_store_ids":["vs_other"]}]}`, true},
		{`{"input":"hello","tools":[{"type":"namespace","tools":[{"type":"mcp","connector_id":"connector_drive"}]}]}`, true},
		{`{"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":"https://example.invalid/img"}]}]}`, true},
		{`{"input":[{"role":"user","content":[{"type":"input_file","file_id":"f_other"}]}]}`, true},
		{`{"input":[{"role":"user","content":[{"type":"input_audio","input_audio":{}}]}]}`, true},
		{`{"input":[{"type":"reasoning","id":"rs_other"}]}`, true},
		{`{"input":[{"role":"user","content":[{"type":"new_modality"}]}]}`, true},
		{`{"input":"hello","new_shared_resource":"something"}`, true},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(test.body), &body); err != nil {
			t.Fatal(err)
		}
		if err := text.checkResponsesInputs(body); errors.Is(err, errChannelInput) != test.wantErr {
			t.Errorf("input %s, err=%v", test.body, err)
		}
	}
	imageChannel := candidate{inputModalities: []string{"text", "image"}}
	for _, entry := range []struct {
		src    string
		reject bool
	}{
		{`"image_url":"https://example.invalid/photo.png"`, false},
		{`"file_id":"file-other"`, true},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"input":[{"role":"user","content":[{"type":"input_image",`+entry.src+`}]}]}`), &body); err != nil {
			t.Fatal(err)
		}
		if err := imageChannel.checkResponsesInputs(body); (err != nil) != entry.reject {
			t.Errorf("image %s, err=%v", entry.src, err)
		}
	}
}
