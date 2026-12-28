package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// A key ID as in a signed link of S3, a key that is a secret, and personal data.
var (
	signerID  = "AKIA" + strings.Repeat("A1", 8)
	stsID     = "ASIA" + strings.Repeat("B2", 8)
	leakedKey = "ghp_" + strings.Repeat("g1", 18)
)

const linkBase = "https://media.example.org/v.mp4?"

// linkedParts carry a clip by its link. A strange block sends the body on
// without a canonical request, which takes another way through the guardrail.
var linkedParts = map[string]map[string]string{
	"openai-chat": {
		"video_url":       `{"type":"video_url","video_url":{"url":%q}}`,
		"input_video":     `{"type":"input_video","video_url":%q}`,
		"beside a string": `"plain",{"type":"video_url","video_url":{"url":%q}}`,
		"with an option":  `{"type":"video_url","video_url":{"url":%q},"fps":1}`,
		"frames":          `{"type":"video","video":[{"type":"image_url","image_url":%q}]}`,
	},
	"anthropic": {
		"video":                  `{"type":"video","source":{"type":"url","url":%q}}`,
		"beside a strange block": `{"type":"text","text":"t","note":"n"},{"type":"video","source":{"type":"url","url":%q}}`,
	},
	"gemini": {
		"fileData":     `{"fileData":{"mimeType":"video/mp4","fileUri":%q}}`,
		"file_data":    `{"file_data":{"mime_type":"video/mp4","file_uri":%q}}`,
		"in a result":  `{"functionResponse":{"name":"f","response":{"ok":true},"parts":[{"fileData":{"mimeType":"video/mp4","fileUri":%q}}]}}`,
		"in a result_": `{"function_response":{"name":"f","response":{"ok":true},"parts":[{"file_data":{"mime_type":"video/mp4","file_uri":%q}}]}}`,
	},
}

type linkFixture struct {
	e    *env
	hits *atomic.Int32
	wire atomic.Value
}

// newLinkFixture counts and keeps what one supplier of format receives.
func newLinkFixture(t *testing.T, format string) *linkFixture {
	f := &linkFixture{e: limitsFixture(t)}
	_, f.hits = addPoolDeployment(t, f.e, "a", modelAPI(format), 10, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.wire.Store(string(raw))
		clipReply(format)(w, r)
	})
	return f
}

func (f *linkFixture) policy(t *testing.T, policy string) {
	t.Helper()
	limitsRequest(t, f.e, "PUT", "/admin/api/guardrails", "alice", "", policy, 200)
}

// received reports whether the supplier got text as a whole value of the body.
func (f *linkFixture) received(text string) bool {
	wire, _ := f.wire.Load().(string)
	escaped, _ := json.Marshal(text)
	return strings.Contains(wire, `"`+text+`"`) || strings.Contains(wire, string(escaped))
}

var guardrailPolicies = map[string]string{
	"block":          `{"action":"block","enable_secrets":true,"enable_pii":true}`,
	"redact_only":    `{"action":"redact_only","enable_secrets":true,"enable_pii":true}`,
	"redact_restore": `{"action":"redact_restore","enable_secrets":true,"enable_pii":true}`,
	"audit":          `{"action":"audit","enable_secrets":true,"enable_pii":true}`,
}

// A signed link is a public link: whoever has it can open it, and its key ID is
// no secret. It reaches the supplier as it was written.
func TestSignedLinkGoesOnUnchanged(t *testing.T) {
	t.Parallel()
	links := map[string]string{
		"S3":                linkBase + "X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=" + signerID + "%2F20261225%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Expires=900&X-Amz-Signature=" + strings.Repeat("5f2d8c1b", 8),
		"S3, a session":     linkBase + "X-Amz-Credential=" + stsID + "/20261225/us-east-1/s3/aws4_request&X-Amz-Security-Token=" + strings.Repeat("IQoJb3JpZ2lu", 60) + "&X-Amz-Signature=5f2d",
		"S3, version 2":     linkBase + "AWSAccessKeyId=" + signerID + "&Expires=1798192163&Signature=abc%3D",
		"Google":            linkBase + "X-Goog-Credential=reader%40project.iam.gserviceaccount.com%2F20261225%2Fauto%2Fstorage%2Fgoog4_request&X-Goog-Signature=5f2d",
		"Google, version 2": linkBase + "GoogleAccessId=reader@project.iam.gserviceaccount.com&Expires=1&Signature=5f2d",
		"OSS":               linkBase + "OSSAccessKeyId=" + signerID + "&Expires=1&Signature=5f2d",
		"OSS, version 4":    linkBase + "x-oss-credential=" + signerID + "%2F20261225%2Fcn-hangzhou%2Foss%2Faliyun_v4_request&x-oss-signature=5f2d",
		"personal data":     "https://media.example.org/users/someone@example.com/13912345678/v.mp4",
	}
	for format, parts := range linkedParts {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			f := newLinkFixture(t, format)
			for _, policy := range []string{"", "block", "redact_only", "redact_restore", "audit"} {
				if policy != "" {
					f.policy(t, guardrailPolicies[policy])
				}
				for form, part := range parts {
					for name, link := range links {
						f.wire.Store("")
						if code, body := sendPart(f.e, format, "pool", false, fmt.Sprintf(part, link)); code != 200 || !f.received(link) {
							t.Errorf("%s, %s, policy %q: %d %.300s\nthe supplier got %.900s", form, name, policy, code, body, f.wire.Load())
						}
					}
				}
			}
		})
	}
}

// Any other secret in a link is refused, not cut out: the link would not work.
func TestSecretInALinkIsRefused(t *testing.T) {
	t.Parallel()
	links := map[string]string{
		"another parameter":               linkBase + "token=" + leakedKey,
		"beside the signer":               linkBase + "X-Amz-Credential=" + signerID + "/x&token=" + leakedKey,
		"in the place of the signer":      linkBase + "X-Amz-Credential=" + leakedKey,
		"behind the signer":               linkBase + "X-Amz-Credential=" + signerID + "/" + leakedKey,
		"the key ID in another parameter": linkBase + "note=" + signerID,
		"the key ID in the path":          "https://media.example.org/" + signerID + "/v.mp4",
		"in a long link":                  linkBase + "a=" + strings.Repeat("x", 600) + "&token=" + leakedKey,
	}
	for format, parts := range linkedParts {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			f := newLinkFixture(t, format)
			for _, policy := range []string{"", "block", "redact_only", "redact_restore"} {
				if policy != "" {
					f.policy(t, guardrailPolicies[policy])
				}
				for form, part := range parts {
					for name, link := range links {
						if code, body := sendPart(f.e, format, "pool", false, fmt.Sprintf(part, link)); code != 400 || !strings.Contains(body, secretDetected) || strings.Contains(body, leakedKey) {
							t.Errorf("%s, %s, policy %q: %d %.300s", form, name, policy, code, body)
						}
					}
				}
			}
			f.policy(t, `{"action":"redact_only","enable_secrets":true,"custom_patterns":["project-[a-z]+"]}`)
			for form, part := range parts {
				for _, query := range []string{"p=project-orchid", "X-Amz-Credential=project-orchid/x", "OSSAccessKeyId=" + signerID + "project-orchid"} {
					if code, body := sendPart(f.e, format, "pool", false, fmt.Sprintf(part, linkBase+query)); code != 400 || !strings.Contains(body, secretDetected) {
						t.Errorf("%s, a pattern of the administrator in %s: %d %.300s", form, query, code, body)
					}
				}
			}
			if f.hits.Load() != 0 {
				t.Errorf("%d links with a secret were sent", f.hits.Load())
			}
			f.policy(t, guardrailPolicies["audit"])
			for form, part := range parts {
				path, body := partRequest(format, "pool", false, fmt.Sprintf(part, links["another parameter"]))
				if w := limitsResponse(f.e, "POST", path, "", "kb", body); w.Code != 200 || w.Header().Get(GuardrailRedactedCountHeader) != "1" {
					t.Errorf("%s, audit: %d, %q matches", form, w.Code, w.Header().Get(GuardrailRedactedCountHeader))
				}
			}
		})
	}
}

// The exception ends at the link of a clip.
func TestKeyIDOutsideALinkIsStillFound(t *testing.T) {
	t.Parallel()
	link := linkBase + "X-Amz-Credential=" + signerID + "&X-Amz-Signature=5f2d"
	for format, others := range map[string][]string{
		"openai-chat": {
			`{"type":"text","text":%q}`, `{"type":"image_url","image_url":{"url":%q}}`,
			`{"type":"video_url","video_url":{"url":"https://media.example.org/v.mp4","note":%q}}`,
			`{"type":"video_url","video_url":{"url":"https://media.example.org/v.mp4"},"uri":%q}`,
		},
		"anthropic": {`{"type":"text","text":%q}`, `{"type":"image","source":{"type":"url","url":%q}}`},
		"gemini":    {`{"text":%q}`, `{"functionResponse":{"name":"f","response":{"fileData":{"mimeType":"video/mp4","fileUri":%q}}}}`},
	} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			f := newLinkFixture(t, format)
			for _, policy := range []string{"block", "redact_only", "redact_restore"} {
				f.policy(t, guardrailPolicies[policy])
				for _, other := range others {
					f.wire.Store("")
					code, body := sendPart(f.e, format, "pool", false, fmt.Sprintf(other, link))
					if wire, _ := f.wire.Load().(string); strings.Contains(wire, signerID) || policy == "block" && code != 400 {
						t.Errorf("%s, policy %s: %d %.200s\nthe supplier got %.400s", other, policy, code, body, wire)
					}
				}
			}
		})
	}
}

// A count of tokens follows the same rule.
func TestSignedLinkInACountOfTokens(t *testing.T) {
	t.Parallel()
	signed, leaked := linkBase+"X-Amz-Credential="+signerID+"&X-Amz-Signature=5f2d", linkBase+"token="+leakedKey
	for format, req := range map[string][2]string{
		"anthropic": {"/v1/messages/count_tokens", `{"model":"pool","messages":[{"role":"user","content":[{"type":"video","source":{"type":"url","url":%q}}]}]}`},
		"gemini":    {"/v1beta/models/pool:countTokens", `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"video/mp4","fileUri":%q}}]}]}`},
	} {
		f := newLinkFixture(t, format)
		f.wire.Store("")
		if w := limitsResponse(f.e, "POST", req[0], "", "kb", fmt.Sprintf(req[1], signed)); strings.Contains(w.Body.String(), secretDetected) || !f.received(signed) {
			t.Errorf("%s, signed: %d %s\nthe supplier got %s", format, w.Code, w.Body, f.wire.Load())
		}
		before := f.hits.Load()
		if w := limitsResponse(f.e, "POST", req[0], "", "kb", fmt.Sprintf(req[1], leaked)); w.Code != 400 || !strings.Contains(w.Body.String(), secretDetected) || f.hits.Load() != before {
			t.Errorf("%s, a secret: %d %s", format, w.Code, w.Body)
		}
	}
}
