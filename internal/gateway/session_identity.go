package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"unicode"

	"github.com/caoergou/tollarch/internal/access"
)

// Only this projection can leave the inference request. It identifies
// related traffic, never a user, permission, or pinned deployment.
type taskIdentity struct {
	hash, source string
}

type taskContextKey struct{}

func taskFromContext(ctx context.Context) taskIdentity {
	task, _ := ctx.Value(taskContextKey{}).(taskIdentity)
	return task
}

type traceKey [sha256.Size]byte

func deriveTraceKey(secret string) (key traceKey) {
	if len(secret) < 32 {
		return key
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("tollarch/task-correlation/v1"))
	copy(key[:], mac.Sum(nil))
	return key
}

func (k traceKey) identify(p *access.Principal, h http.Header, body map[string]any) taskIdentity {
	if p == nil || p.User == "" || k == (traceKey{}) {
		return taskIdentity{}
	}
	source, field, value := taskMarker(h, body)
	if !validTaskMarker(value) {
		return taskIdentity{}
	}
	return k.task(p, source, field, value)
}

func (k traceKey) task(p *access.Principal, source, field, value string) taskIdentity {
	mac := hmac.New(sha256.New, k[:])
	for _, part := range []string{p.Kind, p.User, source, field, value} {
		var size [4]byte
		binary.BigEndian.PutUint32(size[:], uint32(len(part)))
		mac.Write(size[:])
		mac.Write([]byte(part))
	}
	return taskIdentity{hash: hex.EncodeToString(mac.Sum(nil)), source: source}
}

func validTaskMarker(s string) bool {
	return s != "" && len(s) <= 4096 && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

var explicitTaskHeaders = [...]string{"X-Tollarch-Session-Id", "X-Tollarch-Run-Id"}

// A conflicting explicit header is not permission to regroup that request
// using a time window. Preserve only the exclusion, never the marker.
func (k traceKey) requestTask(p *access.Principal, h http.Header, body map[string]any) taskIdentity {
	task := k.identify(p, h, body)
	if task.hash == "" {
		for _, name := range explicitTaskHeaders {
			if len(h.Values(name)) > 0 {
				return taskIdentity{source: "ambiguous"}
			}
		}
	}
	return task
}

func taskMarker(h http.Header, body map[string]any) (source, field, value string) {
	for _, name := range explicitTaskHeaders {
		values := h.Values(name)
		if len(values) == 0 {
			continue
		}
		if len(values) != 1 || !validTaskMarker(values[0]) || strings.Contains(values[0], ",") || value != "" {
			return "", "", ""
		}
		value = values[0]
	}
	if value != "" {
		return "header", "explicit", value
	}
	// prompt_cache_key is no marker: many runs can share it, and a pause of one
	// would stop them all.
	switch conv := body["conversation"].(type) {
	case string:
		return "client_native", "conversation", conv
	case map[string]any:
		id, _ := conv["id"].(string)
		return "client_native", "conversation", id
	}
	// Claude Code sends its session in the metadata and in a header.
	claude, sent := oneHeader(h, "X-Claude-Code-Session-Id")
	if meta, ok := body["metadata"].(map[string]any); ok {
		user, _ := meta["user_id"].(string)
		if id := metadataSession(user); id != "" {
			if sent && claude != id {
				return "", "", ""
			}
			claude, sent = id, true
		}
	}
	if sent {
		return "client_native", "metadata.session_id", claude
	}
	// Headers for the cache, such as X-Session-Affinity, are left out: runs can share them.
	if id, sent := oneHeader(h, "X-Opencode-Session-Id"); sent {
		return "client_native", "header.X-Opencode-Session-Id", id
	}
	return "client_native", "header.Session-Id", codexSession(h)
}

// codexSession prefers the metadata of Codex. Its session header serves the cache,
// and a temporary fork sends the one of its source there. Versions before 0.131
// call that header session_id. Repeated headers name no session.
func codexSession(h http.Header) string {
	if values := h.Values("X-Codex-Turn-Metadata"); len(values) > 1 {
		return ""
	} else if len(values) == 1 {
		var turn struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(values[0]), &turn) == nil && turn.SessionID != "" {
			return turn.SessionID
		}
	}
	id, sent := oneHeader(h, "Session-Id")
	if old, sentOld := oneHeader(h, "Session_id"); !sent {
		id = old
	} else if sentOld && old != id {
		return ""
	}
	return id
}

// oneHeader returns the value of a header, which is empty when there is more than one.
func oneHeader(h http.Header, name string) (value string, sent bool) {
	values := h.Values(name)
	if len(values) == 1 && !strings.Contains(values[0], ",") {
		value = values[0]
	}
	return value, len(values) > 0
}

func metadataSession(user string) string {
	if len(user) > 4096 {
		return ""
	}
	if strings.HasPrefix(user, "{") {
		var fields struct {
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal([]byte(user), &fields) == nil {
			return fields.SessionID
		}
	} else if strings.HasPrefix(user, "user_") {
		_, id, ok := strings.Cut(user, "_session_")
		if ok && !strings.Contains(id, "_session_") {
			return id
		}
	}
	return ""
}
