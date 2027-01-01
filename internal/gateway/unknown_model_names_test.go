package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func modelNameRefusal(t *testing.T, e *env, key, name string) string {
	t.Helper()
	message := ""
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		w := actionableRequest(e.requestHandler(), path, key, "en", `{"model":"`+name+`","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`)
		body := readActionable(t, w, http.StatusBadRequest, "invalid_request")
		checkRetryHeaders(t, w, "false", "")
		got, _ := body["message"].(string)
		if message != "" && got != message {
			t.Fatalf("%s differs between formats: %q and %q", name, message, got)
		}
		message = got
	}
	return message
}

// Names with a slash get the answer of other unknown names. Their providers are
// public here, and a suggestion only holds what the caller may use.
func TestUnknownNamesWithASlash(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	addPoolDeployment(t, e, "a", chatAPI, 0, poolReply(chatAPI))
	setPoolProviders(t, e, map[string]string{"a": "named-relay"})
	e.g.Cfg.ModelAliases = map[string]string{"fast": "mock/gone"}

	for name, better := range map[string]string{
		"tollarch/codin": "tollarch/coding", "mock/ech0": "mock/echo", "named-relay/pol": "named-relay/pool",
		"nosuch/model": "", "tollarch/": "", "/coding": "", "fast": "",
	} {
		want := `There is no model "` + name + `".`
		if better != "" {
			want += ` Did you mean "` + better + `"?`
		}
		if got := modelNameRefusal(t, e, "kb", name); !strings.HasPrefix(got, want) || better == "" && strings.Contains(got, "Did you mean") || strings.Contains(got, "gone") {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
		// Without access to any model there is nothing to suggest.
		if got := modelNameRefusal(t, e, "kc", name); !strings.HasPrefix(got, `There is no model "`+name+`".`) || strings.Contains(got, "Did you mean") {
			t.Errorf("%s without access: %q", name, got)
		}
	}
}

// With provider names hidden, neither a suggestion nor an alias names one.
func TestUnknownNamesDoNotNameHiddenProviders(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	chat := visibilityEndpoints()[0]
	for _, name := range []string{"acme-alpha/shared-cha", "acme-alph/shared-chat", "shared-cha"} {
		w := v.post(chat, chat.body(name, ""))
		if w.Code != http.StatusBadRequest || strings.Contains(strings.ReplaceAll(w.Body.String(), name, ""), "acme-") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}
