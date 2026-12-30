package gateway

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestTaskIdentityBoundaries(t *testing.T) {
	const marker = "private-task-7319"
	key := deriveTraceKey(strings.Repeat("a", 32))
	alice := &access.Principal{User: "alice", KeyID: "laptop"}
	headers := http.Header{"X-Tollarch-Session-Id": {marker}}
	cache := map[string]any{"prompt_cache_key": marker}
	got := key.identify(alice, headers, cache)
	if got.source != "header" || len(got.hash) != 64 || strings.Contains(fmt.Sprint(got), marker) {
		t.Fatalf("unexpected projection %+v", got)
	}
	if key.identify(&access.Principal{User: "alice", KeyID: "ci"}, http.Header{"X-Tollarch-Run-Id": {marker}}, nil) != got ||
		deriveTraceKey(strings.Repeat("a", 32)).identify(alice, headers, nil) != got {
		t.Fatal("explicit task split across clients, key rotation or restart")
	}
	seen := map[string]bool{got.hash: true}
	for name, id := range map[string]taskIdentity{
		"other user":       key.identify(&access.Principal{User: "bob"}, headers, nil),
		"service identity": key.identify(&access.Principal{User: "alice", Kind: access.PrincipalKindService}, headers, nil),
		"other instance":   deriveTraceKey(strings.Repeat("b", 32)).identify(alice, headers, nil),
		"Codex":            key.identify(alice, http.Header{"Session-Id": {marker}, "Thread-Id": {"other"}}, cache),
		"OpenCode":         key.identify(alice, http.Header{"X-Opencode-Session-Id": {marker}, "X-Session-Affinity": {"shared"}}, cache),
		"conversation":     key.identify(alice, nil, map[string]any{"conversation": marker}),
		"metadata":         key.identify(alice, nil, map[string]any{"metadata": map[string]any{"user_id": "user_abc_account_xyz_session_" + marker}}),
	} {
		if id.hash == "" || seen[id.hash] || strings.Contains(fmt.Sprint(id), marker) {
			t.Fatalf("%s not isolated", name)
		}
		seen[id.hash] = true
	}
	convo := key.identify(alice, nil, map[string]any{"conversation": map[string]any{"id": marker}, "prompt_cache_key": "unrelated"})
	if convo.source != "client_native" || convo != key.identify(alice, nil, map[string]any{"conversation": marker}) {
		t.Fatal("conversation ID lost or replaced by a cache hint")
	}
	claude := key.identify(alice, nil, map[string]any{"metadata": map[string]any{"user_id": `{"device_id":"x","session_id":"private-task-7319"}`}})
	if claude.source != "client_native" || claude != key.identify(alice, nil, map[string]any{"metadata": map[string]any{"user_id": "user_123_account_abc_session_" + marker}}) {
		t.Fatal("Claude session segment mismatch")
	}
	codex := key.identify(alice, http.Header{"Session-Id": {marker}}, nil)
	fork := http.Header{"Session-Id": {"source"}, "X-Codex-Turn-Metadata": {`{"session_id":"` + marker + `","turn_id":"t"}`}}
	if codex.hash == "" || codex != key.identify(alice, http.Header{"Session_id": {marker}}, nil) || codex != key.identify(alice, fork, nil) {
		t.Fatal("versions of Codex name one session differently, or a fork has the session of its source")
	}
	if codex != key.identify(alice, http.Header{"Session-Id": {marker}, "X-Codex-Turn-Metadata": {`{"turn_id":"t"}`}}, nil) {
		t.Fatal("metadata without a session hides the header")
	}
	if claude != key.identify(alice, http.Header{"X-Claude-Code-Session-Id": {marker}}, cache) {
		t.Fatal("the header of Claude Code names another session than its metadata")
	}
}

func TestTaskIdentityRejectsAmbiguousMarkers(t *testing.T) {
	key := deriveTraceKey(strings.Repeat("a", 32))
	p := &access.Principal{User: "alice"}
	explicit := http.Header{"X-Tollarch-Run-Id": {"run-1"}}
	for _, id := range []taskIdentity{
		key.identify(nil, explicit, nil),
		key.identify(&access.Principal{}, explicit, nil),
		deriveTraceKey("").identify(p, explicit, nil),
		key.identify(p, http.Header{"X-Tollarch-Channel": {"pin"}, "X-Tollarch-Session-Pin": {"pin"}}, map[string]any{"input": "private", "metadata": map[string]any{"user_id": "account-only"}}),
		key.identify(p, nil, map[string]any{"metadata": map[string]any{"user_id": `{"session_id":23}`}}),
		// Runs can share these, so they name none.
		key.identify(p, nil, map[string]any{"prompt_cache_key": "shared"}),
		key.identify(p, http.Header{"X-Session-Affinity": {"shared"}, "X-Session-Id": {"shared"}, "X-Opencode-Session": {"shared"}, "X-Prompt-Cache-Key": {"shared"}}, nil),
		// These do not say which one.
		key.identify(p, http.Header{"X-Claude-Code-Session-Id": {"a"}}, map[string]any{"metadata": map[string]any{"user_id": `{"session_id":"b"}`}}),
		key.identify(p, http.Header{"Session-Id": {"a", "b"}}, nil),
		key.identify(p, http.Header{"Session-Id": {"a,b"}}, nil),
		key.identify(p, http.Header{"Session-Id": {"a"}, "Session_id": {"b"}}, nil),
		key.identify(p, http.Header{"Session-Id": {"a"}, "X-Codex-Turn-Metadata": {`{"session_id":"a"}`, `{"session_id":"b"}`}}, nil),
	} {
		if id != (taskIdentity{}) {
			t.Fatalf("unexpected association %+v", id)
		}
	}
	for _, h := range []http.Header{
		{"X-Tollarch-Session-Id": {"a", "b"}},
		{"X-Tollarch-Session-Id": {"a"}, "X-Tollarch-Run-Id": {"a"}},
		{"X-Tollarch-Run-Id": {"a,b"}},
		{"X-Tollarch-Session-Id": {"a"}, "X-Tollarch-Run-Id": {"b"}},
		{"X-Tollarch-Run-Id": {" "}},
		{"X-Tollarch-Run-Id": {strings.Repeat("x", 4097)}},
	} {
		if id := key.identify(p, h, map[string]any{"prompt_cache_key": "shared"}); id != (taskIdentity{}) {
			t.Fatalf("malformed header fell through to a shared hint: %+v", id)
		}
	}
}
