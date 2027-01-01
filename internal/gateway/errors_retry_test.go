package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestUnknownModelSuggestionZeroLeakage(t *testing.T) {
	e := setup(t)
	h := e.requestHandler()

	// kb is entitled to mock/echo (bare name "echo").
	// kc has no model access at all.
	t.Run("suggests close match for entitled available model", func(t *testing.T) {
		w := actionableRequest(h, "/v1/chat/completions", "kb", "en", `{"model":"ech0"}`)
		body := readActionable(t, w, 400, "invalid_request")
		msg, _ := body["message"].(string)
		if !strings.Contains(msg, `There is no model "ech0".`) {
			t.Fatalf("expected unknown model copy, got %q", msg)
		}
		if !strings.Contains(msg, `Did you mean "echo"?`) {
			t.Fatalf("expected suggestion for entitled model echo, got %q", msg)
		}
		if got := w.Header().Get("X-Should-Retry"); got != "false" {
			t.Fatalf("X-Should-Retry = %q, want false", got)
		}
	})

	t.Run("localized chinese message and suggestion", func(t *testing.T) {
		w := actionableRequest(h, "/v1/chat/completions", "kb", "zh-CN", `{"model":"ech0"}`)
		body := readActionable(t, w, 400, "invalid_request")
		msg, _ := body["message"].(string)
		if !strings.Contains(msg, `没有名为「ech0」的模型。`) || !strings.Contains(msg, `你是不是想用「echo」？`) {
			t.Fatalf("expected zh-CN unknown model copy + suggestion, got %q", msg)
		}
	})

	t.Run("unentitled existing model never suggested or distinguished", func(t *testing.T) {
		// kc has NO access to "echo", so asking for "echo" (existing unentitled
		// static model) or "ech0" (typo of it) must NOT reveal "echo".
		wUnentitled := actionableRequest(h, "/v1/chat/completions", "kc", "en", `{"model":"ech0"}`)
		wMissing := actionableRequest(h, "/v1/chat/completions", "kc", "en", `{"model":"ech9"}`)
		b1 := readActionable(t, wUnentitled, 400, "invalid_request")
		b2 := readActionable(t, wMissing, 400, "invalid_request")
		m1, _ := b1["message"].(string)
		m2, _ := b2["message"].(string)
		if strings.Contains(m1, "echo") || strings.Contains(m1, "Did you mean") {
			t.Fatalf("leaked unentitled model in suggestion: %q", m1)
		}
		if strings.Contains(m2, "echo") || strings.Contains(m2, "Did you mean") {
			t.Fatalf("leaked unentitled model in suggestion: %q", m2)
		}

		// Exact match against an unentitled static bare model name must also match
		// the unknown-model response shape with no suggestion.
		wExact := actionableRequest(h, "/v1/chat/completions", "kc", "en", `{"model":"echo"}`)
		bExact := readActionable(t, wExact, 400, "invalid_request")
		mExact, _ := bExact["message"].(string)
		if !strings.Contains(mExact, `There is no model "echo".`) || strings.Contains(mExact, "Did you mean") {
			t.Fatalf("unexpected response for unentitled bare static model: %q", mExact)
		}
	})

	t.Run("closestModelMatch unit checks", func(t *testing.T) {
		if got := closestModelMatch("gpt-4o-mni", []string{"gpt-4o-mini", "secret-gpt-5"}); got != "gpt-4o-mini" {
			t.Fatalf("got %q, want gpt-4o-mini", got)
		}
		if got := closestModelMatch("secret-gpt-4", []string{"gpt-4o-mini"}); got != "" {
			t.Fatalf("expected empty suggestion when unentitled model omitted, got %q", got)
		}
		if got := closestModelMatch("x", []string{"echo"}); got != "" {
			t.Fatalf("expected empty suggestion for single-char query, got %q", got)
		}
	})

	t.Run("entitledAvailableModelNames excludes unentitled principal", func(t *testing.T) {
		kc := &access.Principal{User: "c", Groups: []string{"none"}}
		if names := e.g.entitledAvailableModelNames(kc, true); len(names) != 0 {
			var b strings.Builder
			_ = json.NewEncoder(&b).Encode(names)
			t.Fatalf("expected no entitled models for kc, got %s", b.String())
		}
	})
}
