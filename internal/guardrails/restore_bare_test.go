package guardrails

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestStreamRestorerBarePlaceholder(t *testing.T) {
	t.Parallel()

	key := testDerivedKey(t, "bare-placeholder-seed-32-bytes!!")
	awsSecret := "AKIA" + strings.Repeat("A", 16)
	ph, err := FormatPlaceholder(key, "eric", "AWS_ACCESS_KEY", awsSecret)
	if err != nil {
		t.Fatal(err)
	}
	bare := strings.TrimSuffix(strings.TrimPrefix(ph, PlaceholderPrefix), PlaceholderSuffix)
	bareToken := placeholderCoreTag + bare

	rm := RestoreMap{ph: awsSecret}

	// 模型剥离尖括号后的回复（如反引号和 shell 变量形式）在任意流式分片步长下都应被还原。
	payload, err := json.Marshal(map[string]any{
		"message": map[string]any{
			"content": "No access to `" + bareToken + "` or \"$" + bareToken + "\". Keep " + ph + " too. " +
				"Ignore FOO_" + bareToken + " and " + bareToken + "_EXTRA and " + placeholderCoreTag + "FAKE_00000000.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, step := range []int{1, 2, 3, 7, 19, len(payload)} {
		sr := NewStreamRestorer(rm, WithJSONStringSafe(true))
		var out strings.Builder
		for i := 0; i < len(payload); i += step {
			end := min(i+step, len(payload))
			out.Write(sr.Process(payload[i:end]))
		}
		out.Write(sr.Flush())

		var decoded struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil {
			t.Fatalf("step=%d invalid json: %v\nout=%s", step, err, out.String())
		}
		want := "No access to `" + awsSecret + "` or \"$" + awsSecret + "\". Keep " + awsSecret + " too. " +
			"Ignore FOO_" + bareToken + " and " + bareToken + "_EXTRA and " + placeholderCoreTag + "FAKE_00000000."
		if decoded.Message.Content != want {
			t.Fatalf("step=%d got:\n%s\nwant:\n%s", step, decoded.Message.Content, want)
		}
	}
}
