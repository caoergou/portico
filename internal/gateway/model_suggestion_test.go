package gateway

import (
	"net/http"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestMemberVisibilityHiddenSlashDoesNotSuggest(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	chat := visibilityEndpoints()[0]
	visible := v.post(chat, chat.body("acme-alpha/shared-chat", ""))
	if visible.Code != http.StatusOK || visible.Header().Get("X-Tollarch-Provider") != "acme-alpha" {
		t.Fatalf("visible qualified route: %d", visible.Code)
	}
	before := v.hits.Load()
	v.hide()
	for _, lang := range []string{"en", "zh-CN"} {
		refusal := func(name string) string {
			t.Helper()
			r := actionableRequest(v.h, chat.path, v.memberKey, lang, chat.body(name, ""))
			readActionable(t, r, http.StatusBadRequest, "invalid_request")
			if r.Header().Get("X-Should-Retry") != "false" {
				t.Fatal("model name errors must not be retried")
			}
			return normalizeRequestID(r.Body.Bytes())
		}
		want := refusal("unknown/not-listed")
		// A slash a single edit away from a public name must not prompt a
		// suggestion. A slash beyond the display limit still qualifies the ID.
		for _, name := range []string{"acme-alpha/shared-chat", "shared/chat", strings.Repeat("x", maxReflectedModelLen) + "/hidden"} {
			got := refusal(name)
			if got != want || strings.Contains(got, "shared-chat") || strings.Contains(got, "unknown/not-listed") {
				t.Errorf("%s: reflected or distinguished %q: %s", lang, name, got)
			}
		}
		if got := refusal("shared-cha"); !strings.Contains(got, "shared-chat") {
			t.Errorf("%s: lost the entitled bare-name suggestion: %s", lang, got)
		}
	}
	if got := v.hits.Load(); got != before {
		t.Errorf("rejected names reached a provider %d times", got-before)
	}
}

func TestUnknownModelAnonymousHasNoLabel(t *testing.T) {
	e := setup(t)
	for _, p := range []*access.Principal{nil, {}} {
		if got := e.g.newUnknownModelError(p, "mock/ech0", true); got != hintAvailableModel {
			t.Errorf("unidentified callers must only receive the generic hint, got %T", got)
		}
	}
}
